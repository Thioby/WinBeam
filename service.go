package main

import (
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/mgr"
)

var errNotAdmin = &userError{"not_admin", "administrator rights are required"}

func programDir() string { return filepath.Join(os.Getenv("ProgramFiles"), appName) }

type service struct{}

// Execute keeps exactly one agent running in the active Windows session.
func (*service) Execute(_ []string, req <-chan svc.ChangeRequest, st chan<- svc.Status) (bool, uint32) {
	st <- svc.Status{State: svc.StartPending}
	job, err := newKillJob()
	if err != nil {
		log.Printf("job: %v", err)
		return true, 1
	}
	defer windows.CloseHandle(job)
	st <- svc.Status{State: svc.Running, Accepts: svc.AcceptStop | svc.AcceptShutdown}

	var proc windows.Handle
	var sess uint32
	var next time.Time
	delay := time.Second
	started := time.Time{}
	stop := func() {
		if proc != 0 {
			windows.TerminateProcess(proc, 0)
			windows.WaitForSingleObject(proc, 3000)
			windows.CloseHandle(proc)
			proc = 0
		}
	}
	defer stop()
	tick := time.NewTicker(500 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case r := <-req:
			switch r.Cmd {
			case svc.Interrogate:
				st <- r.CurrentStatus
			case svc.Stop, svc.Shutdown:
				st <- svc.Status{State: svc.StopPending}
				return false, 0
			}
		case <-tick.C:
			cur := windows.WTSGetActiveConsoleSessionId()
			if proc != 0 {
				if ev, _ := windows.WaitForSingleObject(proc, 0); ev == windows.WAIT_OBJECT_0 {
					windows.CloseHandle(proc)
					proc = 0
					if time.Since(started) > time.Minute {
						delay = time.Second
					}
					next = time.Now().Add(delay)
					delay = min(delay*2, 30*time.Second)
				} else if cur != sess {
					log.Printf("session changed %d -> %d", sess, cur)
					stop()
					next = time.Now()
				}
			}
			if proc == 0 && cur != 0xFFFFFFFF && time.Now().After(next) {
				if proc, err = startAgent(cur, job); err != nil {
					log.Printf("starting the agent: %v", err)
					next = time.Now().Add(5 * time.Second)
					continue
				}
				sess, started = cur, time.Now()
				log.Printf("agent started in session %d", cur)
			}
		}
	}
}

// startAgent runs the agent as SYSTEM in the user's session. Nothing less can
// reach the sign-in screen and UAC prompts.
func startAgent(session uint32, job windows.Handle) (windows.Handle, error) {
	var self, tok windows.Token
	if err := windows.OpenProcessToken(windows.CurrentProcess(), windows.TOKEN_ALL_ACCESS, &self); err != nil {
		return 0, err
	}
	defer self.Close()
	if err := windows.DuplicateTokenEx(self, windows.MAXIMUM_ALLOWED, nil, windows.SecurityImpersonation, windows.TokenPrimary, &tok); err != nil {
		return 0, err
	}
	defer tok.Close()
	if err := windows.SetTokenInformation(tok, windows.TokenSessionId, (*byte)(unsafe.Pointer(&session)), 4); err != nil {
		return 0, err
	}
	exe, err := os.Executable()
	if err != nil {
		return 0, err
	}
	var si windows.StartupInfo
	si.Cb = uint32(unsafe.Sizeof(si))
	si.Desktop, _ = windows.UTF16PtrFromString(`winsta0\Default`)
	app, _ := windows.UTF16PtrFromString(exe)
	cl, _ := windows.UTF16PtrFromString(cmdline([]string{exe, "agent"}))
	var pi windows.ProcessInformation
	if err := windows.CreateProcessAsUser(tok, app, cl, nil, nil, false, windows.CREATE_NO_WINDOW|windows.CREATE_SUSPENDED, nil, nil, &si, &pi); err != nil {
		return 0, err
	}
	defer windows.CloseHandle(pi.Thread)
	if err := windows.AssignProcessToJobObject(job, pi.Process); err != nil {
		windows.TerminateProcess(pi.Process, 1)
		windows.CloseHandle(pi.Process)
		return 0, err
	}
	windows.ResumeThread(pi.Thread)
	return pi.Process, nil
}

// ---- installation ----

func run(name string, args ...string) error {
	out, err := exec.Command(name, args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("%s: %v: %s", name, err, out)
	}
	return nil
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	// A running program cannot be overwritten, but it can be renamed.
	os.Remove(dst + ".old")
	if os.Remove(dst) != nil {
		os.Rename(dst, dst+".old")
	}
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

const (
	guiName = appName + ".exe"
	ctlName = "winbeamctl.exe"
)

func fileExists(p string) bool { _, err := os.Stat(p); return err == nil }

func shortcutPath() string {
	return filepath.Join(os.Getenv("ProgramData"), `Microsoft\Windows\Start Menu\Programs\`+appName+".lnk")
}

// shortcut adds the settings window to the Start menu.
func shortcut(target string) error {
	return run("powershell", "-NoProfile", "-Command",
		"$s=(New-Object -ComObject WScript.Shell).CreateShortcut('"+shortcutPath()+"');$s.TargetPath='"+target+"';$s.Save()")
}

func stopService(s *mgr.Service) {
	s.Control(svc.Stop)
	for i := 0; i < 50; i++ {
		if q, err := s.Query(); err != nil || q.State == svc.Stopped {
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
}

func install() error {
	if !windows.GetCurrentProcessToken().IsElevated() {
		return errNotAdmin
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	m, err := mgr.Connect()
	if err != nil {
		return err
	}
	defer m.Disconnect()
	s, err := m.OpenService(appName)
	if err == nil {
		stopService(s)
	} else {
		s = nil
	}
	// Only administrators can write to these two directories, so nobody else can
	// replace files that run as SYSTEM.
	if err := os.MkdirAll(programDir(), 0o755); err != nil {
		return err
	}
	if err := os.MkdirAll(dataDir(), 0o700); err != nil {
		return err
	}
	if err := run("icacls", dataDir(), "/inheritance:r", "/grant:r", "*S-1-5-18:(OI)(CI)F", "*S-1-5-32-544:(OI)(CI)F"); err != nil {
		return err
	}
	target := filepath.Join(programDir(), ctlName)
	if gui := filepath.Join(filepath.Dir(exe), guiName); fileExists(gui) {
		if err := copyFile(gui, filepath.Join(programDir(), guiName)); err != nil {
			return err
		}
		// The release build of the window brings a few .NET libraries along.
		libs, _ := filepath.Glob(filepath.Join(filepath.Dir(exe), "*_cor3.dll"))
		for _, l := range libs {
			if err := copyFile(l, filepath.Join(programDir(), filepath.Base(l))); err != nil {
				return err
			}
		}
		if err := shortcut(filepath.Join(programDir(), guiName)); err != nil {
			return err
		}
	}
	if err := copyFile(exe, target); err != nil {
		return err
	}
	if err := copyFile(ffmpegPath(exe), filepath.Join(programDir(), "ffmpeg.exe")); err != nil {
		return err
	}
	cfg, err := loadConfig(dataDir())
	if err != nil {
		return err
	}
	if err := addHome(cfg); err != nil {
		return err
	}
	if cfg.Hash == "" {
		pw := randomPassword()
		if err := cfg.setPassword(pw); err != nil {
			return err
		}
		fmt.Println("Password:", pw) // the settings window reads this line
	}
	exec.Command("netsh", "advfirewall", "firewall", "delete", "rule", "name="+appName).Run()
	for _, p := range []string{"TCP", "UDP"} {
		if err := run("netsh", "advfirewall", "firewall", "add", "rule", "name="+appName, "dir=in", "action=allow",
			"program="+target, "protocol="+p, "localport="+itoa(cfg.Port), "remoteip=localsubnet", "profile=any"); err != nil {
			return err
		}
	}
	if s == nil {
		s, err = m.CreateService(appName, target, mgr.Config{DisplayName: appName, StartType: mgr.StartAutomatic,
			Description: "Streams this PC's screen to a web browser in your home network."})
		if err != nil {
			return err
		}
		s.SetRecoveryActions([]mgr.RecoveryAction{{Type: mgr.ServiceRestart, Delay: 5 * time.Second}}, 86400)
	}
	defer s.Close()
	if err := s.Start(); err != nil {
		return err
	}
	fmt.Println("Installed. On another device, open:")
	for _, ip := range localIPs() {
		fmt.Printf("  http://%s:%d\n", ip, cfg.Port)
	}
	return nil
}

func uninstall() error {
	m, err := mgr.Connect()
	if err != nil {
		return err
	}
	defer m.Disconnect()
	if s, err := m.OpenService(appName); err == nil {
		stopService(s)
		err = s.Delete()
		s.Close()
		if err != nil {
			return err
		}
	}
	exec.Command("netsh", "advfirewall", "firewall", "delete", "rule", "name="+appName).Run()
	os.Remove(shortcutPath())
	return errors.Join(os.RemoveAll(programDir()), os.RemoveAll(dataDir()))
}

func addHome(c *config) error {
	macs := gatewayMACs()
	if len(macs) == 0 {
		return &userError{"no_router", "no router found; connect to your home network first"}
	}
	for _, m := range macs {
		if !slices.Contains(c.Gateways, m) {
			c.Gateways = append(c.Gateways, m)
		}
	}
	return c.save()
}

// changeConfig edits the config while the service is stopped, then restarts it if it was running.
func changeConfig(f func(*config) error) error {
	m, err := mgr.Connect()
	if err != nil {
		return err
	}
	defer m.Disconnect()
	s, err := m.OpenService(appName)
	if err != nil {
		return err
	}
	defer s.Close()
	was := running(s)
	stopService(s) // first, so the agent cannot overwrite the change
	c, err := loadConfig(dataDir())
	if err == nil {
		err = f(c)
	}
	if was {
		err = errors.Join(err, s.Start())
	}
	return err
}
