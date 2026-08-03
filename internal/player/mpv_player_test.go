package player

import (
	"strings"
	"testing"
)

func TestBuildDaemonArgs(t *testing.T) {
	ipcPath := `\\.\pipe\mpvsocket-1234`
	logPath := `C:\Users\StarL\AppData\Local\Temp\mpvipc-1234.log`
	args := buildDaemonArgs(ipcPath, logPath, 66)

	wants := []string{
		"--no-video",
		"--no-terminal",
		`--input-ipc-server=\\.\pipe\mpvsocket-1234`,
		"--idle",
		"--cache=yes",
		"--demuxer-max-bytes=120MiB",
		"--demuxer-readahead-secs=120",
		`--log-file=C:\Users\StarL\AppData\Local\Temp\mpvipc-1234.log`,
		"--audio-device=auto",
		"--input-media-keys=no",
		"--media-controls=no",
		"--volume=66",
	}
	if len(args) != len(wants) {
		t.Fatalf("参数个数 = %d, want %d: %v", len(args), len(wants), args)
	}
	for i, want := range wants {
		if args[i] != want {
			t.Errorf("args[%d] = %q, want %q", i, args[i], want)
		}
	}

	// 管道名格式必须带 go-musicfox 专属命名（孤儿清理依赖 mpvsocket-<pid> 约定）
	joined := strings.Join(args, " ")
	if !strings.Contains(joined, "mpvsocket-1234") {
		t.Errorf("args 缺少管道名 mpvsocket-1234: %s", joined)
	}
}

func TestBuildDaemonArgsUnixPath(t *testing.T) {
	// Unix socket 路径（非 Windows 平台实际调用形态）
	args := buildDaemonArgs("/tmp/mpvsocket", "/tmp/mpvipc.log", 50)
	joined := strings.Join(args, " ")
	if !strings.Contains(joined, "--input-ipc-server=/tmp/mpvsocket") {
		t.Errorf("缺少 unix ipc 路径: %s", joined)
	}
	if !strings.Contains(joined, "--volume=50") {
		t.Errorf("缺少音量参数: %s", joined)
	}
}

func TestIsOrphanMpvCmdline(t *testing.T) {
	alive := map[uint32]bool{
		100: true,
		200: true,
		300: true,
	}

	cases := []struct {
		name    string
		cmdline string
		current uint32
		alive   map[uint32]bool
		want    bool
	}{
		{
			name:    "匹配管道名且宿主存活（另一个musicfox实例）",
			cmdline: `"C:\Apps\mpv\mpv.exe" --idle --input-ipc-server=\\.\pipe\mpvsocket-200 --no-video`,
			current: 300,
			alive:   alive,
			want:    false,
		},
		{
			name:    "匹配管道名但宿主已死（孤儿，应清理）",
			cmdline: `"C:\Apps\mpv\mpv.exe" --idle --input-ipc-server=\\.\pipe\mpvsocket-999 --no-video`,
			current: 300,
			alive:   alive,
			want:    true,
		},
		{
			name:    "当前实例自己的管道（可能已启动，不动）",
			cmdline: `"C:\Apps\mpv\mpv.exe" --idle --input-ipc-server=\\.\pipe\mpvsocket-300 --no-video`,
			current: 300,
			alive:   alive,
			want:    false,
		},
		{
			name:    "非 mpv 命令行（无 mpvsocket 匹配）",
			cmdline: `"C:\Apps\mpv\mpv.exe" --idle --input-ipc-server=/tmp/mpvsocket --no-video`,
			current: 300,
			alive:   alive,
			want:    false,
		},
		{
			name:    "用户手动开的 mpv（无 go-musicfox 管道参数）",
			cmdline: `"C:\Apps\mpv\mpv.exe" --playlist=play.m3u`,
			current: 300,
			alive:   alive,
			want:    false,
		},
		{
			name:    "管道名无数字后缀（不属于约定命名）",
			cmdline: `"C:\Apps\mpv\mpv.exe" --input-ipc-server=\\.\pipe\mpvsocket-abc`,
			current: 300,
			alive:   alive,
			want:    false,
		},
		{
			name:    "裸 mpvsocket 前缀也识别（约定命名空间）",
			cmdline: `mpv --input-ipc-server=mpvsocket-999`,
			current: 300,
			alive:   alive,
			want:    true,
		},
		{
			name:    "数字后带引号仍解析",
			cmdline: `"C:\Apps\mpv\mpv.exe" "--input-ipc-server=\\.\pipe\mpvsocket-999"`,
			current: 300,
			alive:   alive,
			want:    true,
		},
		{
			name:    "数字溢出 uint32 视为无效（保守不杀）",
			cmdline: `mpv --input-ipc-server=\\.\pipe\mpvsocket-4294967296`,
			current: 300,
			alive:   alive,
			want:    false,
		},
		{
			name:    "存活集合为空（枚举异常时的保守行为）",
			cmdline: `mpv --input-ipc-server=\\.\pipe\mpvsocket-999`,
			current: 300,
			alive:   map[uint32]bool{},
			want:    true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := isOrphanMpvCmdline(tc.cmdline, tc.current, tc.alive)
			if got != tc.want {
				t.Errorf("isOrphanMpvCmdline(%q, %d, %v) = %v, want %v", tc.cmdline, tc.current, tc.alive, got, tc.want)
			}
		})
	}
}

func TestParseTimePos(t *testing.T) {
	cases := []struct {
		resp string
		want float64
		ok   bool
	}{
		{`{"request_id":1,"error":"success","data":123.456}`, 123.456, true},
		{`{"request_id":2,"error":"success","data":0.0}`, 0.0, true},
		{`{"request_id":3,"error":"success","data":1.234e2}`, 123.4, true},
		{`{"request_id":4,"error":"success","data":null}`, 0, false},              // 未播放
		{`{"request_id":5,"error":"property unavailable"}`, 0, false},             // 无 data
		{`{"event":"property-change","name":"pause","data":true}`, 0, false},      // 事件行 data 非数值
		{`{"event":"property-change","name":"time-pos","data":12.5}`, 12.5, true}, // 事件行数值可解析
		{``, 0, false},
	}
	for _, tc := range cases {
		got, ok := parseTimePos(tc.resp)
		if ok != tc.ok {
			t.Errorf("parseTimePos(%q) ok = %v, want %v", tc.resp, ok, tc.ok)
			continue
		}
		if ok && got != tc.want {
			t.Errorf("parseTimePos(%q) = %v, want %v", tc.resp, got, tc.want)
		}
	}
}
