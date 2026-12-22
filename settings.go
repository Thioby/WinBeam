package main

// Settings chosen in the settings window. Only "winbeamctl set" writes them; a
// running agent picks up changes by itself, without a restart.

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"os"
	"path/filepath"
	"slices"
	"time"

	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/mgr"
)

const (
	loginBoth     = "both"
	loginWindows  = "windows"
	loginPassword = "password"
)

type settings struct {
	Login   string `json:"login"`   // both, windows, password
	FPS     int    `json:"fps"`     // highest frame rate
	Mbps    int    `json:"mbps"`    // highest bitrate
	Height  int    `json:"height"`  // highest picture height, 0 = native
	Encoder string `json:"encoder"` // auto, nvidia, intel, cpu
}

func defaultSettings() settings { return settings{loginBoth, 60, 40, 0, "auto"} }

func (s settings) check() error {
	if !slices.Contains([]string{loginBoth, loginWindows, loginPassword}, s.Login) {
		return errors.New("login must be both, windows or password")
	}
	if s.FPS != 30 && s.FPS != 60 {
		return errors.New("fps must be 30 or 60")
	}
	if s.Mbps < 2 || s.Mbps > 40 {
		return errors.New("mbps must be between 2 and 40")
	}
	if s.Height != 0 && (s.Height < 480 || s.Height > 2160 || s.Height%2 != 0) {
		return errors.New("height must be 0 or an even number between 480 and 2160")
	}
	if !slices.Contains([]string{"auto", "nvidia", "intel", "cpu"}, s.Encoder) {
		return errors.New("encoder must be auto, nvidia, intel or cpu")
	}
	return nil
}

func settingsPath(dir string) string { return filepath.Join(dir, "settings.json") }

func loadSettings(dir string) (settings, error) {
	s := defaultSettings()
	b, err := os.ReadFile(settingsPath(dir))
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err == nil {
		err = json.Unmarshal(b, &s)
	}
	if err == nil {
		err = s.check()
	}
	return s, err
}

func saveSettings(dir string, s settings) error {
	if err := s.check(); err != nil {
		return err
	}
	b, _ := json.MarshalIndent(s, "", "  ")
	return replaceFile(settingsPath(dir), b)
}

// replaceFile swaps the whole file at once, so nobody reads half of it.
func replaceFile(path string, b []byte) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// allows reports whether signing in with the given method is switched on.
func (s settings) allows(method string) bool { return s.Login == loginBoth || s.Login == method }

// watchSettings applies changed settings to the running agent.
func (s *server) watchSettings(dir string) {
	last := *s.set.Load()
	for ; ; time.Sleep(time.Second) {
		n, err := loadSettings(dir)
		if err != nil || n == last {
			continue
		}
		log.Printf("new settings: %+v", n)
		last = n
		s.set.Store(&n)
		s.video.setLimits(n)
		s.mu.Lock()
		var out []*viewer
		for v := range s.viewers {
			if !n.allows(v.method) {
				out = append(out, v)
			}
		}
		s.mu.Unlock()
		for _, v := range out { // signed in with a method that was just switched off
			go s.drop(v)
		}
	}
}

// ---- state for the settings window ----

type viewerInfo struct {
	Address string `json:"address"`
	Since   int64  `json:"since"`
}

type streamInfo struct {
	W       int    `json:"w"`
	H       int    `json:"h"`
	FPS     int    `json:"fps"`
	Mbps    int    `json:"mbps"`
	Encoder string `json:"encoder"` // nvidia, intel, cpu
}

type agentState struct {
	Home    bool         `json:"home"` // the PC is in a trusted network
	Stream  *streamInfo  `json:"stream"`
	Viewers []viewerInfo `json:"viewers"`
	Ping    float64      `json:"ping"`    // ms, the slowest viewer; -1 = unknown
	Loss    float64      `json:"loss"`    // percent
	Sending float64      `json:"sending"` // Mbit/s
}

func statePath(dir string) string { return filepath.Join(dir, "state.json") }

func (s *server) publishState(dir string) {
	last := ""
	bytes, at := int64(0), time.Now()
	for ; ; time.Sleep(time.Second) {
		st := agentState{Home: s.guard.home(), Viewers: []viewerInfo{}, Ping: -1}
		s.mu.Lock()
		for v := range s.viewers {
			if v.up {
				st.Viewers = append(st.Viewers, viewerInfo{v.addr, v.since.Unix()})
				if us := v.rtt.Load(); us > 0 {
					st.Ping = max(st.Ping, math.Round(float64(us)/100)/10)
				}
				st.Loss = max(st.Loss, math.Round(float64(v.loss.Load())*1000/256)/10)
			}
		}
		s.mu.Unlock()
		slices.SortFunc(st.Viewers, func(a, b viewerInfo) int { return int(a.Since - b.Since) })
		n, now := s.video.sent.Load()+s.audio.sent.Load(), time.Now()
		st.Sending = math.Round(float64(n-bytes)*8e-5/now.Sub(at).Seconds()) / 10 * float64(len(st.Viewers))
		bytes, at = n, now
		if len(st.Viewers) > 0 {
			st.Stream = s.video.current()
		}
		b, _ := json.Marshal(st)
		if string(b) != last && replaceFile(statePath(dir), b) == nil {
			last = string(b)
		}
	}
}

type fullStatus struct {
	settings
	agentState
	Installed bool     `json:"installed"`
	Running   bool     `json:"running"`
	Autostart bool     `json:"autostart"`
	URLs      []string `json:"urls"`
	User      string   `json:"user"`
	GPUs      []gpu    `json:"gpus"`
}

var errNotInstalled = &userError{"not_installed", "the service is not installed"}

func withService(f func(*mgr.Service) error) error {
	m, err := mgr.Connect()
	if err != nil {
		return errNotAdmin
	}
	defer m.Disconnect()
	s, err := m.OpenService(appName)
	if err != nil {
		return errNotInstalled
	}
	defer s.Close()
	return f(s)
}

func running(s *mgr.Service) bool {
	q, err := s.Query()
	return err == nil && q.State != svc.Stopped && q.State != svc.StopPending
}

func printStatus() error {
	dir := dataDir()
	st := fullStatus{agentState: agentState{Viewers: []viewerInfo{}, Ping: -1}, GPUs: gpus(), URLs: []string{}, User: os.Getenv("USERNAME")}
	st.Installed = withService(func(s *mgr.Service) error {
		st.Running = running(s)
		c, err := s.Config()
		st.Autostart = err == nil && c.StartType == mgr.StartAutomatic
		return nil
	}) == nil
	var err error
	if st.settings, err = loadSettings(dir); err != nil {
		st.settings = defaultSettings()
	}
	if st.Running {
		if b, err := os.ReadFile(statePath(dir)); err == nil {
			json.Unmarshal(b, &st.agentState)
		}
	}
	c, err := loadConfig(dir)
	if err != nil {
		return err
	}
	for _, ip := range localIPs() {
		st.URLs = append(st.URLs, fmt.Sprintf("http://%s:%d", ip, c.Port))
	}
	return json.NewEncoder(os.Stdout).Encode(st)
}

func startService() error {
	return withService(func(s *mgr.Service) error {
		if running(s) {
			return nil
		}
		os.Remove(statePath(dataDir()))
		if err := s.Start(); err != nil {
			return err
		}
		for i := 0; i < 50; i++ {
			if q, err := s.Query(); err == nil && q.State == svc.Running {
				return nil
			}
			time.Sleep(200 * time.Millisecond)
		}
		return &userError{"start_timeout", "the service did not start in time"}
	})
}

func stopServiceCmd() error {
	return withService(func(s *mgr.Service) error {
		if stopService(s); running(s) {
			return &userError{"stop_timeout", "the service did not stop in time"}
		}
		return nil
	})
}

// applyChange reads JSON from standard input, so a new password never shows up
// on a command line, where other programs could see it.
func applyChange() error {
	st, err := loadSettings(dataDir())
	if err != nil {
		st = defaultSettings()
	}
	in := struct {
		*settings
		Password  string `json:"password"`
		Autostart *bool  `json:"autostart"`
	}{settings: &st}
	if err := json.NewDecoder(os.Stdin).Decode(&in); err != nil {
		return err
	}
	if err := saveSettings(dataDir(), st); err != nil {
		return err
	}
	if in.Autostart != nil {
		err := withService(func(s *mgr.Service) error {
			c, err := s.Config()
			if err != nil {
				return err
			}
			c.StartType = mgr.StartManual
			if *in.Autostart {
				c.StartType = mgr.StartAutomatic
			}
			return s.UpdateConfig(c)
		})
		if err != nil {
			return err
		}
	}
	if in.Password != "" {
		return changeConfig(func(c *config) error { return c.setPassword(in.Password) })
	}
	return nil
}

func checkLogin() error {
	var in struct{ User, Password string }
	if err := json.NewDecoder(os.Stdin).Decode(&in); err != nil {
		return err
	}
	return windowsLogin(in.User, in.Password)
}
