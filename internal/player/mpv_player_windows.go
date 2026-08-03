//go:build windows

package player

import (
	"fmt"
	"log/slog"
	"os"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/go-musicfox/go-musicfox/utils/slogx"
)

// ---------------------------------------------------------------------------
// Windows Job Object：musicfox 被强杀/崩溃时回收自己启动的 mpv
// ---------------------------------------------------------------------------

// attachJobToProcess 将 mpv 进程挂入 Job Object（JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE）。
// musicfox 异常退出（被 Stop-Process -Force 等强杀）时，进程结束、job 最后一个句柄
// 关闭，Windows 自动终止 job 内所有进程，避免 mpv 残留。
// job handle 存入 p.jobHandle 且不主动关闭（进程退出时系统回收，KILL_ON_JOB_CLOSE 生效）。
func (p *mpvPlayer) attachJobToProcess() error {
	if p.cmd == nil || p.cmd.Process == nil {
		return fmt.Errorf("mpv进程未启动")
	}
	pid := uint32(p.cmd.Process.Pid)
	jobName := fmt.Sprintf("go-musicfox-mpv-%d", pid)
	namePtr, err := windows.UTF16PtrFromString(jobName)
	if err != nil {
		return fmt.Errorf("编码Job名称失败: %v", err)
	}

	job, err := windows.CreateJobObject(nil, namePtr)
	if err != nil {
		return fmt.Errorf("CreateJobObject失败: %v", err)
	}

	// 设置 KILL_ON_JOB_CLOSE
	info := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{
		BasicLimitInformation: windows.JOBOBJECT_BASIC_LIMIT_INFORMATION{
			LimitFlags: windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE,
		},
	}
	if _, err := windows.SetInformationJobObject(
		job,
		windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&info)),
		uint32(unsafe.Sizeof(info)),
	); err != nil {
		windows.CloseHandle(job)
		return fmt.Errorf("SetInformationJobObject失败: %v", err)
	}

	// 进程已由 exec.Command 启动，直接 Assign
	procHandle, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, pid)
	if err != nil {
		windows.CloseHandle(job)
		return fmt.Errorf("OpenProcess失败(pid=%d): %v", pid, err)
	}
	err = windows.AssignProcessToJobObject(job, procHandle)
	windows.CloseHandle(procHandle)
	if err != nil {
		// 进程已在其他 job 中（如从已挂 KILL_ON_JOB_CLOSE 的 shell/终端 job 启动）时不致命，仅记录
		windows.CloseHandle(job)
		return fmt.Errorf("AssignProcessToJobObject失败: %v", err)
	}

	p.jobHandle = uintptr(job)
	slog.Info("mpv daemon: Job Object挂接成功", slog.Int("pid", int(pid)), slog.String("job", jobName))
	return nil
}

// ---------------------------------------------------------------------------
// 历史孤儿 mpv 清理：旧版本（无 Job Object）异常退出后残留的 mpv.exe
// ---------------------------------------------------------------------------

// cleanupOrphanMpv 清理 go-musicfox 历史遗留的孤儿 mpv 进程，启动时调用一次。
// 策略：枚举系统进程，找出 mpv.exe 且命令行含 \\.\pipe\mpvsocket-<X>（go-musicfox
// 专属管道命名）的进程；若 X 对应的 musicfox 进程已不存在（宿主异常退出残留），
// 则 TerminateProcess。X 为当前实例 PID 或宿主仍存活的均不动，命令行不匹配的
// （用户手动开的 mpv）也绝不动。
//
// 命令行获取方案评估：
//   - WMI/powershell（Get-CimInstance）：慢（秒级）且依赖外部进程，启动阻塞明显
//   - CreateToolhelp32Snapshot + 读 PEB：纯 Go、毫秒级、无外部依赖；代价是 PEB
//     偏移与架构相关（amd64/386 两套），其他架构读取失败时保守跳过清理
//
// 采用 PEB 方案（readProcessCmdline）。
func cleanupOrphanMpv() error {
	snapshot, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return fmt.Errorf("CreateToolhelp32Snapshot失败: %v", err)
	}
	defer windows.CloseHandle(snapshot)

	// 第一遍：收集所有存活 PID + mpv.exe 进程列表
	alive := make(map[uint32]bool)
	var mpvPIDs []uint32
	var entry windows.ProcessEntry32
	entry.Size = uint32(unsafe.Sizeof(entry))
	for err := windows.Process32First(snapshot, &entry); err == nil; err = windows.Process32Next(snapshot, &entry) {
		alive[entry.ProcessID] = true
		if strings.EqualFold(windows.UTF16ToString(entry.ExeFile[:]), "mpv.exe") {
			mpvPIDs = append(mpvPIDs, entry.ProcessID)
		}
	}

	currentPID := uint32(os.Getpid())
	killed := 0
	for _, pid := range mpvPIDs {
		cmdline, err := readProcessCmdline(pid)
		if err != nil {
			// 权限不足/进程已退出等情况，保守跳过
			slog.Debug("mpv orphan: 读取命令行失败", slog.Int("pid", int(pid)), slogx.Error(err))
			continue
		}
		if !isOrphanMpvCmdline(cmdline, currentPID, alive) {
			continue
		}
		handle, err := windows.OpenProcess(windows.PROCESS_TERMINATE, false, pid)
		if err != nil {
			slog.Warn("mpv orphan: 打开进程失败", slog.Int("pid", int(pid)), slogx.Error(err))
			continue
		}
		if err := windows.TerminateProcess(handle, 1); err != nil {
			slog.Warn("mpv orphan: 终止失败", slog.Int("pid", int(pid)), slogx.Error(err))
			windows.CloseHandle(handle)
			continue
		}
		windows.CloseHandle(handle)
		killed++
		slog.Info("mpv orphan: 已清理孤儿mpv进程", slog.Int("pid", int(pid)))
	}
	if killed > 0 {
		slog.Info("mpv orphan: 孤儿清理完成", slog.Int("killed", killed))
	}
	return nil
}

// processBasicInformation NtQueryInformationProcess(ProcessBasicInformation) 返回值
type processBasicInformation struct {
	ExitStatus                   uint32
	PebBaseAddress               uintptr
	AffinityMask                 uintptr
	BasePriority                 int32
	UniqueProcessID              uintptr
	InheritedFromUniqueProcessID uintptr
}

// unicodeString 与 Windows UNICODE_STRING 布局一致
type unicodeString struct {
	Length        uint16
	MaximumLength uint16
	Buffer        uintptr
}

var procNtQueryInformationProcess = windows.NewLazySystemDLL("ntdll.dll").NewProc("NtQueryInformationProcess")

// readProcessCmdline 通过 PEB 读取进程命令行（仅本二进制同位数架构可靠，失败返回 error）
func readProcessCmdline(pid uint32) (string, error) {
	handle, err := windows.OpenProcess(windows.PROCESS_QUERY_INFORMATION|windows.PROCESS_VM_READ, false, pid)
	if err != nil {
		return "", fmt.Errorf("OpenProcess失败: %v", err)
	}
	defer windows.CloseHandle(handle)

	var pbi processBasicInformation
	r1, _, e1 := procNtQueryInformationProcess.Call(
		uintptr(handle),
		0, // ProcessBasicInformation
		uintptr(unsafe.Pointer(&pbi)),
		unsafe.Sizeof(pbi),
		0,
	)
	if r1 != 0 {
		return "", fmt.Errorf("NtQueryInformationProcess失败: 0x%x %v", uint32(r1), e1)
	}
	if pbi.PebBaseAddress == 0 {
		return "", fmt.Errorf("PebBaseAddress为空")
	}

	// PEB.ProcessParameters 与 RTL_USER_PROCESS_PARAMETERS.CommandLine 偏移（按本进程位数）
	var paramsOffset, cmdlineOffset uintptr
	if unsafe.Sizeof(uintptr(0)) == 8 {
		paramsOffset = 0x20  // x64: PEB.ProcessParameters
		cmdlineOffset = 0x70 // x64: RTL_USER_PROCESS_PARAMETERS.CommandLine
	} else {
		paramsOffset = 0x10 // x86
		cmdlineOffset = 0x40
	}

	var paramsPtr uintptr
	if err := readProcessMemory(handle, pbi.PebBaseAddress+paramsOffset, unsafe.Pointer(&paramsPtr), unsafe.Sizeof(paramsPtr)); err != nil {
		return "", err
	}
	if paramsPtr == 0 {
		return "", fmt.Errorf("ProcessParameters为空")
	}

	var cmdline unicodeString
	if err := readProcessMemory(handle, paramsPtr+cmdlineOffset, unsafe.Pointer(&cmdline), unsafe.Sizeof(cmdline)); err != nil {
		return "", err
	}
	if cmdline.Buffer == 0 || cmdline.Length == 0 || cmdline.Length%2 != 0 {
		return "", fmt.Errorf("命令行缓冲区无效")
	}
	buf := make([]uint16, cmdline.Length/2)
	if err := readProcessMemory(handle, cmdline.Buffer, unsafe.Pointer(&buf[0]), uintptr(cmdline.Length)); err != nil {
		return "", err
	}
	return windows.UTF16ToString(buf), nil
}

// readProcessMemory 包装 windows.ReadProcessMemory（只读不校验读取字节数）
func readProcessMemory(handle windows.Handle, addr uintptr, out unsafe.Pointer, size uintptr) error {
	return windows.ReadProcessMemory(handle, addr, (*byte)(out), size, nil)
}
