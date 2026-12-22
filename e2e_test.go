//go:build e2e

package main

// End-to-end test against a running agent: real screen, sound and input over
// WebRTC. Needs WINBEAM_URL and WINBEAM_PASSWORD; writes video to WINBEAM_OUT.
// WINBEAM_CLIPBOARD=1 also tests the clipboard. WINBEAM_UAC names a script that
// opens a UAC prompt, which the test then dismisses with Esc.

import (
	"bytes"
	"crypto/tls"
	"encoding/json"
	"net"
	"net/http"
	"net/http/cookiejar"
	"os"
	"os/exec"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"

	"github.com/pion/ice/v4"
	"github.com/pion/rtp/codecs"
	"github.com/pion/webrtc/v4"
)

func TestE2E(t *testing.T) {
	setDPIAware()
	base := os.Getenv("WINBEAM_URL")
	jar, _ := cookiejar.New(nil)
	cl := &http.Client{Jar: jar, Timeout: 15 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}}
	post := func(p string, v any) *http.Response {
		b, _ := json.Marshal(v)
		r, _ := http.NewRequest("POST", base+p, bytes.NewReader(b))
		r.Header.Set("Origin", base)
		r.Header.Set("Content-Type", "application/json")
		res, err := cl.Do(r)
		if err != nil || res.StatusCode != 200 {
			t.Fatal(p, err, res)
		}
		return res
	}
	post("/api/login", map[string]string{"password": os.Getenv("WINBEAM_PASSWORD")})
	se := webrtc.SettingEngine{} // 127.0.0.1 only, so the firewall does not ask
	se.SetIncludeLoopbackCandidate(true)
	se.SetIPFilter(func(ip net.IP) bool { return ip.IsLoopback() })
	se.SetICEMulticastDNSMode(ice.MulticastDNSModeDisabled)
	pc, err := webrtc.NewAPI(webrtc.WithSettingEngine(se)).NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	defer pc.Close()
	ctl, _ := pc.CreateDataChannel("control", nil)
	no, zero := false, uint16(0)
	mv, _ := pc.CreateDataChannel("moves", &webrtc.DataChannelInit{Ordered: &no, MaxRetransmits: &zero})
	open := make(chan bool, 2)
	ctl.OnOpen(func() { open <- true })
	mv.OnOpen(func() { open <- true })
	var mu sync.Mutex
	msgs, clip := map[string]int{}, ""
	ctl.OnMessage(func(m webrtc.DataChannelMessage) {
		var e event
		json.Unmarshal(m.Data, &e)
		mu.Lock()
		msgs[e.T]++
		if e.T == "clip" {
			clip += e.Text
		}
		mu.Unlock()
	})
	pc.AddTransceiverFromKind(webrtc.RTPCodecTypeVideo, webrtc.RTPTransceiverInit{Direction: webrtc.RTPTransceiverDirectionRecvonly})
	pc.AddTransceiverFromKind(webrtc.RTPCodecTypeAudio, webrtc.RTPTransceiverInit{Direction: webrtc.RTPTransceiverDirectionRecvonly})
	out, _ := os.Create(os.Getenv("WINBEAM_OUT"))
	defer out.Close()
	var frames, audioPk atomic.Int64
	var maxGap atomic.Int64
	start := time.Now()
	var firstFrame atomic.Int64
	pc.OnTrack(func(tr *webrtc.TrackRemote, _ *webrtc.RTPReceiver) {
		d := &codecs.H264Packet{}
		last := time.Now()
		for {
			p, _, err := tr.ReadRTP()
			if err != nil {
				return
			}
			if tr.Kind() == webrtc.RTPCodecTypeAudio {
				audioPk.Add(1)
				continue
			}
			b, _ := d.Unmarshal(p.Payload)
			out.Write(b)
			if p.Marker {
				if frames.Add(1) == 1 {
					firstFrame.Store(time.Since(start).Milliseconds())
				} else if g := time.Since(last).Milliseconds(); g > maxGap.Load() {
					maxGap.Store(g)
				}
				last = time.Now()
			}
		}
	})
	of, _ := pc.CreateOffer(nil)
	g := webrtc.GatheringCompletePromise(pc)
	pc.SetLocalDescription(of)
	<-g
	var ans webrtc.SessionDescription
	json.NewDecoder(post("/api/connect", pc.LocalDescription()).Body).Decode(&ans)
	if err := pc.SetRemoteDescription(ans); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		select {
		case <-open:
		case <-time.After(10 * time.Second):
			t.Fatal("the channels did not open")
		}
	}
	send := func(d *webrtc.DataChannel, v any) { b, _ := json.Marshal(v); d.SendText(string(b)) }
	time.Sleep(1500 * time.Millisecond)

	// Mouse: move, check, move back.
	pos := user32.NewProc("GetCursorPos")
	var old, now struct{ X, Y int32 }
	pos.Call(uintptr(unsafe.Pointer(&old)))
	dsp, _ := primaryDisplay()
	send(mv, event{T: "m", X: 0.25, Y: 0.5, S: 1})
	time.Sleep(150 * time.Millisecond)
	pos.Call(uintptr(unsafe.Pointer(&now)))
	send(mv, event{T: "m", X: float64(old.X) / float64(dsp.W), Y: float64(old.Y) / float64(dsp.H), S: 2})
	if dx, dy := int(now.X)-dsp.W/4, int(now.Y)-dsp.H/2; dx*dx > 9 || dy*dy > 9 {
		t.Errorf("the mouse went to %v instead of %d,%d", now, dsp.W/4, dsp.H/2)
	}
	// Keyboard: Shift types nothing, but its state can be read.
	ks := user32.NewProc("GetAsyncKeyState")
	shift := func() bool { r, _, _ := ks.Call(0x10); return r&0x8000 != 0 }
	send(ctl, event{T: "k", C: "ShiftLeft", D: true})
	time.Sleep(150 * time.Millisecond)
	if !shift() {
		t.Error("Shift was not pressed")
	}
	send(ctl, event{T: "r"})
	time.Sleep(150 * time.Millisecond)
	if shift() {
		t.Error("Shift was not released")
	}
	// Changing quality must not interrupt the picture.
	maxGap.Store(0)
	send(ctl, event{T: "q", Q: "medium", FPS: 60})
	time.Sleep(2500 * time.Millisecond)
	gapQ := maxGap.Load()
	// Clipboard both ways. Only text survives this test.
	if os.Getenv("WINBEAM_CLIPBOARD") == "1" {
		prev := readClip()
		send(ctl, event{T: "clip", Text: "zażółć ", Last: false})
		send(ctl, event{T: "clip", Text: "gęślą jaźń", Last: true})
		time.Sleep(500 * time.Millisecond)
		if s := readClip(); s != "zażółć gęślą jaźń" {
			t.Errorf("clipboard to PC: %q", s)
		}
		writeClip("from the PC ąę")
		time.Sleep(600 * time.Millisecond)
		mu.Lock()
		if clip != "from the PC ąę" {
			t.Errorf("clipboard from PC: %q", clip)
		}
		mu.Unlock()
		writeClip(prev)
	}
	// The UAC prompt must be visible, and a remote Esc must refuse it.
	if f := os.Getenv("WINBEAM_UAC"); f != "" {
		secure := func() bool {
			h, n := openInputDesktop()
			if h != 0 {
				pCloseDesktop.Call(h)
			}
			return n != "Default"
		}
		wait := func(want bool) bool {
			for i := 0; i < 80; i++ {
				if secure() == want {
					return true
				}
				time.Sleep(100 * time.Millisecond)
			}
			return false
		}
		exec.Command("explorer.exe", f).Run()
		if !wait(true) {
			t.Error("no UAC prompt appeared")
		} else {
			time.Sleep(3 * time.Second)
			st, _ := out.Stat()
			n := frames.Load()
			time.Sleep(time.Second)
			t.Logf("UAC: %d frames in one second, file position %d", frames.Load()-n, st.Size())
			if frames.Load()-n < 50 {
				t.Error("no picture on the UAC desktop")
			}
			send(ctl, event{T: "k", C: "Escape", D: true})
			send(ctl, event{T: "k", C: "Escape", D: false})
			if !wait(false) {
				t.Error("Esc did not close the UAC prompt")
			}
			time.Sleep(2 * time.Second)
		}
	}
	n0, a0 := frames.Load(), audioPk.Load()
	time.Sleep(3 * time.Second)
	fps, aps := float64(frames.Load()-n0)/3, float64(audioPk.Load()-a0)/3
	mu.Lock()
	t.Logf("first frame after %d ms, %.0f fps, %.0f audio packets/s, %d ms gap when changing quality, messages %v", firstFrame.Load(), fps, aps, gapQ, msgs)
	if msgs["cur"] == 0 || msgs["size"] == 0 {
		t.Error("no cursor or size")
	}
	mu.Unlock()
	if fps < 50 {
		t.Error("too few frames")
	}
	if aps < 90 || aps > 110 {
		t.Error("uneven sound")
	}
	if gapQ > 120 {
		t.Error("gap in the picture when changing quality")
	}
}
