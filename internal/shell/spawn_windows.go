//go:build windows

package shell

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"
)

type conptySpawner struct{}

// NewSpawner 返回真实的 shell 启动器：在 ConPTY 里启动 PowerShell 或 cmd。
func NewSpawner() Spawner { return conptySpawner{} }

// systemRoot 返回 Windows 目录（通常是 C:\Windows）。
func systemRoot() string {
	if d, err := windows.GetWindowsDirectory(); err == nil && d != "" {
		return d
	}
	if d := os.Getenv("SystemRoot"); d != "" {
		return d
	}
	return `C:\Windows`
}

// command 返回程序的绝对路径和命令行。路径都在 %SystemRoot%\System32 下，不依赖 PATH。
func command(program string) (exe, cmdline string, err error) {
	sys32 := filepath.Join(systemRoot(), "System32")
	switch program {
	case "powershell":
		exe = filepath.Join(sys32, "WindowsPowerShell", "v1.0", "powershell.exe")
		cmdline = `"` + exe + `" -NoLogo -NoExit -Command "[Console]::OutputEncoding=[Text.Encoding]::UTF8"`
	case "cmd":
		exe = filepath.Join(sys32, "cmd.exe")
		cmdline = `"` + exe + `" /K chcp 65001>nul`
	default:
		return "", "", fmt.Errorf("不支持的 shell 程序 %q", program)
	}
	return exe, cmdline, nil
}

func coord(cols, rows int) windows.Coord {
	return windows.Coord{X: int16(clamp(cols)), Y: int16(clamp(rows))}
}

func clamp(n int) int {
	if n < 1 {
		return 1
	}
	if n > 32000 {
		return 32000
	}
	return n
}

// conpty 是一个运行在伪控制台里的进程。mu 保护句柄：读写等待期间持有读锁，
// 清理时持有写锁，所以句柄不会在使用中被关闭。
type conpty struct {
	mu     sync.RWMutex
	closed bool

	hpc  windows.Handle // 伪控制台
	inW  windows.Handle // 写入进程输入
	outR windows.Handle // 读取进程输出
	proc windows.Handle
	job  windows.Handle

	closeOnce sync.Once
}

func (conptySpawner) Spawn(program, dir string, cols, rows int) (Process, error) {
	exe, cmdline, err := command(program)
	if err != nil {
		return nil, err
	}
	exe16, err := windows.UTF16PtrFromString(exe)
	if err != nil {
		return nil, err
	}
	cmd16, err := windows.UTF16FromString(cmdline) // 必须可写
	if err != nil {
		return nil, err
	}
	var dir16 *uint16
	if dir != "" {
		if dir16, err = windows.UTF16PtrFromString(dir); err != nil {
			return nil, err
		}
	}

	var inR, inW, outR, outW windows.Handle
	if err := windows.CreatePipe(&inR, &inW, nil, 0); err != nil {
		return nil, fmt.Errorf("创建输入管道失败: %w", err)
	}
	if err := windows.CreatePipe(&outR, &outW, nil, 0); err != nil {
		windows.CloseHandle(inR)
		windows.CloseHandle(inW)
		return nil, fmt.Errorf("创建输出管道失败: %w", err)
	}
	var hpc windows.Handle
	err = windows.CreatePseudoConsole(coord(cols, rows), inR, outW, 0, &hpc)
	// 伪控制台持有自己的副本，这两端不再需要。
	windows.CloseHandle(inR)
	windows.CloseHandle(outW)
	if err != nil {
		windows.CloseHandle(inW)
		windows.CloseHandle(outR)
		return nil, fmt.Errorf("创建伪控制台失败: %w", err)
	}
	c := &conpty{hpc: hpc, inW: inW, outR: outR}
	fail := func(err error) (Process, error) {
		c.cleanup()
		return nil, err
	}

	al, err := windows.NewProcThreadAttributeList(1)
	if err != nil {
		return fail(fmt.Errorf("创建属性列表失败: %w", err))
	}
	defer al.Delete()
	// 属性值就是 HPCON 本身（不是指向它的指针），这里按位重新解释，避免 uintptr 到 Pointer 的转换。
	if err := al.Update(windows.PROC_THREAD_ATTRIBUTE_PSEUDOCONSOLE, *(*unsafe.Pointer)(unsafe.Pointer(&hpc)), unsafe.Sizeof(hpc)); err != nil {
		return fail(fmt.Errorf("设置伪控制台属性失败: %w", err))
	}

	var si windows.StartupInfoEx
	si.StartupInfo.Cb = uint32(unsafe.Sizeof(si))
	si.ProcThreadAttributeList = al.List()
	var pi windows.ProcessInformation
	flags := uint32(windows.EXTENDED_STARTUPINFO_PRESENT | windows.CREATE_SUSPENDED | windows.CREATE_UNICODE_ENVIRONMENT)
	if err := windows.CreateProcess(exe16, &cmd16[0], nil, nil, false, flags, nil, dir16, &si.StartupInfo, &pi); err != nil {
		return fail(fmt.Errorf("启动 %s 失败: %w", program, err))
	}
	c.proc = pi.Process
	killNow := func(err error) (Process, error) {
		_ = windows.TerminateProcess(pi.Process, 1)
		windows.CloseHandle(pi.Thread)
		return fail(err)
	}

	// 先放进 Job（关闭 Job 时杀掉整个进程树），再恢复运行。
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return killNow(fmt.Errorf("创建 Job 失败: %w", err))
	}
	c.job = job
	var info windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	info.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	if _, err := windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation, uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info))); err != nil {
		return killNow(fmt.Errorf("设置 Job 失败: %w", err))
	}
	if err := windows.AssignProcessToJobObject(job, pi.Process); err != nil {
		return killNow(fmt.Errorf("加入 Job 失败: %w", err))
	}
	if _, err := windows.ResumeThread(pi.Thread); err != nil {
		return killNow(fmt.Errorf("恢复进程失败: %w", err))
	}
	windows.CloseHandle(pi.Thread)
	return c, nil
}

func (c *conpty) Read(p []byte) (int, error) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.closed {
		return 0, io.EOF
	}
	if len(p) == 0 {
		return 0, nil
	}
	var n uint32
	if err := windows.ReadFile(c.outR, p, &n, nil); err != nil {
		if n > 0 {
			return int(n), nil
		}
		if errors.Is(err, windows.ERROR_BROKEN_PIPE) || errors.Is(err, windows.ERROR_PIPE_NOT_CONNECTED) || errors.Is(err, windows.ERROR_INVALID_HANDLE) {
			return 0, io.EOF
		}
		return 0, err
	}
	return int(n), nil
}

func (c *conpty) Write(p []byte) (int, error) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.closed {
		return 0, io.ErrClosedPipe
	}
	total := 0
	for total < len(p) {
		var n uint32
		if err := windows.WriteFile(c.inW, p[total:], &n, nil); err != nil {
			return total, err
		}
		total += int(n)
	}
	return total, nil
}

func (c *conpty) Resize(cols, rows int) error {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.closed {
		return io.ErrClosedPipe
	}
	return windows.ResizePseudoConsole(c.hpc, coord(cols, rows))
}

func (c *conpty) Wait() error {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.closed || c.proc == 0 {
		return nil
	}
	_, err := windows.WaitForSingleObject(c.proc, windows.INFINITE)
	return err
}

func (c *conpty) Kill() error {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.closed || c.proc == 0 {
		return nil
	}
	return windows.TerminateProcess(c.proc, 1)
}

// Close 关闭伪控制台、管道和 Job（Job 关闭时杀掉进程树）。可重复调用，不阻塞：
// 老版本 Windows 的 ClosePseudoConsole 在输出没读完时会卡住，所以放到后台，并同时排空输出。
func (c *conpty) Close() error {
	c.closeOnce.Do(func() { go c.cleanup() })
	return nil
}

func (c *conpty) cleanup() {
	c.mu.RLock()
	hpc, outR, proc := c.hpc, c.outR, c.proc
	if proc != 0 {
		_ = windows.TerminateProcess(proc, 1) // 让正在 Wait 的 goroutine 返回，否则下面拿不到写锁
	}
	c.mu.RUnlock()

	drained := make(chan struct{})
	go func() {
		defer close(drained)
		buf := make([]byte, 4096)
		for {
			var n uint32
			if err := windows.ReadFile(outR, buf, &n, nil); err != nil {
				return
			}
		}
	}()
	if hpc != 0 {
		windows.ClosePseudoConsole(hpc)
	}
	<-drained

	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return
	}
	c.closed = true
	for _, h := range []*windows.Handle{&c.inW, &c.outR, &c.job, &c.proc} {
		if *h != 0 {
			windows.CloseHandle(*h) // 关闭 job 时杀掉里面的所有进程
			*h = 0
		}
	}
	c.hpc = 0
}
