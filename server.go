package main

import (
	"bufio"
	"context"
	"crypto/tls"
	"embed"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pion/ice/v4"
	"github.com/pion/interceptor"
	"github.com/pion/interceptor/pkg/nack"
	"github.com/pion/rtcp"
	"github.com/pion/webrtc/v4"
)

//go:embed web locales
var webFS embed.FS

const (
	h264High = "level-asymmetry-allowed=1;packetization-mode=1;profile-level-id=640c1f"
	h264Base = "level-asymmetry-allowed=1;packetization-mode=1;profile-level-id=42e01f"
	cookie   = "winbeam"
)

type viewer struct {
	pc   *webrtc.PeerConnection
	ctl  *webrtc.DataChannel
	mu   sync.Mutex
	clip strings.Builder
	seq  uint32
	once sync.Once
	up   bool

	addr   string
	method string
	since  time.Time
	rtt    atomic.Int64 // microseconds, 0 = not known yet
	loss   atomic.Int64 // lost packets, in 1/256
}

type server struct {
	set   atomic.Pointer[settings]
	cfg   *config
	guard *netGuard
	api   *webrtc.API
	inj   *injector
	video *video
	audio *audio
	clip  *clipboard

	mu      sync.Mutex
	viewers map[*viewer]bool
	cursor  *cursorMsg
	size    [2]int

	winLogin func(login, pass string) error
	loginMu  sync.Mutex
	fails    int
	blocked  time.Time
}

func runAgent(dir, ffmpeg string) error {
	setDPIAware()
	cfg, err := loadConfig(dir)
	if err != nil {
		return err
	}
	if cfg.Hash == "" {
		return errors.New("no password set")
	}
	s := &server{cfg: cfg, guard: &netGuard{cfg: cfg}, viewers: map[*viewer]bool{}, winLogin: windowsLogin}
	set, err := loadSettings(dir)
	if err != nil {
		log.Printf("settings: %v, using defaults", err)
		set = defaultSettings()
	}
	s.set.Store(&set)
	ips, key := localIPs(), ipKey()
	cert, err := loadCert(dir, ips)
	if err != nil {
		return err
	}
	if err := s.setupRTC(cfg.Port); err != nil {
		return err
	}
	if s.video, err = newVideo(ffmpeg, s.setSize); err != nil {
		return err
	}
	if s.audio, err = newAudio(ffmpeg, s.active); err != nil {
		return err
	}
	s.video.setLimits(set)
	s.inj = newInjector()
	s.clip = newClipboard(s.active, s.sendClip)
	if h, name := openInputDesktop(); h != 0 {
		pCloseDesktop.Call(h)
		inputDesktop.Store(name)
	}
	go watchDesktop(func(n string) { s.video.restart("desktop " + n) })
	go watchCursor(s.active, s.setCursor)
	go keepAwake(s.active)
	go s.audio.run()
	go s.watchSettings(dir)
	go s.publishState(dir)

	ln, err := net.Listen("tcp4", net.JoinHostPort("", itoa(cfg.Port)))
	if err != nil {
		return err
	}
	srv := &http.Server{Handler: s.routes(), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second,
		WriteTimeout: 20 * time.Second, IdleTimeout: time.Minute, MaxHeaderBytes: 16 << 10, ErrorLog: log.New(io.Discard, "", 0)}
	fin := make(chan error, 2)
	go func() {
		fin <- srv.Serve(tls.NewListener(&splitListener{ln, s.guard}, &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12, NextProtos: []string{"http/1.1"}}))
	}()
	go func() { // start over when the address changes; the service restarts the agent
		for {
			time.Sleep(5 * time.Second)
			if ipKey() != key {
				fin <- errors.New("the network address changed")
				return
			}
		}
	}()
	log.Printf("agent ready: port %d, addresses %v, trusted network: %v", cfg.Port, ips, s.guard.home())
	return <-fin
}

// splitListener only lets allowed addresses in, and redirects plain http:// on
// the same port to https://.
type splitListener struct {
	net.Listener
	guard *netGuard
}

type peeked struct {
	net.Conn
	r *bufio.Reader
	l *splitListener
	o sync.Once
	e error
}

func (l *splitListener) Accept() (net.Conn, error) {
	for {
		c, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		if !l.guard.allowed(c.RemoteAddr()) {
			c.Close()
			continue
		}
		return &peeked{Conn: c, r: bufio.NewReader(c), l: l}, nil
	}
}

func (p *peeked) Read(b []byte) (int, error) {
	p.o.Do(func() {
		h, err := p.r.Peek(1)
		if err != nil {
			p.e = err
			return
		}
		if h[0] != 0x16 { // not TLS
			p.redirect()
			p.e = io.EOF
		}
	})
	if p.e != nil {
		return 0, p.e
	}
	return p.r.Read(b)
}

func (p *peeked) redirect() {
	p.Conn.SetDeadline(time.Now().Add(3 * time.Second))
	req, err := http.ReadRequest(bufio.NewReader(io.LimitReader(p.r, 16<<10)))
	if err != nil || strings.ContainsAny(req.Host, "/\\@ \r\n\"<>") || req.Host == "" {
		return
	}
	io.WriteString(p.Conn, "HTTP/1.1 302 Found\r\nLocation: https://"+req.Host+"/\r\nContent-Length: 0\r\nConnection: close\r\n\r\n")
}

func (s *server) routes() http.Handler {
	sub, _ := fs.Sub(webFS, "web")
	mux := http.NewServeMux()
	mux.Handle("GET /", http.FileServerFS(sub))
	mux.Handle("GET /locales/", http.FileServerFS(webFS))
	mux.HandleFunc("GET /api/status", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]any{"signedIn": s.authed(r) != "", "login": s.set.Load().Login, "languages": languages(), "samePC": samePC(r.RemoteAddr)})
	})
	mux.HandleFunc("GET /api/lockscreen", serveLockScreen)
	mux.HandleFunc("GET /api/me", s.whoami)
	mux.HandleFunc("POST /api/login", s.login)
	mux.HandleFunc("POST /api/logout", func(w http.ResponseWriter, r *http.Request) {
		if c, err := r.Cookie(cookie); err == nil {
			s.cfg.endSession(c.Value)
		}
		setCookie(w, "", -1)
	})
	mux.HandleFunc("POST /api/connect", s.connect)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self' data:; connect-src 'self'; media-src 'self' blob:; form-action 'none'; base-uri 'none'; frame-ancestors 'none'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Cache-Control", "no-store")
		if r.Method == "POST" { // only our own page may send requests
			if r.Header.Get("Origin") != "https://"+r.Host || r.Header.Get("Content-Type") != "application/json" {
				http.Error(w, "forbidden origin", http.StatusForbidden)
				return
			}
			r.Body = http.MaxBytesReader(w, r.Body, 256<<10)
		}
		mux.ServeHTTP(w, r)
	})
}

// authed returns how the visitor signed in, or "" if they have not.
func (s *server) authed(r *http.Request) string {
	if c, err := r.Cookie(cookie); err == nil {
		if m := s.cfg.sessionMethod(c.Value); m != "" && s.set.Load().allows(m) {
			return m
		}
	}
	return ""
}

func setCookie(w http.ResponseWriter, v string, age int) {
	http.SetCookie(w, &http.Cookie{Name: cookie, Value: v, Path: "/", MaxAge: age, Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode})
}

func (s *server) login(w http.ResponseWriter, r *http.Request) {
	var in struct {
		User     string `json:"user"` // empty = WinBeam password
		Password string `json:"password"`
	}
	if json.NewDecoder(r.Body).Decode(&in) != nil || len(in.Password) > 256 || len(in.User) > 256 {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	s.loginMu.Lock() // one attempt at a time; a growing block after 5 failures
	defer s.loginMu.Unlock()
	if d := time.Until(s.blocked); d > 0 {
		w.Header().Set("Retry-After", itoa(int(d.Seconds())+1))
		http.Error(w, "too_many_attempts", http.StatusTooManyRequests)
		return
	}
	var err error
	method := loginPassword
	if in.User != "" {
		method = loginWindows
	}
	if !s.set.Load().allows(method) {
		err = errMethodOff
	} else if method == loginWindows {
		err = s.winLogin(in.User, in.Password)
	} else if !s.cfg.checkPassword(in.Password) {
		err = errBadLogin
	}
	if err != nil {
		s.fails++
		if s.fails >= 5 {
			s.blocked = time.Now().Add(min(time.Duration(1<<min(s.fails-5, 10))*15*time.Second, 15*time.Minute))
		}
		log.Printf("failed sign-in from %s (attempt %d): %v", r.RemoteAddr, s.fails, err)
		var ue *userError
		if !errors.As(err, &ue) {
			ue = errBadLogin
		}
		http.Error(w, ue.code, http.StatusUnauthorized)
		return
	}
	s.fails = 0
	t, err := s.cfg.newSession(method)
	if err != nil {
		log.Printf("saving the session: %v", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	log.Printf("signed in from %s", r.RemoteAddr)
	setCookie(w, t, int(sessionTTL.Seconds()))
	writeJSON(w, map[string]bool{"signedIn": true})
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(v)
}

func (s *server) setupRTC(port int) error {
	me := &webrtc.MediaEngine{}
	fb := []webrtc.RTCPFeedback{{Type: "nack"}, {Type: "nack", Parameter: "pli"}, {Type: "ccm", Parameter: "fir"}}
	for i, f := range []string{h264High, h264Base} {
		if err := me.RegisterCodec(webrtc.RTPCodecParameters{PayloadType: webrtc.PayloadType(102 + i),
			RTPCodecCapability: webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeH264, ClockRate: 90000, SDPFmtpLine: f, RTCPFeedback: fb}}, webrtc.RTPCodecTypeVideo); err != nil {
			return err
		}
	}
	if err := me.RegisterCodec(webrtc.RTPCodecParameters{PayloadType: 111,
		RTPCodecCapability: webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeOpus, ClockRate: 48000, Channels: 2, SDPFmtpLine: "minptime=10;useinbandfec=1;stereo=1;sprop-stereo=1"}}, webrtc.RTPCodecTypeAudio); err != nil {
		return err
	}
	ir := &interceptor.Registry{}
	nr, err := nack.NewResponderInterceptor(nack.ResponderSize(8192)) // about 2 s of history to resend
	if err != nil {
		return err
	}
	ir.Add(nr)
	if err := webrtc.ConfigureRTCPReports(ir); err != nil {
		return err
	}
	mux, err := ice.NewMultiUDPMuxFromPort(port, ice.UDPMuxFromPortWithNetworks(ice.NetworkTypeUDP4), ice.UDPMuxFromPortWithLoopback(),
		ice.UDPMuxFromPortWithWriteBufferSize(4<<20), ice.UDPMuxFromPortWithReadBufferSize(1<<20),
		ice.UDPMuxFromPortWithIPFilter(func(ip net.IP) bool { return ip.IsPrivate() || ip.IsLoopback() }))
	if err != nil {
		return err
	}
	se := webrtc.SettingEngine{}
	se.SetICEUDPMux(mux)
	se.SetLite(true)
	se.SetIncludeLoopbackCandidate(true)
	se.SetNetworkTypes([]webrtc.NetworkType{webrtc.NetworkTypeUDP4})
	se.SetICETimeouts(4*time.Second, 10*time.Second, time.Second)
	s.api = webrtc.NewAPI(webrtc.WithMediaEngine(me), webrtc.WithInterceptorRegistry(ir), webrtc.WithSettingEngine(se))
	return nil
}

func (s *server) connect(w http.ResponseWriter, r *http.Request) {
	method := s.authed(r)
	if method == "" {
		http.Error(w, "sign in first", http.StatusUnauthorized)
		return
	}
	s.mu.Lock()
	full := len(s.viewers) >= 4
	s.mu.Unlock()
	if full {
		http.Error(w, "too_many_viewers", http.StatusServiceUnavailable)
		return
	}
	var offer webrtc.SessionDescription
	if json.NewDecoder(r.Body).Decode(&offer) != nil || offer.Type != webrtc.SDPTypeOffer {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	ans, err := s.accept(r.Context(), offer, r.RemoteAddr, method)
	if err != nil {
		log.Printf("connection from %s: %v", r.RemoteAddr, err)
		http.Error(w, "could not connect", http.StatusInternalServerError)
		return
	}
	writeJSON(w, ans)
}

func (s *server) accept(ctx context.Context, offer webrtc.SessionDescription, addr, method string) (*webrtc.SessionDescription, error) {
	pc, err := s.api.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		return nil, err
	}
	v := &viewer{pc: pc, addr: addr, method: method}
	if h, _, err := net.SplitHostPort(addr); err == nil {
		v.addr = h
	}
	ok := false
	defer func() {
		if !ok {
			s.drop(v)
		}
	}()
	vs, err := pc.AddTrack(s.video.track)
	if err != nil {
		return nil, err
	}
	as, err := pc.AddTrack(s.audio.track)
	if err != nil {
		return nil, err
	}
	go s.readRTCP(v, vs, true)
	go s.readRTCP(v, as, false)
	pc.OnDataChannel(func(d *webrtc.DataChannel) {
		switch d.Label() {
		case "moves":
			d.OnMessage(func(m webrtc.DataChannelMessage) { s.onMove(v, m.Data) })
		case "control":
			d.OnMessage(func(m webrtc.DataChannelMessage) { s.onControl(v, m.Data) })
			d.OnOpen(func() {
				s.mu.Lock()
				v.ctl = d
				cur, size := s.cursor, s.size
				s.mu.Unlock()
				if cur != nil {
					sendJSON(d, cur)
				}
				if size[0] > 0 {
					sendJSON(d, map[string]any{"t": "size", "w": size[0], "h": size[1]})
				}
			})
		}
	})
	pc.OnConnectionStateChange(func(st webrtc.PeerConnectionState) {
		switch st {
		case webrtc.PeerConnectionStateConnected:
			s.mu.Lock()
			first := !v.up && s.viewers[v]
			if first {
				v.up, v.since = true, time.Now()
			}
			s.mu.Unlock()
			if first {
				log.Printf("viewer connected: %s", addr)
				s.video.addViewer(1)
			}
		case webrtc.PeerConnectionStateFailed, webrtc.PeerConnectionStateClosed:
			go s.drop(v)
		}
	})
	s.mu.Lock()
	s.viewers[v] = true
	s.mu.Unlock()
	if err := pc.SetRemoteDescription(offer); err != nil {
		return nil, err
	}
	ans, err := pc.CreateAnswer(nil)
	if err != nil {
		return nil, err
	}
	done := webrtc.GatheringCompletePromise(pc)
	if err := pc.SetLocalDescription(ans); err != nil {
		return nil, err
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		return nil, errors.New("timed out setting up the connection")
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	time.AfterFunc(20*time.Second, func() { // the browser left before connecting
		s.mu.Lock()
		up := v.up
		s.mu.Unlock()
		if !up {
			s.drop(v)
		}
	})
	ok = true
	return pc.LocalDescription(), nil
}

func (s *server) drop(v *viewer) {
	v.once.Do(func() {
		s.mu.Lock()
		delete(s.viewers, v)
		up := v.up
		s.mu.Unlock()
		s.inj.push(v, event{T: "r"})
		if up {
			s.video.addViewer(-1)
			log.Printf("viewer disconnected")
		}
		v.pc.Close()
	})
}

func (s *server) readRTCP(v *viewer, snd *webrtc.RTPSender, isVideo bool) {
	for {
		ps, _, err := snd.ReadRTCP()
		if err != nil {
			return
		}
		if !isVideo {
			continue
		}
		for _, p := range ps {
			switch p := p.(type) {
			case *rtcp.PictureLossIndication, *rtcp.FullIntraRequest:
				s.video.keyframe()
			case *rtcp.ReceiverReport:
				for _, r := range p.Reports {
					if us := roundTrip(time.Now(), r.LastSenderReport, r.Delay); us > 0 {
						v.rtt.Store(us)
					}
					v.loss.Store(int64(r.FractionLost))
					s.video.reportLoss(float64(r.FractionLost) / 256)
				}
			}
		}
	}
}

// roundTrip returns the time to the browser and back in microseconds (RFC 3550,
// 6.4.1): now, minus when our report was sent, minus how long the receiver held it.
func roundTrip(now time.Time, lsr, dlsr uint32) int64 {
	if lsr == 0 {
		return 0
	}
	sec := uint64(now.Unix() + 2208988800)
	mid := uint32(sec<<16) | uint32(uint64(now.Nanosecond())<<16/1e9)
	d := int32(mid - lsr - dlsr)
	if d < 0 || d > 10<<16 { // the clock was changed, or rounding went below zero
		return 0
	}
	return max(int64(d)*1e6>>16, 1)
}

func (s *server) onMove(v *viewer, raw []byte) {
	var ev event
	if json.Unmarshal(raw, &ev) != nil || ev.T != "m" {
		return
	}
	v.mu.Lock()
	old := ev.S <= v.seq // this channel does not keep messages in order
	if !old {
		v.seq = ev.S
	}
	v.mu.Unlock()
	if !old {
		s.inj.push(v, ev)
	}
}

func (s *server) onControl(v *viewer, raw []byte) {
	var ev event
	if json.Unmarshal(raw, &ev) != nil {
		return
	}
	switch ev.T {
	case "clip":
		v.mu.Lock()
		if v.clip.Len()+len(ev.Text) <= maxClip {
			v.clip.WriteString(ev.Text)
		}
		text := ""
		if ev.Last {
			text = v.clip.String()
			v.clip.Reset()
		}
		v.mu.Unlock()
		if text != "" {
			s.clip.write(text) // wait, so that Ctrl+V pastes the new text
		}
	case "q":
		m := map[string]int{"auto": 0, "high": 40, "medium": 12, "low": 4}
		s.video.setQuality(m[ev.Q], ev.FPS)
	default:
		if ev.S > 0 {
			v.mu.Lock()
			v.seq = max(v.seq, ev.S)
			v.mu.Unlock()
		}
		s.inj.push(v, ev)
	}
}

func sendJSON(d *webrtc.DataChannel, v any) {
	if b, err := json.Marshal(v); err == nil {
		d.SendText(string(b))
	}
}

func (s *server) broadcast(v any) {
	s.mu.Lock()
	var ds []*webrtc.DataChannel
	for w := range s.viewers {
		if w.ctl != nil {
			ds = append(ds, w.ctl)
		}
	}
	s.mu.Unlock()
	for _, d := range ds {
		sendJSON(d, v)
	}
}

func (s *server) active() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for v := range s.viewers {
		if v.up {
			return true
		}
	}
	return false
}

func (s *server) setCursor(m cursorMsg) {
	s.mu.Lock()
	s.cursor = &m
	s.mu.Unlock()
	s.broadcast(m)
}

func (s *server) setSize(w, h int) {
	s.mu.Lock()
	same := s.size == [2]int{w, h}
	s.size = [2]int{w, h}
	s.mu.Unlock()
	if !same {
		s.broadcast(map[string]any{"t": "size", "w": w, "h": h})
	}
}

func (s *server) sendClip(text string) {
	r := []rune(text)
	for len(r) > 0 {
		n := min(len(r), 8000)
		s.broadcast(map[string]any{"t": "clip", "u": string(r[:n]), "last": n == len(r)})
		r = r[n:]
	}
}

// samePC reports whether the visitor is a browser on this very PC. Playing the
// sound there would be captured and sent again, over and over.
func samePC(addr string) bool {
	h, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	ip := net.ParseIP(h)
	return ip != nil && (ip.IsLoopback() || slices.ContainsFunc(localIPs(), ip.Equal))
}

// languages lists the translations in locales/, by file name.
func languages() []string {
	files, _ := fs.Glob(webFS, "locales/*.json")
	for i, f := range files {
		files[i] = strings.TrimSuffix(strings.TrimPrefix(f, "locales/"), ".json")
	}
	return files
}

func ffmpegPath(exe string) string { return filepath.Join(filepath.Dir(exe), "ffmpeg.exe") }
