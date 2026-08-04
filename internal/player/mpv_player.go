package player

import (
	"bufio"
	"fmt"
	"log/slog"
	"math"
	"net"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/go-musicfox/go-musicfox/internal/configs"
	"github.com/go-musicfox/go-musicfox/internal/types"
	"github.com/go-musicfox/go-musicfox/utils/errorx"
	"github.com/go-musicfox/go-musicfox/utils/slogx"
	"github.com/go-musicfox/go-musicfox/utils/timex"
)

// mpvPlayer 实现基于MPV的播放器（守护进程模式）
//
// 架构说明（类似 mpdPlayer）：
//   - mpv 以 --idle 模式在后台运行一次（守护进程）
//   - 切歌通过 IPC 发送 loadfile 命令，不重启进程
//   - timex.Timer 追踪播放位置（不轮询 mpv）
//   - 事件连接 watch() 独立读取 IPC 事件
//   - 命令连接 getIPCConn() 缓存复用
type mpvPlayer struct {
	binPath string
	cmd     *exec.Cmd // mpv 守护进程

	// IPC 命令连接（与事件连接分离）
	ipcConn  net.Conn
	ipcMutex sync.Mutex

	curMusic URLMusic

	volume    int
	state     types.State
	timeChan  chan time.Duration
	stateChan chan types.State
	closeCh   chan struct{}

	timer     *timex.Timer  // 播放位置追踪（参考 mpdPlayer）
	musicChan chan URLMusic // 异步切歌信号（参考 mpdPlayer）

	watchOnce sync.Once // 确保 watch/listen 只启动一次

	// 健康检查与自动重启（mpv 意外死亡/挂死时恢复播放）
	healthTicker    *time.Ticker  // IPC ping 定时器（5s）
	healthFailures  int           // 连续 ping 失败计数（仅 health goroutine 访问）
	lastTimePosBits atomic.Uint64 // 最近一次 ping 到的播放位置（秒，float64 位模式存储）
	restartMu       sync.Mutex    // 重启收敛锁（保证单飞）
	restartBackoff  time.Duration
	lastRestartAt   time.Time     // 重启防抖（ping 与进程死亡通知可能同时触发）
	generation      atomic.Int32  // mpv 进程代次（每次 startDaemon 递增）
	daemonReady     atomic.Bool   // 当前代次是否完整启动成功（waitForIPC 通过）
	exitCh          chan struct{} // 当前代次进程退出通知（Wait goroutine close，restartMu 保护）
	jobHandle       uintptr       // Windows Job Object（KILL_ON_JOB_CLOSE，退出时随进程回收；非 Windows 恒 0）
	closeOnce       sync.Once
	closed          atomic.Bool // 播放器已关闭（替代 closeCh==nil 判断，修复 nil 后 goroutine 永久阻塞问题）

	// 切歌watchdog（官方#615）：等待 file-loaded 事件确认切歌成功
	songLoadedCh chan struct{}

	loadSeq      uint64 // 切歌代际计数，作废旧watchdog
	loadSeqLock  sync.Mutex
	loadWDCancel chan struct{} // 取消上一个切歌watchdog
	loadWDMutex  sync.Mutex    // 保护 loadWDCancel
}

// MpvConfig MPV播放器配置
type MpvConfig struct {
	BinPath string // MPV可执行文件路径
}

// NewMpvPlayer 创建新的MPV播放器实例
func NewMpvPlayer(conf *MpvConfig) *mpvPlayer {
	binPath := "mpv"
	if conf != nil && conf.BinPath != "" {
		binPath = conf.BinPath
	}

	// 检查MPV是否可用
	cmd := exec.Command(binPath, "--version")
	if err := cmd.Run(); err != nil {
		panic(fmt.Sprintf("MPV不可用: %v", err))
	}
	slog.Info("mpv daemon: MPV版本检测通过", slog.String("bin", binPath))

	p := &mpvPlayer{
		binPath:      binPath,
		volume:       50,
		state:        types.Stopped,
		timeChan:     make(chan time.Duration, 1),
		stateChan:    make(chan types.State, 10),
		musicChan:    make(chan URLMusic, 1),
		closeCh:      make(chan struct{}),
		songLoadedCh: make(chan struct{}, 1),
	}

	// 清理历史遗留的孤儿 mpv 进程（Windows Job Object 未生效的旧版本残留）
	if err := cleanupOrphanMpv(); err != nil {
		slog.Warn("mpv daemon: 孤儿进程清理失败", slogx.Error(err))
	}

	if err := p.startDaemon(); err != nil {
		slog.Error("mpv daemon: 启动守护进程失败", slogx.Error(err))
		panic(fmt.Sprintf("MPV守护进程启动失败: %v", err))
	}

	// 启动健康检查（仅一次，重启不复建 ticker）
	p.startHealthCheck()

	slog.Info("mpv daemon: 守护进程启动完成", slog.String("ipc", ipcServerPath()))
	return p
}

// buildDaemonArgs 构建 mpv 守护进程启动参数（纯函数，便于单测）
func buildDaemonArgs(ipcPath, logPath string, volume int) []string {
	return []string{
		"--no-video",                    // 无视频模式
		"--no-terminal",                 // 不使用终端
		"--input-ipc-server=" + ipcPath, // IPC通道
		"--idle",                        // 空闲驻留
		"--cache=yes",                   // 启用缓存
		"--demuxer-max-bytes=120MiB",    // 增大缓存容量
		"--demuxer-readahead-secs=120",  // 增加预读时间
		"--log-file=" + logPath,
		"--audio-device=auto", // 自动选择音频设备
		"--input-media-keys=no",
		"--media-controls=no",              // 禁用 mpv 内置系统媒体控件，避免与 go-musicfox 的 SMTC 双会话冲突（本地修复）
		fmt.Sprintf("--volume=%d", volume), // 设置音量
	}
}

// startDaemon 启动 mpv 守护进程（可重复调用，每次代次+1）
func (p *mpvPlayer) startDaemon() error {
	args := buildDaemonArgs(ipcServerPath(), ipcLogPath(), p.volume)

	p.cmd = exec.Command(p.binPath, args...)
	slog.Info("mpv daemon: 启动mpv进程",
		slog.String("bin", p.binPath),
		slog.Any("args", args),
		slog.String("ipc", ipcServerPath()),
		slog.String("log", ipcLogPath()),
	)

	if err := p.cmd.Start(); err != nil {
		return fmt.Errorf("启动MPV失败: %v", err)
	}
	slog.Info("mpv daemon: mpv进程已启动", slog.Int("pid", p.cmd.Process.Pid))

	// 新代次：进程死亡检测 goroutine（按代次区分，避免旧进程的退出通知杀掉新进程）
	p.generation.Add(1)
	gen := p.generation.Load()
	p.daemonReady.Store(false)
	exitCh := make(chan struct{})
	p.exitCh = exitCh
	cmd := p.cmd // 捕获局部引用，Wait 在旧进程对象上执行，不受后续重启替换 p.cmd 影响
	go func() {
		err := cmd.Wait()
		close(exitCh)
		slog.Info("mpv daemon: mpv进程退出",
			slog.Int("pid", cmd.Process.Pid),
			slog.Int("gen", int(gen)),
			slogx.Error(err),
		)
		// 仅当前代次且完整启动成功过才触发重启（startDaemon 失败由调用方处理）
		if !p.closed.Load() && p.daemonReady.Load() && p.generation.Load() == gen {
			p.triggerRestart("mpv进程意外退出", gen)
		}
	}()

	// Windows: 将 mpv 挂入 Job Object（KILL_ON_JOB_CLOSE），musicfox 被强杀时 mpv 随进程回收
	if err := p.attachJobToProcess(); err != nil {
		slog.Warn("mpv daemon: Job Object挂接失败", slogx.Error(err))
	}

	// 等待 IPC 就绪
	slog.Info("mpv daemon: 等待IPC就绪...")
	if err := p.waitForIPC(); err != nil {
		p.closeIPCConn()
		_ = cmd.Process.Kill()
		select {
		case <-exitCh:
		case <-time.After(3 * time.Second):
		}
		return err
	}
	p.daemonReady.Store(true)
	slog.Info("mpv daemon: IPC就绪")

	// 启动事件监听（仅首次启动；重启时复用现有 goroutine）
	p.watchOnce.Do(func() {
		errorx.WaitGoStart(p.listen)
		go p.watch()
	})
	slog.Info("mpv daemon: listen/watch goroutines已启动")

	return nil
}

// waitForIPC 等待 mpv IPC 端点就绪，超时 10 秒
func (p *mpvPlayer) waitForIPC() error {
	deadline := time.Now().Add(10 * time.Second)
	attempt := 0
	for time.Now().Before(deadline) {
		attempt++
		conn, err := p.dialIPC()
		if err == nil {
			conn.Close()
			slog.Info("mpv daemon: IPC就绪", slog.Int("attempts", attempt))
			return nil
		}
		if attempt == 1 || attempt%10 == 0 {
			slog.Info("mpv daemon: 等待IPC...", slog.Int("attempt", attempt), slogx.Error(err))
		}
		select {
		case <-time.After(100 * time.Millisecond):
		case <-p.closeCh:
			return fmt.Errorf("播放器已关闭")
		}
	}
	return fmt.Errorf("等待MPV IPC就绪超时（尝试%d次，10s），请检查 mpv 是否正确安装", attempt)
}

// listen 监听切歌信号（异步处理 musicChan，参考 mpdPlayer.listen）
func (p *mpvPlayer) listen() {
	slog.Info("mpv listen: goroutine启动")
	for {
		select {
		case <-p.closeCh:
			slog.Info("mpv listen: 收到关闭信号，退出")
			return
		case music := <-p.musicChan:
			slog.Info("mpv listen: 收到新歌曲",
				slog.String("name", music.Name),
				slog.String("url", music.URL),
				slog.Int64("songId", music.Id),
			)
			p.handleNewSong(music)
		}
	}
}

// handleNewSong 处理新歌曲加载
func (p *mpvPlayer) handleNewSong(music URLMusic) {
	slog.Info("mpv handleNewSong: 开始处理新歌曲",
		slog.String("name", music.Name),
		slog.String("url", music.URL),
	)

	p.curMusic = music

	// 停止旧 timer
	if p.timer != nil {
		slog.Debug("mpv handleNewSong: 停止旧timer")
		p.timer.Stop()
		p.timer = nil
	}

	// 发送 loadfile 命令加载新歌曲
	cmd := loadfileCmd(music.URL)
	slog.Info("mpv handleNewSong: 发送loadfile命令", slog.String("cmd", cmd))
	if err := p.sendCommand(cmd); err != nil {
		slog.Error("mpv handleNewSong: loadfile失败", slogx.Error(err))
		return
	}
	slog.Info("mpv handleNewSong: loadfile发送成功")

	// 加固：切歌watchdog，超时未收到 file-loaded 则重建连接并重发 loadfile
	p.armSongLoadedWatchdog(cmd)

	// 设置媒体标题
	if title := buildMpvMediaTitle(music); title != "" {
		titleCmd := fmt.Sprintf(`{ "command": ["set_property", "media-title", %s] }`, jsonString(title))
		slog.Debug("mpv handleNewSong: 设置media-title", slog.String("title", title))
		if err := p.sendCommand(titleCmd); err != nil {
			slog.Warn("mpv handleNewSong: 设置media-title失败", slogx.Error(err))
		}
	}
	slog.Info("mpv handleNewSong: media-title设置完成")

	// 创建 timer 追踪播放位置（参考 mpdPlayer）
	// 使用超长 Duration，歌曲结束依赖 mpv 的 end-file 事件
	p.timer = p.newPlaybackTimer()
	p.Resume()
}

// newPlaybackTimer 创建播放位置追踪 timer（歌曲结束依赖 mpv 的 end-file 事件，Duration 设为超长）
func (p *mpvPlayer) newPlaybackTimer() *timex.Timer {
	interval := configs.AppConfig.Main.FrameRate.Interval()
	slog.Info("mpv newPlaybackTimer: 创建timer",
		slog.Duration("interval", interval),
		slog.String("duration", "8760h"),
	)
	return timex.NewTimer(timex.Options{
		Duration:       8760 * time.Hour,
		TickerInternal: interval,
		OnRun:          func(started bool) {},
		OnPause:        func() {},
		OnDone:         func(stopped bool) {},
		OnTick: func() {
			select {
			case p.timeChan <- p.timer.Passed():
			default:
			}
		},
	})
}

// loadfileCmd 生成 mpv loadfile 命令（handleNewSong 与重启恢复共用）
func loadfileCmd(url string) string {
	return fmt.Sprintf(`{ "command": ["loadfile", %s, "replace"] }`, jsonString(url))
}

// songLoadTimeout 切歌watchdog超时：loadfile 发出后等待 file-loaded 的最长时限
const songLoadTimeout = 10 * time.Second

// armSongLoadedWatchdog 为最近一次 loadfile 启动超时watchdog（加固）
//
// 若在 songLoadTimeout 内未收到 file-loaded 事件，说明命令连接可能已僵死
// （旧版本只写不读导致 mpv IPC 线程卡死），此时重建命令连接并重发 loadfile，
// 兜住历史版本已僵死场景下 UI 卡在"新歌无声/仍播上一首"的问题。
func (p *mpvPlayer) armSongLoadedWatchdog(loadCmd string) {
	// 取消上一个watchdog，确保快速连续切歌时同时只有一个watchdog在等待
	p.loadWDMutex.Lock()
	if p.loadWDCancel != nil {
		close(p.loadWDCancel)
	}
	cancel := make(chan struct{})
	p.loadWDCancel = cancel
	p.loadWDMutex.Unlock()

	// 递增代际：即使旧watchdog已越过select进入超时分支，也能阻止其干预新歌
	p.loadSeqLock.Lock()
	p.loadSeq++
	seq := p.loadSeq
	p.loadSeqLock.Unlock()

	// 排空可能残留的上一次 file-loaded 事件
	select {
	case <-p.songLoadedCh:
	default:
	}

	go func(cancel <-chan struct{}, seq uint64) {
		select {
		case <-p.songLoadedCh:
			slog.Debug("mpv watchdog: 已收到file-loaded，切歌正常", slog.Uint64("seq", seq))
		case <-cancel:
			return
		case <-p.closeCh:
			return
		case <-time.After(songLoadTimeout):
			// 若已关闭播放器则直接放弃（防止退出过程中的误重发）
			select {
			case <-p.closeCh:
				return
			default:
			}

			p.loadSeqLock.Lock()
			current := p.loadSeq
			p.loadSeqLock.Unlock()
			if seq != current {
				return // 期间已切到新歌，由新watchdog负责
			}

			slog.Error("mpv watchdog: 切歌超时未收到file-loaded，重建命令连接并重发loadfile",
				slog.Uint64("seq", seq),
				slog.Duration("timeout", songLoadTimeout),
			)
			// 关闭旧连接（排空goroutine随之退出），强制重连后再重发
			p.closeIPCConn()
			if err := p.sendCommand(loadCmd); err != nil {
				slog.Error("mpv watchdog: 重发loadfile失败", slogx.Error(err))
			}
		}
	}(cancel, seq)
}

// watch 监听 mpv IPC 事件（end-file 检测）
// 使用独立的事件连接（与命令连接分离）
func (p *mpvPlayer) watch() {
	slog.Info("mpv watch: goroutine启动")
	for {
		select {
		case <-p.closeCh:
			slog.Info("mpv watch: 收到关闭信号，退出")
			return
		default:
		}

		slog.Debug("mpv watch: 准备连接IPC")
		conn, err := p.dialIPC()
		if err != nil {
			slog.Error("mpv watch: dialIPC失败", slogx.Error(err))
			select {
			case <-p.closeCh:
				return
			case <-time.After(time.Second):
			}
			continue
		}
		slog.Info("mpv watch: IPC连接成功（事件连接）")

		buf := make([]byte, 4096)
		readCount := 0
		for {
			n, err := conn.Read(buf)
			if err != nil {
				slog.Warn("mpv watch: 事件连接读取断开",
					slog.Int("readCount", readCount),
					slogx.Error(err),
				)
				break
			}
			readCount++
			msg := string(buf[:n])
			slog.Info("mpv watch: 收到IPC事件",
				slog.Int("readCount", readCount),
				slog.String("raw", msg),
			)

			// 检测歌曲结束
			// end-file 有多种 reason：
			//   eof       — 自然播放结束（需要触发下一首）
			//   stop      — 手动停止（Stop() 已处理）
			//   new-file  — loadfile replace 替换文件（忽略，切歌中）
			//   error     — 播放出错
			// 只对 eof 触发 Stopped → 自动下一首
			if strings.Contains(msg, `"event":"end-file"`) {
				isEOF := strings.Contains(msg, `"reason":"eof"`)
				isError := strings.Contains(msg, `"reason":"error"`)
				slog.Info("mpv watch: 检测到end-file事件",
					slog.Bool("isEOF", isEOF),
					slog.Bool("isError", isError),
				)

				// 只有自然结束(eof)或出错才触发状态变更
				if isEOF || isError {
					slog.Info("mpv watch: 触发歌曲结束", slog.Bool("isEOF", isEOF))
					if p.timer != nil {
						slog.Debug("mpv watch: 停止timer")
						p.timer.Stop()
						p.timer = nil
					}
					p.setState(types.Stopped)
					slog.Info("mpv watch: 状态已设为Stopped")
				} else {
					slog.Info("mpv watch: end-file忽略（非自然结束，可能是切歌中）")
				}
			}

			// 切歌watchdog信号（加固）：file-loaded 表示新歌已成功加载
			if strings.Contains(msg, `"event":"file-loaded"`) {
				select {
				case p.songLoadedCh <- struct{}{}:
				default:
				}
			}
		}
		conn.Close()
		slog.Debug("mpv watch: 事件连接已关闭，1秒后重试")

		// 等待重试
		select {
		case <-p.closeCh:
			return
		case <-time.After(time.Second):
		}
	}
}

// ---------------------------------------------------------------------------
// 健康检查与自动重启
// ---------------------------------------------------------------------------

// startHealthCheck 启动 IPC ping 健康检查（仅调用一次，重启不复建）
func (p *mpvPlayer) startHealthCheck() {
	if p.healthTicker != nil {
		p.healthTicker.Stop()
	}
	p.healthTicker = time.NewTicker(5 * time.Second)
	go func() {
		slog.Info("mpv health: 健康检查已启动（5s间隔）")
		for {
			select {
			case <-p.closeCh:
				slog.Info("mpv health: 收到关闭信号，退出")
				return
			case <-p.healthTicker.C:
			}
			if p.closed.Load() {
				return
			}
			resp, err := p.getProperty("time-pos")
			if err != nil {
				p.healthFailures++
				slog.Warn("mpv health: ping失败",
					slog.Int("failures", p.healthFailures),
					slogx.Error(err),
				)
				if p.healthFailures >= 3 {
					p.healthFailures = 0
					go p.triggerRestart("mpv连续3次ping失败")
				}
				continue
			}
			p.healthFailures = 0
			if v, ok := parseTimePos(resp); ok && v >= 0 {
				p.lastTimePosBits.Store(math.Float64bits(v)) // 记录最近播放位置（秒），重启后用于 seek 恢复
			}
		}
	}()
}

// parseTimePos 从 get_property 响应 JSON 中解析 data 数值（无 data 或 data 非数值返回 false）
func parseTimePos(resp string) (float64, bool) {
	idx := strings.Index(resp, `"data":`)
	if idx < 0 {
		return 0, false
	}
	rest := strings.TrimLeft(resp[idx+len(`"data":`):], " \t")
	end := 0
	for end < len(rest) {
		c := rest[end]
		if (c >= '0' && c <= '9') || c == '.' || c == '-' || c == '+' || c == 'e' || c == 'E' {
			end++
			continue
		}
		break
	}
	if end == 0 {
		return 0, false
	}
	v, err := strconv.ParseFloat(rest[:end], 64)
	if err != nil {
		return 0, false
	}
	return v, true
}

// triggerRestart 请求重启 mpv（重启收敛：restartMu 单飞；带 gen 的请求仅作用于自己那代进程）
func (p *mpvPlayer) triggerRestart(reason string, gen ...int32) {
	p.restartMu.Lock()
	defer p.restartMu.Unlock()

	if p.closed.Load() {
		return
	}
	// 旧代次的退出通知：新进程可能已启动，忽略
	if len(gen) > 0 && p.generation.Load() != gen[0] {
		slog.Debug("mpv restart: 忽略旧代次重启请求", slog.Int("gen", int(gen[0])))
		return
	}
	// ping 触发的防抖：与进程死亡通知可能同时触发，2 秒内合并
	if len(gen) == 0 && !p.lastRestartAt.IsZero() && time.Since(p.lastRestartAt) < 2*time.Second {
		slog.Debug("mpv restart: 防抖跳过重复重启请求")
		return
	}

	p.restartDaemonLocked(reason, gen...)
}

// restartDaemonLocked 执行重启（调用方必须持有 restartMu）
func (p *mpvPlayer) restartDaemonLocked(reason string, gen ...int32) {
	if p.restartBackoff == 0 {
		p.restartBackoff = time.Second
	}
	p.lastRestartAt = time.Now()
	slog.Warn("mpv restart: 开始重启",
		slog.String("reason", reason),
		slog.Int("gen", int(p.generation.Load())),
	)

	// 1. 清理旧进程与连接
	p.cleanupProcess()

	// 2. 重新启动（含 Job Object 挂接 + 新代次死亡检测）
	if err := p.startDaemon(); err != nil {
		p.restartBackoff *= 2
		if p.restartBackoff > 10*time.Second {
			p.restartBackoff = 10 * time.Second
		}
		slog.Error("mpv restart: 重启失败",
			slog.Duration("nextRetry", p.restartBackoff),
			slogx.Error(err),
		)
		if !p.closed.Load() {
			// 带当前代次触发：绕过 ping 防抖，且若期间已有重启成功（代次变化）则自动忽略
			gen := p.generation.Load()
			go func() {
				time.Sleep(p.restartBackoff)
				p.triggerRestart("重启失败自动重试: "+reason, gen)
			}()
		}
		return
	}
	p.restartBackoff = time.Second
	slog.Info("mpv restart: 重启成功，恢复播放状态")

	// 3. 恢复播放
	p.restorePlayback()
}

// cleanupProcess 清理旧 mpv 进程与播放状态（调用方必须持有 restartMu）
func (p *mpvPlayer) cleanupProcess() {
	// 关闭 IPC 命令连接
	p.closeIPCConn()

	// 停止 timer
	if p.timer != nil {
		p.timer.Stop()
		p.timer = nil
	}

	// 旧进程若未被 Wait 回收（exitCh 未关闭），强制结束
	exitCh := p.exitCh
	cmd := p.cmd
	waitReturned := false
	if exitCh != nil {
		select {
		case <-exitCh: // 非阻塞探测：已关闭则 Wait 已返回
			waitReturned = true
		default:
		}
	}
	if cmd != nil && cmd.Process != nil && !waitReturned {
		slog.Warn("mpv cleanup: 旧进程仍在运行，强制结束", slog.Int("pid", cmd.Process.Pid))
		_ = cmd.Process.Kill()
		select {
		case <-exitCh:
		case <-time.After(2 * time.Second):
			slog.Warn("mpv cleanup: 等待旧进程退出超时")
		}
	}
	p.cmd = nil
}

// restorePlayback 重启后恢复播放状态（音量/当前歌曲/暂停状态/播放位置）
// 注意：不重建 listen 的 musicChan 消费链（listen goroutine 仍在运行）
func (p *mpvPlayer) restorePlayback() {
	// 恢复音量
	_ = p.sendCommand(fmt.Sprintf(`{ "command": ["set_property", "volume", %d] }`, p.volume))

	// 无当前歌曲或不在播放/暂停状态，仅恢复音量即可
	if p.curMusic.URL == "" {
		return
	}
	switch p.state {
	case types.Playing, types.Paused:
	default:
		return
	}

	// 重新 loadfile 当前歌曲
	cmd := loadfileCmd(p.curMusic.URL)
	slog.Info("mpv restorePlayback: 重新加载当前歌曲",
		slog.String("url", p.curMusic.URL),
		slog.Any("state", p.state),
		slog.Float64("timePos", math.Float64frombits(p.lastTimePosBits.Load())),
	)
	if err := p.sendCommand(cmd); err != nil {
		slog.Error("mpv restorePlayback: loadfile失败", slogx.Error(err))
		return
	}
	if title := buildMpvMediaTitle(p.curMusic); title != "" {
		_ = p.sendCommand(fmt.Sprintf(`{ "command": ["set_property", "media-title", %s] }`, jsonString(title)))
	}

	// 重建 timer 并恢复暂停状态
	p.timer = p.newPlaybackTimer()
	if p.state == types.Paused {
		_ = p.sendCommand(`{ "command": ["set_property", "pause", true] }`)
	} else {
		_ = p.sendCommand(`{ "command": ["set_property", "pause", false] }`)
		go p.timer.Run()
	}

	// 恢复播放位置（仅当有实际进度且超过 2s，避免 seek 到开头附近的抖动）
	lastTimePos := math.Float64frombits(p.lastTimePosBits.Load())
	if lastTimePos > 2 {
		_ = p.sendCommand(fmt.Sprintf(`{ "command": ["set_property", "time-pos", %f] }`, lastTimePos))
		p.timer.SetPassed(time.Duration(lastTimePos * float64(time.Second)))
	}
}

// ---------------------------------------------------------------------------
// 孤儿 mpv 进程判定（跨平台纯函数，Windows 清理实现见 mpv_player_windows.go）
// ---------------------------------------------------------------------------

// isOrphanMpvCmdline 判断一条 mpv 命令行是否为 go-musicfox 残留的孤儿进程。
// 规则：命令行含 mpvsocket-<X>（go-musicfox 专属管道命名）且 X 为有效进程号，
// X 不是当前 musicfox 实例且 X 不在存活进程集合中（宿主已消失）→ 判定为孤儿。
func isOrphanMpvCmdline(cmdline string, currentPID uint32, alivePIDs map[uint32]bool) bool {
	const marker = `mpvsocket-`
	idx := strings.Index(cmdline, marker)
	if idx < 0 {
		return false
	}
	rest := cmdline[idx+len(marker):]
	var pid uint64
	digits := 0
	for digits < len(rest) && rest[digits] >= '0' && rest[digits] <= '9' {
		pid = pid*10 + uint64(rest[digits]-'0')
		digits++
	}
	if digits == 0 {
		return false // 无数字后缀，不属于 go-musicfox 管道命名
	}
	owner := uint32(pid)
	if owner == 0 || owner == currentPID {
		return false // 无效 PID，或当前实例自己的 mpv（可能已启动），不动
	}
	return !alivePIDs[owner] // 宿主进程已不存在 → 孤儿，可清理
}

func buildMpvMediaTitle(music URLMusic) string {
	name := strings.TrimSpace(music.Name)
	if name == "" {
		return ""
	}

	var artists []string
	for _, a := range music.Artists {
		an := strings.TrimSpace(a.Name)
		if an != "" {
			artists = append(artists, an)
		}
	}
	if len(artists) == 0 {
		return sanitizeMpvTitle(name)
	}
	return sanitizeMpvTitle(name + " - " + strings.Join(artists, ", "))
}

func sanitizeMpvTitle(title string) string {
	title = strings.ReplaceAll(title, "\n", " ")
	title = strings.ReplaceAll(title, "\r", " ")
	return strings.TrimSpace(title)
}

// jsonString 将字符串转为 JSON 安全字符串（用于 IPC 命令参数）
func jsonString(s string) string {
	// 简单的 JSON 字符串转义
	s = strings.ReplaceAll(s, "\\", "\\\\")
	s = strings.ReplaceAll(s, "\"", "\\\"")
	s = strings.ReplaceAll(s, "\n", "\\n")
	s = strings.ReplaceAll(s, "\r", "\\r")
	s = strings.ReplaceAll(s, "\t", "\\t")
	return `"` + s + `"`
}

// ---------------------------------------------------------------------------
// IPC 连接管理
// ---------------------------------------------------------------------------

// getIPCConn 获取或创建持久 IPC 连接（用于发送命令）
func (p *mpvPlayer) getIPCConn() (net.Conn, error) {
	p.ipcMutex.Lock()
	defer p.ipcMutex.Unlock()

	if p.ipcConn != nil {
		slog.Debug("mpv ipc: 复用缓存连接")
		return p.ipcConn, nil
	}

	slog.Debug("mpv ipc: 创建新连接（命令连接）")
	conn, err := p.dialIPC()
	if err != nil {
		slog.Error("mpv ipc: dialIPC失败", slogx.Error(err))
		return nil, fmt.Errorf("连接MPV失败: %v", err)
	}
	p.ipcConn = conn
	// 方案A：启动排空goroutine持续读取命令连接上的事件与命令回包，
	// 防止mpv侧发送缓冲堆积满导致其IPC线程僵死（详见 drainIPCConn 注释）
	go p.drainIPCConn(conn)
	slog.Info("mpv ipc: 命令连接已建立（排空goroutine已启动）")
	return conn, nil
}

// closeIPCConn 关闭持久 IPC 连接
func (p *mpvPlayer) closeIPCConn() {
	p.ipcMutex.Lock()
	defer p.ipcMutex.Unlock()

	if p.ipcConn != nil {
		slog.Debug("mpv ipc: 关闭命令连接")
		p.ipcConn.Close()
		p.ipcConn = nil
	}
}

// drainIPCConn 持续读取并丢弃命令连接上的数据（mpv事件 + 命令回包）。
//
// 根因：mpv 的 JSON IPC（如 input/ipc-unix.c）每个客户端一个线程同时负责读写，
// 若 Go 侧只写不读，mpv 发送缓冲会随播放事件堆积至满；其 ipc_write_str 对 EAGAIN
// 采用自旋重试，导致该客户端线程卡死在写操作、从此不再读取命令，表现为播放十几首
// 歌后没声/切歌仍播上一首。排空goroutine保证 mpv 侧发送缓冲永不满。
//
// 读取失败（EOF/连接异常/被 Close）时，若该连接仍是当前缓存连接则将其置空，
// 使下一次 sendCommand 自动重连，天然获得连接失效检测与自愈。
// 注：本地旧方案（sendCommand 同步读响应）已废弃——与排空 goroutine 竞争读取
// 会导致每次命令卡 2s 超时，采用官方方案后 sendCommand 只写不读。
func (p *mpvPlayer) drainIPCConn(conn net.Conn) {
	slog.Debug("mpv ipc: 排空goroutine启动")
	buf := make([]byte, 4096)
	for {
		if _, err := conn.Read(buf); err != nil {
			slog.Warn("mpv ipc: 命令连接读取结束，丢弃缓存连接", slogx.Error(err))
			p.closeIPCConnIfSame(conn)
			return
		}
	}
}

// closeIPCConnIfSame 仅当指定连接仍是当前缓存连接时关闭并置空（供排空goroutine使用）。
// 通过身份校验，避免旧连接的排空goroutine误清掉新建立的连接。
func (p *mpvPlayer) closeIPCConnIfSame(conn net.Conn) {
	p.ipcMutex.Lock()
	defer p.ipcMutex.Unlock()

	if p.ipcConn == conn {
		slog.Debug("mpv ipc: 关闭失效命令连接")
		p.ipcConn = nil
		_ = conn.Close()
	}
}

// getProperty 读取 mpv 属性（健康检查专用）。
// 使用独立临时连接（不经缓存连接），避免与 drainIPCConn 排空 goroutine 竞争读取；
// 每次调用 dial → 发送 get_property → 读响应（2s 超时）→ 关闭。
func (p *mpvPlayer) getProperty(property string) (string, error) {
	conn, err := p.dialIPC()
	if err != nil {
		return "", err
	}
	defer conn.Close()

	cmd := fmt.Sprintf(`{ "command": ["get_property", %s], "request_id": 999999 }`, jsonString(property))
	_ = conn.SetWriteDeadline(time.Now().Add(2 * time.Second))
	if _, err := conn.Write([]byte(cmd + "\n")); err != nil {
		return "", fmt.Errorf("发送get_property失败: %v", err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	reader := bufio.NewReader(conn)
	for {
		line, rerr := reader.ReadString('\n')
		if rerr != nil && line == "" {
			return "", fmt.Errorf("读取响应超时/断开: %v", rerr)
		}
		if strings.Contains(line, "\"request_id\"") {
			return strings.TrimSpace(line), nil
		}
	}
}

// sendCommand 发送 IPC 命令到 mpv（只写不读，响应由 drainIPCConn 排空）
func (p *mpvPlayer) sendCommand(cmd string) error {
	conn, err := p.getIPCConn()
	if err != nil {
		return err
	}

	payload := cmd + "\n"
	slog.Debug("mpv sendCommand: 发送命令",
		slog.String("cmd", cmd),
		slog.Int("bytes", len(payload)),
	)

	_ = conn.SetWriteDeadline(time.Now().Add(2 * time.Second))
	_, err = conn.Write([]byte(payload))
	if err != nil {
		slog.Error("mpv sendCommand: 写入失败", slogx.Error(err))
		p.closeIPCConn()
		return fmt.Errorf("发送命令失败: %v", err)
	}
	slog.Debug("mpv sendCommand: 发送成功")
	return nil
}

// ---------------------------------------------------------------------------
// Player 接口实现
// ---------------------------------------------------------------------------

// Play 播放指定音乐（异步，通过 musicChan 发送信号）
func (p *mpvPlayer) Play(music URLMusic) {
	slog.Info("mpv Play: 收到播放请求",
		slog.String("name", music.Name),
		slog.String("url", music.URL),
		slog.Int64("songId", music.Id),
	)
	select {
	case p.musicChan <- music:
		slog.Debug("mpv Play: 已写入musicChan")
	default:
		slog.Debug("mpv Play: musicChan满，丢弃旧信号")
		select {
		case <-p.musicChan:
		default:
		}
		p.musicChan <- music
		slog.Debug("mpv Play: 丢弃后写入成功")
	}
}

// CurMusic 获取当前播放的音乐
func (p *mpvPlayer) CurMusic() URLMusic {
	return p.curMusic
}

// Pause 暂停播放
func (p *mpvPlayer) Pause() {
	slog.Info("mpv Pause: 请求暂停", slog.Any("state", p.state))
	if p.state != types.Playing {
		slog.Debug("mpv Pause: 当前状态非Playing，忽略")
		return
	}

	_ = p.sendCommand(`{ "command": ["set_property", "pause", true] }`)
	if p.timer != nil {
		slog.Debug("mpv Pause: 暂停timer")
		p.timer.Pause()
	}
	p.setState(types.Paused)
	slog.Info("mpv Pause: 完成")
}

// Resume 恢复播放
func (p *mpvPlayer) Resume() {
	slog.Info("mpv Resume: 请求恢复", slog.Any("state", p.state))
	if p.state != types.Paused && p.state != types.Stopped {
		slog.Debug("mpv Resume: 当前状态不可恢复，忽略")
		return
	}

	_ = p.sendCommand(`{ "command": ["set_property", "pause", false] }`)
	if p.timer != nil {
		slog.Debug("mpv Resume: 恢复timer")
		go p.timer.Run()
	}
	p.setState(types.Playing)
	slog.Info("mpv Resume: 完成")
}

// Stop 停止播放
func (p *mpvPlayer) Stop() {
	slog.Info("mpv Stop: 请求停止")
	_ = p.sendCommand(`{ "command": ["stop"] }`)
	if p.timer != nil {
		slog.Debug("mpv Stop: 停止timer")
		p.timer.Stop()
		p.timer = nil
	}
	p.setState(types.Stopped)
	slog.Info("mpv Stop: 完成")
}

// Toggle 切换播放/暂停状态
func (p *mpvPlayer) Toggle() {
	switch p.State() {
	case types.Paused, types.Stopped:
		p.Resume()
	case types.Playing:
		p.Pause()
	default:
		p.Resume()
	}
}

// Seek 跳转到指定时间
func (p *mpvPlayer) Seek(duration time.Duration) {
	slog.Info("mpv Seek: 跳转", slog.Duration("target", duration))
	cmd := fmt.Sprintf(`{ "command": ["set_property", "time-pos", %f] }`, duration.Seconds())
	if err := p.sendCommand(cmd); err != nil {
		slog.Error("mpv Seek: 跳转命令发送失败", slogx.Error(err))
		return
	}

	if p.timer != nil {
		slog.Debug("mpv Seek: 更新timer位置")
		p.timer.SetPassed(duration)
	}
	slog.Info("mpv Seek: 完成")
}

// PassedTime 获取已播放时间（基于 timer，不轮询 mpv）
func (p *mpvPlayer) PassedTime() time.Duration {
	pt := time.Duration(0)
	if p.timer != nil {
		pt = p.timer.Passed()
	}
	slog.Debug("mpv PassedTime", slog.Duration("passed", pt))
	return pt
}

// PlayedTime 获取从播放开始到现在的时间
func (p *mpvPlayer) PlayedTime() time.Duration {
	art := time.Duration(0)
	if p.timer != nil {
		art = p.timer.ActualRuntime()
	}
	slog.Debug("mpv PlayedTime", slog.Duration("actualRuntime", art))
	return art
}

// TimeChan 获取时间更新通道
func (p *mpvPlayer) TimeChan() <-chan time.Duration {
	return p.timeChan
}

// State 获取当前状态
func (p *mpvPlayer) State() types.State {
	return p.state
}

// StateChan 获取状态更新通道
func (p *mpvPlayer) StateChan() <-chan types.State {
	return p.stateChan
}

// setState 设置状态并通知
func (p *mpvPlayer) setState(state types.State) {
	slog.Info("mpv setState: 状态变更", slog.Any("state", state))
	p.state = state
	p.sendStateToChan(state)
}

func (p *mpvPlayer) sendStateToChan(state types.State) {
	select {
	case p.stateChan <- state:
	case <-time.After(time.Second * 2):
	}
}

// Volume 获取当前音量
func (p *mpvPlayer) Volume() int {
	return p.volume
}

// SetVolume 设置音量
func (p *mpvPlayer) SetVolume(volume int) {
	slog.Debug("mpv SetVolume", slog.Int("volume", volume))
	if volume > 100 {
		volume = 100
	}
	if volume < 0 {
		volume = 0
	}

	p.volume = volume
	_ = p.sendCommand(fmt.Sprintf(`{ "command": ["set_property", "volume", %d] }`, volume))
}

// UpVolume 增加音量
func (p *mpvPlayer) UpVolume() {
	slog.Debug("mpv UpVolume")
	if p.volume+5 >= 100 {
		p.volume = 100
	} else {
		p.volume += 5
	}
	_ = p.sendCommand(fmt.Sprintf(`{ "command": ["set_property", "volume", %d] }`, p.volume))
}

// DownVolume 降低音量
func (p *mpvPlayer) DownVolume() {
	slog.Debug("mpv DownVolume")
	if p.volume-5 <= 0 {
		p.volume = 0
	} else {
		p.volume -= 5
	}
	_ = p.sendCommand(fmt.Sprintf(`{ "command": ["set_property", "volume", %d] }`, p.volume))
}

// Close 关闭播放器，发送 quit 命令并等待 mpv 退出
func (p *mpvPlayer) Close() {
	slog.Info("mpv Close: 开始关闭播放器")

	// 持锁：确保与重启互斥（重启中则等待完成；已关闭则直接返回）
	p.restartMu.Lock()
	defer p.restartMu.Unlock()
	if p.closed.Load() {
		slog.Info("mpv Close: 播放器已关闭，直接返回")
		return
	}
	p.closed.Store(true)

	// 通知 listen/watch 退出（只 close 一次，不置 nil，修复 goroutine 永久阻塞问题）
	p.closeOnce.Do(func() {
		close(p.closeCh)
	})

	// 停止健康检查
	if p.healthTicker != nil {
		p.healthTicker.Stop()
	}

	// 停止 timer
	if p.timer != nil {
		slog.Debug("mpv Close: 停止timer")
		p.timer.Stop()
		p.timer = nil
	}

	// 关闭 IPC 命令连接
	p.closeIPCConn()

	// 发送 quit 命令让 mpv 正常退出
	if p.cmd != nil && p.cmd.Process != nil {
		slog.Info("mpv Close: 发送quit命令")
		if err := p.sendCommand(`{ "command": ["quit"] }`); err != nil {
			slog.Warn("mpv Close: quit命令发送失败（可能已断开）", slogx.Error(err))
		}

		// 等待 mpv 退出（退出信号由死亡检测 goroutine 的 Wait 提供，避免二次 Wait）
		slog.Info("mpv Close: 等待mpv进程退出", slog.Int("pid", p.cmd.Process.Pid))
		exitCh := p.exitCh
		if exitCh != nil {
			select {
			case <-exitCh:
				slog.Info("mpv Close: mpv进程正常退出")
			case <-time.After(3 * time.Second):
				slog.Warn("mpv Close: 超时未退出，强制Kill")
				_ = p.cmd.Process.Kill()
				select {
				case <-exitCh:
				case <-time.After(2 * time.Second):
					slog.Warn("mpv Close: 强制结束后仍无退出信号")
				}
			}
		}
		p.cmd = nil
	}

	slog.Info("mpv Close: 关闭完成")
}
