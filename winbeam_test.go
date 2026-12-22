package main

import (
	"bytes"
	"crypto/tls"
	"encoding/binary"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

func TestInputStructSize(t *testing.T) {
	if unsafe.Sizeof(mouseInput{}) != 40 || unsafe.Sizeof(keyInput{}) != 40 {
		t.Fatal("INPUT must be 40 bytes on x64")
	}
}

func TestPasswordAndSessions(t *testing.T) {
	dir := t.TempDir()
	c, _ := loadConfig(dir)
	if c.checkPassword("") {
		t.Fatal("an empty password worked with nothing configured")
	}
	if c.setPassword("short") == nil {
		t.Fatal("accepted a short password")
	}
	if err := c.setPassword("good-password-1"); err != nil {
		t.Fatal(err)
	}
	c, err := loadConfig(dir)
	if err != nil || !c.checkPassword("good-password-1") || c.checkPassword("good-password-2") {
		t.Fatal("password check")
	}
	tok, _ := c.newSession(loginPassword)
	if c.sessionMethod(tok) == "" || c.sessionMethod("x") != "" || c.sessionMethod("") != "" {
		t.Fatal("sessions")
	}
	if b, _ := os.ReadFile(c.path); bytes.Contains(b, []byte(tok)) {
		t.Fatal("token stored in plain text")
	}
	c.Sessions[tokenHash(tok)] = time.Now().Unix() - 1
	if c.sessionMethod(tok) != "" {
		t.Fatal("an expired session works")
	}
	tok, _ = c.newSession(loginPassword)
	c.setPassword("other-password-22")
	if c.sessionMethod(tok) != "" {
		t.Fatal("changing the password must sign everyone out")
	}
	if !regexp.MustCompile(`^([a-z2-9]{4}-){3}[a-z2-9]{4}$`).MatchString(randomPassword()) {
		t.Fatal("password format")
	}
}

func testServer(t *testing.T) *server {
	c, _ := loadConfig(t.TempDir())
	c.setPassword("good-password-1")
	s := &server{cfg: c, guard: &netGuard{cfg: c}, viewers: map[*viewer]bool{}}
	d := defaultSettings()
	s.set.Store(&d)
	return s
}

func req(h http.Handler, method, path, body, origin, ck string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, "https://pc:8080"+path, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	if origin != "" {
		r.Header.Set("Origin", origin)
	}
	if ck != "" {
		r.AddCookie(&http.Cookie{Name: cookie, Value: ck})
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestAccessControl(t *testing.T) {
	s := testServer(t)
	h := s.routes()
	const ok = "https://pc:8080"
	if w := req(h, "POST", "/api/connect", "{}", ok, ""); w.Code != 401 {
		t.Fatal("connected without signing in:", w.Code)
	}
	if w := req(h, "POST", "/api/connect", "{}", ok, "made-up"); w.Code != 401 {
		t.Fatal("connected with a bad token:", w.Code)
	}
	for _, o := range []string{"", "https://evil.example", "http://pc:8080"} {
		if w := req(h, "POST", "/api/login", `{"password":"good-password-1"}`, o, ""); w.Code != 403 {
			t.Fatal("foreign origin:", o, w.Code)
		}
	}
	w := req(h, "POST", "/api/login", `{"password":"good-password-1"}`, ok, "")
	ck := w.Result().Cookies()
	if w.Code != 200 || len(ck) != 1 || !ck[0].Secure || !ck[0].HttpOnly || ck[0].SameSite != http.SameSiteStrictMode {
		t.Fatal("sign-in", w.Code, ck)
	}
	if w := req(h, "GET", "/api/status", "", "", ck[0].Value); !strings.Contains(w.Body.String(), "true") {
		t.Fatal("status")
	}
	req(h, "POST", "/api/logout", "{}", ok, ck[0].Value)
	if s.cfg.sessionMethod(ck[0].Value) != "" {
		t.Fatal("sign-out")
	}
	for i := 0; i < 5; i++ {
		if w := req(h, "POST", "/api/login", `{"password":"wrong"}`, ok, ""); w.Code != 401 {
			t.Fatal("wrong password", w.Code)
		}
	}
	if w := req(h, "POST", "/api/login", `{"password":"good-password-1"}`, ok, ""); w.Code != 429 {
		t.Fatal("no block after 5 failures:", w.Code)
	}
}

func TestNetGuard(t *testing.T) {
	ips := localIPs()
	if len(ips) == 0 {
		t.Skip("no network")
	}
	peer := append(net.IP(nil), ips[0]...)
	addr := &net.TCPAddr{IP: peer, Port: 1}
	if (&netGuard{cfg: &config{Gateways: gatewayMACs()}}).allowed(addr) != true {
		t.Fatal("trusted network refused")
	}
	g := &netGuard{cfg: &config{Gateways: []string{"00:11:22:33:44:55"}}}
	if g.allowed(addr) {
		t.Fatal("unknown network accepted")
	}
	home := &netGuard{cfg: &config{Gateways: gatewayMACs()}}
	for _, ip := range []string{"8.8.8.8", "10.99.88.77"} {
		if home.allowed(&net.TCPAddr{IP: net.ParseIP(ip), Port: 1}) {
			t.Fatal("accepted from outside the subnet:", ip)
		}
	}
}

func TestRedirectAndTLSOnOnePort(t *testing.T) {
	c, _ := loadConfig(t.TempDir())
	cert, err := loadCert(t.TempDir(), localIPs())
	if err != nil {
		t.Fatal(err)
	}
	ln, _ := net.Listen("tcp4", "127.0.0.1:0")
	defer ln.Close()
	go http.Serve(tls.NewListener(&splitListener{ln, &netGuard{cfg: c}}, &tls.Config{Certificates: []tls.Certificate{cert}}),
		http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, "ok") }))
	cl := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}}
	r, err := cl.Get("http://" + ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(r.Body)
	if string(b) != "ok" || r.Request.URL.Scheme != "https" {
		t.Fatal("redirect", string(b), r.Request.URL)
	}
}

func TestCertReuseAndRenewal(t *testing.T) {
	d := t.TempDir()
	a, _ := loadCert(d, []net.IP{net.IPv4(192, 168, 1, 5)})
	b, _ := loadCert(d, []net.IP{net.IPv4(192, 168, 1, 5)})
	c, _ := loadCert(d, []net.IP{net.IPv4(192, 168, 1, 6)})
	if !bytes.Equal(a.Certificate[0], b.Certificate[0]) || bytes.Equal(b.Certificate[0], c.Certificate[0]) {
		t.Fatal("the certificate must change with the address, and only then")
	}
}

func TestReadFLV(t *testing.T) {
	tag := func(body []byte) []byte {
		n := len(body)
		out := append([]byte{9, byte(n >> 16), byte(n >> 8), byte(n), 0, 0, 0, 0, 0, 0, 0}, body...)
		return binary.BigEndian.AppendUint32(out, uint32(n+11))
	}
	s := append([]byte("FLV\x01\x01\x00\x00\x00\x09"), 0, 0, 0, 0)
	s = append(s, tag([]byte{0x17, 0, 0, 0, 0, 1, 100, 0, 31, 0xFF, 0xE1, 0, 2, 0x67, 1, 1, 0, 2, 0x68, 2})...)
	s = append(s, tag([]byte{0x17, 1, 0, 0, 0, 0, 0, 0, 2, 0x65, 9})...)
	s = append(s, tag([]byte{0x27, 1, 0, 0, 0, 0, 0, 0, 2, 0x41, 8})...)
	var got [][]byte
	var keys []bool
	if err := readFLV(bytes.NewReader(s), func(k bool, b []byte) { got = append(got, b); keys = append(keys, k) }); err != io.EOF {
		t.Fatal(err)
	}
	if len(got) != 2 || !keys[0] || keys[1] ||
		!bytes.Equal(got[0], []byte{0, 0, 0, 1, 0x67, 1, 0, 0, 0, 1, 0x68, 2, 0, 0, 0, 1, 0x65, 9}) || !bytes.Equal(got[1], []byte{0, 0, 0, 1, 0x41, 8}) {
		t.Fatalf("%v %x", keys, got)
	}
	bad := append([]byte("FLV\x01\x01\x00\x00\x00\x09"), 0, 0, 0, 0)
	bad = append(bad, tag([]byte{0x27, 1, 0, 0, 0, 0xFF, 0xFF, 0xFF, 0xFF, 0x41})...)
	if err := readFLV(bytes.NewReader(bad), func(bool, []byte) {}); err == nil || err == io.EOF {
		t.Fatal("a damaged frame got through")
	}
}

func TestOggPage(t *testing.T) {
	p := make([]byte, 27)
	copy(p, "OggS")
	p[26] = 3
	p = append(p, 255, 1, 2)
	p = append(p, bytes.Repeat([]byte{7}, 258)...)
	out, err := oggPage(bytes.NewReader(p))
	if err != nil || len(out) != 2 || len(out[0]) != 256 || len(out[1]) != 2 {
		t.Fatal(err, len(out))
	}
}

func TestLocalName(t *testing.T) {
	for in, want := range map[string]string{"anna": "anna", `.\anna`: "anna", `pc\anna`: "anna", `OTHER\anna`: "", "": "", `.\`: "", `.\a\b`: ""} {
		got, ok := localName(in, "PC")
		if ok != (want != "") || ok && got != want {
			t.Errorf("%q -> %q %v", in, got, ok)
		}
	}
}

func TestMayControl(t *testing.T) {
	sid := func(s string) *windows.SID { x, _ := windows.StringToSid(s); return x }
	me, other := sid("S-1-5-21-1-2-3-1001"), sid("S-1-5-21-1-2-3-1002")
	users := []windows.SIDAndAttributes{{Sid: sid("S-1-5-32-545")}}
	admins := append(users, windows.SIDAndAttributes{Sid: sid("S-1-5-32-544")})
	if !mayControl(me, users, me) || !mayControl(other, admins, me) || !mayControl(me, admins, nil) {
		t.Error("refused someone with access")
	}
	if mayControl(other, users, me) || mayControl(me, users, nil) {
		t.Error("accepted a foreign account")
	}
}

func TestWindowsLoginRejects(t *testing.T) {
	if err := windowsLogin("no-such-account", "wrong"); err != errBadLogin {
		t.Error(err)
	}
	if err := windowsLogin("no-such-account", ""); err != errNoPass {
		t.Error(err)
	}
}

func TestLoginWithWindowsAccount(t *testing.T) {
	s := testServer(t)
	s.winLogin = func(l, p string) error {
		if l == "anna" && p == " with spaces " {
			return nil
		}
		return errBadLogin
	}
	h := s.routes()
	const ok = "https://pc:8080"
	if w := req(h, "POST", "/api/login", `{"user":"anna","password":" with spaces "}`, ok, ""); w.Code != 200 {
		t.Error("good account refused", w.Code)
	}
	// The WinBeam password must not work together with a user name.
	if w := req(h, "POST", "/api/login", `{"user":"anna","password":"good-password-1"}`, ok, ""); w.Code != 401 {
		t.Error("wrong password accepted", w.Code)
	}
	if w := req(h, "POST", "/api/login", `{"password":"good-password-1"}`, ok, ""); w.Code != 200 {
		t.Error("WinBeam password refused", w.Code)
	}
}

func TestLoginModes(t *testing.T) {
	s := testServer(t)
	s.winLogin = func(l, p string) error { return nil }
	h := s.routes()
	const ok, win, own = "https://pc:8080", `{"user":"anna","password":"x"}`, `{"password":"good-password-1"}`
	mode := func(m string) { d := defaultSettings(); d.Login = m; s.set.Store(&d) }
	cw := req(h, "POST", "/api/login", win, ok, "").Result().Cookies()[0].Value
	co := req(h, "POST", "/api/login", own, ok, "").Result().Cookies()[0].Value
	for _, c := range []struct {
		mode     string
		win, own bool
	}{{"both", true, true}, {"windows", true, false}, {"password", false, true}} {
		mode(c.mode)
		s.fails = 0
		for _, x := range []struct {
			body, ck string
			want     bool
		}{{win, cw, c.win}, {own, co, c.own}} {
			if got := req(h, "POST", "/api/login", x.body, ok, "").Code == 200; got != x.want {
				t.Errorf("mode %s, signing in with %s: %v", c.mode, x.body, got)
			}
			// Switching a method off also ends its earlier sessions.
			if got := req(h, "POST", "/api/connect", "{}", ok, x.ck).Code != 401; got != x.want {
				t.Errorf("mode %s, earlier session: %v", c.mode, got)
			}
		}
	}
}

func TestSettings(t *testing.T) {
	d := t.TempDir()
	if s, err := loadSettings(d); err != nil || s != defaultSettings() {
		t.Fatal("defaults", s, err)
	}
	n := settings{"windows", 30, 4, 720, "intel"}
	if err := saveSettings(d, n); err != nil {
		t.Fatal(err)
	}
	if s, err := loadSettings(d); err != nil || s != n {
		t.Fatal("saving", s, err)
	}
	for _, bad := range []settings{{"nobody", 60, 40, 0, "auto"}, {"both", 500, 40, 0, "auto"}, {"both", 60, 999, 0, "auto"}, {"both", 60, 40, 721, "auto"}, {"both", 60, 40, 0, "x"}} {
		if saveSettings(d, bad) == nil {
			t.Error("accepted", bad)
		}
	}
	if w, h := scaled(1920, 1080, 720); w != 1280 || h != 720 {
		t.Error(w, h)
	}
	if w, h := scaled(1366, 768, 720); w%2 != 0 || h != 720 {
		t.Error(w, h)
	}
	if w, h := scaled(1280, 720, 1080); w != 1280 || h != 720 {
		t.Error("must not enlarge", w, h)
	}
}

func TestRoundTrip(t *testing.T) {
	now := time.Unix(1797922070, 250000000)
	mid := func(x time.Time) uint32 {
		return uint32(uint64(x.Unix()+2208988800)<<16) | uint32(uint64(x.Nanosecond())<<16/1e9)
	}
	// Sent 500 ms ago and held for 480 ms, so the trip took 20 ms.
	if us := roundTrip(now, mid(now.Add(-500*time.Millisecond)), 480*65536/1000); us < 19900 || us > 20100 {
		t.Error(us)
	}
	if roundTrip(now, 0, 0) != 0 || roundTrip(now, mid(now.Add(time.Second)), 0) != 0 || roundTrip(now, mid(now.Add(-time.Minute)), 0) != 0 {
		t.Error("nonsense must be ignored")
	}
}

// Every translation must have the same keys and placeholders as English.
func TestLocales(t *testing.T) {
	read := func(l string) map[string]string {
		b, err := webFS.ReadFile("locales/" + l + ".json")
		m := map[string]string{}
		if err == nil {
			err = json.Unmarshal(b, &m)
		}
		if err != nil {
			t.Fatal(l, err)
		}
		return m
	}
	args := func(s string) []string {
		a := regexp.MustCompile(`\{\d\}`).FindAllString(s, -1)
		slices.Sort(a)
		return a
	}
	en := read("en")
	for _, l := range languages() {
		m := read(l)
		for k, v := range en {
			if m[k] == "" {
				t.Errorf("%s: missing %s", l, k)
			} else if !slices.Equal(args(m[k]), args(v)) {
				t.Errorf("%s: placeholders differ in %s", l, k)
			}
		}
		for k := range m {
			if en[k] == "" {
				t.Errorf("%s: unknown key %s", l, k)
			}
		}
	}
	// Texts used by the server, page and window must exist.
	used := regexp.MustCompile(`(?:data-i18n(?:-label)?="|\bt\('|userError\{"|\{l:T |Loc\.T\(")([a-z_.]+)`)
	files, _ := filepath.Glob("*.go")
	for _, p := range []string{"web/*", "app/*.cs", "app/*.xaml"} {
		more, _ := filepath.Glob(p)
		files = append(files, more...)
	}
	for _, f := range files {
		b, _ := os.ReadFile(f)
		for _, m := range used.FindAllStringSubmatch(string(b), -1) {
			k := m[1]
			if strings.HasPrefix(m[0], "userError") {
				k = "error." + k
			}
			if en[k] == "" && !strings.HasSuffix(k, ".") {
				t.Errorf("%s uses unknown text %s", f, k)
			}
		}
	}
}

func TestSamePC(t *testing.T) {
	for addr, want := range map[string]bool{"127.0.0.1:5000": true, "[::1]:5000": true, "192.0.2.1:5000": false, "": false} {
		if samePC(addr) != want {
			t.Error(addr)
		}
	}
	for _, ip := range localIPs() {
		if !samePC(ip.String() + ":5000") {
			t.Error("own address not recognised", ip)
		}
	}
}

func TestLockScreen(t *testing.T) {
	if !fileExists(filepath.Join(os.Getenv("SystemRoot"), `Web\Screen\img100.jpg`)) {
		t.Skip("this Windows has no lock screen pictures")
	}
	h := testServer(t).routes()
	w := req(h, "GET", "/api/lockscreen", "", "", "")
	if w.Code != 200 || !strings.HasPrefix(w.Header().Get("Content-Type"), "image/") || w.Body.Len() < 1000 {
		t.Error("picture", w.Code, w.Header().Get("Content-Type"), w.Body.Len())
	}
	// The account name is only for signed-in browsers.
	if w := req(h, "GET", "/api/me", "", "", ""); w.Code != 401 {
		t.Error("name shown without signing in", w.Code)
	}
	secret := filepath.Join(t.TempDir(), "a.jpg")
	os.WriteFile(secret, []byte("not a picture"), 0o600)
	if b, _, _ := readPicture(secret, 1<<20); b != nil {
		t.Error("served a file that is not a picture")
	}
}

func TestLogoutEndsSession(t *testing.T) {
	s := testServer(t)
	h := s.routes()
	const ok = "https://pc:8080"
	ck := req(h, "POST", "/api/login", `{"password":"good-password-1"}`, ok, "").Result().Cookies()[0].Value
	if req(h, "GET", "/api/me", "", "", ck).Code != 200 {
		t.Fatal("not signed in")
	}
	if w := req(h, "POST", "/api/logout", "{}", ok, ck); w.Code != 200 {
		t.Error("sign-out failed", w.Code)
	}
	// The old cookie must be useless, even if a browser kept it.
	if req(h, "GET", "/api/me", "", "", ck).Code != 401 {
		t.Error("the session survived signing out")
	}
}
