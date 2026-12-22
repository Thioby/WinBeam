package main

// A thin layer over Win32: COM, desktops, the main display, starting processes.

import (
	"errors"
	"fmt"
	"os"
	"runtime"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	user32   = windows.NewLazySystemDLL("user32.dll")
	gdi32    = windows.NewLazySystemDLL("gdi32.dll")
	kernel32 = windows.NewLazySystemDLL("kernel32.dll")
	dxgi     = windows.NewLazySystemDLL("dxgi.dll")
	iphlpapi = windows.NewLazySystemDLL("iphlpapi.dll")

	pOpenInputDesktop          = user32.NewProc("OpenInputDesktop")
	pSetThreadDesktop          = user32.NewProc("SetThreadDesktop")
	pCloseDesktop              = user32.NewProc("CloseDesktop")
	pGetUserObjectInformation  = user32.NewProc("GetUserObjectInformationW")
	pSetProcessDpiAwarenessCtx = user32.NewProc("SetProcessDpiAwarenessContext")
	pSetThreadExecutionState   = kernel32.NewProc("SetThreadExecutionState")
	pCreateDXGIFactory1        = dxgi.NewProc("CreateDXGIFactory1")
)

// comObj points at a COM object, whose first field is its method table.
type comObj struct{ vtbl *[64]uintptr }

func (o *comObj) call(idx int, args ...uintptr) error {
	a := append([]uintptr{uintptr(unsafe.Pointer(o))}, args...)
	r, _, _ := syscall.SyscallN(o.vtbl[idx], a...)
	if int32(r) < 0 {
		return fmt.Errorf("COM method %d: 0x%08x", idx, uint32(r))
	}
	return nil
}

func (o *comObj) release() {
	if o != nil {
		syscall.SyscallN(o.vtbl[2], uintptr(unsafe.Pointer(o)))
	}
}

func mustGUID(s string) windows.GUID {
	g, err := windows.GUIDFromString(s)
	if err != nil {
		panic(err)
	}
	return g
}

type display struct {
	Adapter, Output int
	W, H            int
}

// primaryDisplay finds the main display: the one whose top left corner is 0,0.
func primaryDisplay() (display, error) {
	iid := mustGUID("{770aae78-f26f-4dba-a829-253c83d1b387}")
	var f *comObj
	if r, _, _ := pCreateDXGIFactory1.Call(uintptr(unsafe.Pointer(&iid)), uintptr(unsafe.Pointer(&f))); int32(r) < 0 {
		return display{}, fmt.Errorf("DXGI: 0x%x", uint32(r))
	}
	defer f.release()
	for a := 0; a < 16; a++ {
		var ad *comObj
		if f.call(7, uintptr(a), uintptr(unsafe.Pointer(&ad))) != nil {
			break
		}
		for o := 0; o < 16; o++ {
			var out *comObj
			if ad.call(7, uintptr(o), uintptr(unsafe.Pointer(&out))) != nil {
				break
			}
			var d struct {
				Name       [32]uint16
				L, T, R, B int32
				Attached   int32
				Rotation   uint32
				Monitor    uintptr
			}
			err := out.call(7, uintptr(unsafe.Pointer(&d)))
			out.release()
			if err == nil && d.Attached != 0 && d.L == 0 && d.T == 0 {
				ad.release()
				return display{a, o, int(d.R), int(d.B)}, nil
			}
		}
		ad.release()
	}
	return display{}, errors.New("no active display")
}

type gpu struct {
	Luid string `json:"luid"` // as in Windows performance counter names
	Name string `json:"name"`
}

// gpus lists real graphics cards, without the software one.
func gpus() []gpu {
	out := []gpu{}
	iid := mustGUID("{770aae78-f26f-4dba-a829-253c83d1b387}")
	var f *comObj
	if r, _, _ := pCreateDXGIFactory1.Call(uintptr(unsafe.Pointer(&iid)), uintptr(unsafe.Pointer(&f))); int32(r) < 0 {
		return out
	}
	defer f.release()
	for a := 0; a < 16; a++ {
		var ad *comObj
		if f.call(7, uintptr(a), uintptr(unsafe.Pointer(&ad))) != nil {
			break
		}
		var d struct {
			Name                        [128]uint16
			Vendor, Device, Subsys, Rev uint32
			Mem                         [3]uintptr
			Low                         uint32
			High                        int32
		}
		err := ad.call(8, uintptr(unsafe.Pointer(&d)))
		ad.release()
		if err == nil && d.Vendor != 0x1414 {
			out = append(out, gpu{fmt.Sprintf("luid_0x%08x_0x%08x", uint32(d.High), d.Low), windows.UTF16ToString(d.Name[:])})
		}
	}
	return out
}

func setDPIAware() {
	pSetProcessDpiAwarenessCtx.Call(^uintptr(3)) // PER_MONITOR_AWARE_V2 = -4
}

// ---- desktops: Default (the usual one) and Winlogon (sign-in screen, UAC) ----

const desktopAccess = 0x10000000 // GENERIC_ALL

var inputDesktop atomic.Value // string

func currentInputDesktop() string {
	s, _ := inputDesktop.Load().(string)
	if s == "" {
		return "Default"
	}
	return s
}

func openInputDesktop() (uintptr, string) {
	h, _, _ := pOpenInputDesktop.Call(0, 0, desktopAccess)
	if h == 0 {
		return 0, ""
	}
	var buf [128]uint16
	var n uint32
	pGetUserObjectInformation.Call(h, 2, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)*2), uintptr(unsafe.Pointer(&n)))
	return h, windows.UTF16ToString(buf[:])
}

// watchDesktop tracks which desktop is visible and reports changes.
func watchDesktop(changed func(string)) {
	for ; ; time.Sleep(150 * time.Millisecond) {
		h, name := openInputDesktop()
		if h == 0 {
			continue
		}
		pCloseDesktop.Call(h)
		if name != "" && name != currentInputDesktop() {
			inputDesktop.Store(name)
			changed(name)
		}
	}
}

// deskThread keeps the current thread attached to the visible desktop.
// The caller must hold runtime.LockOSThread.
type deskThread struct {
	name string
	h    uintptr
}

func (d *deskThread) follow() {
	want := currentInputDesktop()
	if d.name == want {
		return
	}
	h, name := openInputDesktop()
	if h == 0 {
		return
	}
	if r, _, _ := pSetThreadDesktop.Call(h); r == 0 {
		pCloseDesktop.Call(h)
		return
	}
	if d.h != 0 {
		pCloseDesktop.Call(d.h)
	}
	d.h, d.name = h, name
}

// keepAwake stops the PC and its display from sleeping while someone watches.
func keepAwake(active func() bool) {
	runtime.LockOSThread()
	was := false
	for ; ; time.Sleep(time.Second) {
		if on := active(); on != was {
			was = on
			f := uintptr(0x80000000) // ES_CONTINUOUS
			if on {
				f |= 1 | 2 // SYSTEM_REQUIRED | DISPLAY_REQUIRED
			}
			pSetThreadExecutionState.Call(f)
		}
	}
}

// ---- processes ----

type child struct {
	proc   windows.Handle
	job    windows.Handle
	Stdin  *os.File
	Stdout *os.File
	Stderr *os.File
	killed atomic.Bool
}

func newKillJob() (windows.Handle, error) {
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return 0, err
	}
	var li windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	li.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	_, err = windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation, uintptr(unsafe.Pointer(&li)), uint32(unsafe.Sizeof(li)))
	if err != nil {
		windows.CloseHandle(job)
		return 0, err
	}
	return job, nil
}

func cmdline(args []string) string {
	q := make([]string, len(args))
	for i, a := range args {
		q[i] = syscall.EscapeArg(a)
	}
	return strings.Join(q, " ")
}

// startOnDesktop starts a program on the given desktop. os/exec cannot do that,
// and capturing the sign-in screen and UAC prompts is impossible without it.
func startOnDesktop(desktop string, args ...string) (*child, error) {
	c := &child{}
	inR, inW, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	outR, outW, err := os.Pipe()
	if err != nil {
		inR.Close()
		inW.Close()
		return nil, err
	}
	errR, errW, err := os.Pipe()
	if err != nil {
		inR.Close()
		inW.Close()
		outR.Close()
		outW.Close()
		return nil, err
	}
	c.Stdin, c.Stdout, c.Stderr = inW, outR, errR
	defer inR.Close()
	defer outW.Close()
	defer errW.Close()
	fail := func(err error) (*child, error) {
		inW.Close()
		outR.Close()
		errR.Close()
		return nil, err
	}

	hs := []windows.Handle{windows.Handle(inR.Fd()), windows.Handle(outW.Fd()), windows.Handle(errW.Fd())}
	for _, h := range hs {
		if err := windows.SetHandleInformation(h, windows.HANDLE_FLAG_INHERIT, windows.HANDLE_FLAG_INHERIT); err != nil {
			return fail(err)
		}
	}
	// The child inherits just these three handles, not our network sockets.
	al, err := windows.NewProcThreadAttributeList(1)
	if err != nil {
		return fail(err)
	}
	defer al.Delete()
	if err := al.Update(windows.PROC_THREAD_ATTRIBUTE_HANDLE_LIST, unsafe.Pointer(&hs[0]), uintptr(len(hs))*unsafe.Sizeof(hs[0])); err != nil {
		return fail(err)
	}
	var si windows.StartupInfoEx
	si.Cb = uint32(unsafe.Sizeof(si))
	si.Flags = windows.STARTF_USESTDHANDLES
	si.StdInput, si.StdOutput, si.StdErr = hs[0], hs[1], hs[2]
	si.Desktop, _ = windows.UTF16PtrFromString(`winsta0\` + desktop)
	si.ProcThreadAttributeList = al.List()
	exe, _ := windows.UTF16PtrFromString(args[0])
	cl, err := windows.UTF16PtrFromString(cmdline(args))
	if err != nil {
		return fail(err)
	}
	if c.job, err = newKillJob(); err != nil {
		return fail(err)
	}
	var pi windows.ProcessInformation
	err = windows.CreateProcess(exe, cl, nil, nil, true,
		windows.CREATE_NO_WINDOW|windows.CREATE_SUSPENDED|windows.EXTENDED_STARTUPINFO_PRESENT|windows.ABOVE_NORMAL_PRIORITY_CLASS,
		nil, nil, &si.StartupInfo, &pi)
	runtime.KeepAlive(hs)
	if err != nil {
		windows.CloseHandle(c.job)
		return fail(err)
	}
	c.proc = pi.Process
	if err := windows.AssignProcessToJobObject(c.job, pi.Process); err != nil {
		windows.TerminateProcess(pi.Process, 1)
		windows.CloseHandle(pi.Thread)
		windows.CloseHandle(pi.Process)
		windows.CloseHandle(c.job)
		return fail(err)
	}
	windows.ResumeThread(pi.Thread)
	windows.CloseHandle(pi.Thread)
	return c, nil
}

func (c *child) kill() {
	if c.killed.CompareAndSwap(false, true) {
		windows.CloseHandle(c.job) // ends the process too
		windows.CloseHandle(c.proc)
		c.Stdin.Close()
	}
}
