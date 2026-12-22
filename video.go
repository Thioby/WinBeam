package main

// Screen capture and encoding: ffmpeg (Desktop Duplication -> H.264).

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pion/rtp"
	"github.com/pion/rtp/codecs"
	"github.com/pion/webrtc/v4"
)

type encoder struct {
	name, kind, pix string
	args            []string
}

var encoders = []encoder{
	{"h264_nvenc", "nvidia", "bgra", []string{"-preset", "p3", "-tune", "ull", "-zerolatency", "1", "-delay", "0", "-rc", "vbr", "-cq", "21", "-profile:v", "high"}},
	{"h264_qsv", "intel", "nv12", []string{"-preset", "veryfast", "-async_depth", "1", "-profile:v", "high"}},
	{"libx264", "cpu", "yuv420p", []string{"-preset", "ultrafast", "-tune", "zerolatency", "-crf", "23"}},
}

// Quality steps in automatic mode (Mbit/s).
var ladder = []int{30, 16, 8, 4}

type capture struct {
	info     streamInfo
	id       int
	c        *child
	grabFail atomic.Bool // capture failed, not the encoder
}

type video struct {
	ffmpeg string
	track  *webrtc.TrackLocalStaticRTP
	pkt    rtp.Packetizer
	t0     time.Time

	mu       sync.Mutex
	viewers  int
	enc      int
	level    int
	manual   int // Mbit/s, 0 = automatic
	fps      int
	sent     atomic.Int64 // bytes sent to each viewer
	lim      settings     // upper limits from the settings window
	info     streamInfo
	seq      int
	pending  *capture
	active   *capture
	lastKey  time.Time
	lastLoss time.Time
	lastStep time.Time
	badRuns  int
	fails    int
	onSize   func(w, h int)
}

func newVideo(ffmpeg string, onSize func(w, h int)) (*video, error) {
	tr, err := webrtc.NewTrackLocalStaticRTP(webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeH264, ClockRate: 90000,
		SDPFmtpLine: h264High}, "video", "winbeam-video")
	if err != nil {
		return nil, err
	}
	return &video{ffmpeg: ffmpeg, track: tr, t0: time.Now(), fps: 60, lim: defaultSettings(), onSize: onSize,
		pkt: rtp.NewPacketizer(1200, 0, 0, &codecs.H264Payloader{}, rtp.NewRandomSequencer(), 90000)}, nil
}

func (v *video) addViewer(d int) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.viewers += d
	if v.viewers <= 0 {
		v.viewers = 0
		v.stopLocked()
		return
	}
	if d > 0 {
		v.startLocked("new viewer")
	}
}

func (v *video) stopLocked() {
	for _, c := range []*capture{v.active, v.pending} {
		if c != nil {
			c.c.kill()
		}
	}
	v.active, v.pending = nil, nil
}

// keyframe: a browser lost the picture and needs a complete frame.
func (v *video) keyframe() {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.viewers > 0 && v.pending == nil && time.Since(v.lastKey) > 2*time.Second {
		v.startLocked("keyframe requested")
	}
}

func (v *video) restart(why string) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.viewers > 0 {
		v.startLocked(why)
	}
}

func (v *video) setQuality(mbps, fps int) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if fps != 30 {
		fps = 60
	}
	if mbps < 0 || mbps > 60 {
		mbps = 0
	}
	if v.manual == mbps && v.fps == fps {
		return
	}
	v.manual, v.fps = mbps, fps
	if v.viewers > 0 {
		v.startLocked("quality changed")
	}
}

// setLimits applies the settings window. A browser may choose less, not more.
func (v *video) setLimits(n settings) {
	v.mu.Lock()
	defer v.mu.Unlock()
	old := v.lim
	v.lim = n
	if n.Encoder != old.Encoder {
		v.enc, v.fails = max(slices.Index([]string{"nvidia", "intel", "cpu"}, n.Encoder), 0), 0
	}
	n.Login = old.Login
	if n != old && v.viewers > 0 {
		v.startLocked("new settings")
	}
}

func (v *video) current() *streamInfo {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.active == nil {
		return nil
	}
	i := v.info
	return &i
}

// reportLoss adapts quality to the packet loss reported by browsers.
func (v *video) reportLoss(fraction float64) {
	v.mu.Lock()
	defer v.mu.Unlock()
	now := time.Now()
	if fraction > 0.06 {
		v.badRuns++
		v.lastLoss = now
	} else {
		v.badRuns = 0
	}
	if v.manual != 0 || v.viewers == 0 || v.pending != nil {
		return
	}
	switch {
	case v.badRuns >= 3 && v.level < len(ladder)-1 && now.Sub(v.lastStep) > 5*time.Second:
		v.level++
		v.badRuns, v.lastStep = 0, now
		v.startLocked("poor connection")
	case v.level > 0 && now.Sub(v.lastLoss) > time.Minute && now.Sub(v.lastStep) > time.Minute:
		v.level--
		v.lastStep = now
		v.startLocked("connection recovered")
	}
}

func ffArgs(ff string, d display, e encoder, mbps, fps, w, h int) []string {
	a := []string{ff, "-hide_banner", "-loglevel", "warning", "-nostdin"}
	// Adapter 0 is the default and must not be named: NVENC would then try to
	// encode on that adapter even if it is an Intel one. Starting CUDA first is no
	// option either, as it blocks screen capture on laptops with two GPUs.
	if d.Adapter != 0 {
		a = append(a, "-init_hw_device", fmt.Sprintf("d3d11va=dx:%d", d.Adapter), "-filter_hw_device", "dx")
	}
	a = append(a,
		"-filter_complex", fmt.Sprintf("ddagrab=output_idx=%d:framerate=%d:draw_mouse=0,hwdownload,format=bgra%s%s[v]", d.Output, fps, resize(d, w, h), convert(e.pix)),
		"-map", "[v]", "-c:v", e.name)
	a = append(a, e.args...)
	return append(a, "-bf", "0", "-g", fmt.Sprint(fps*20),
		"-maxrate", fmt.Sprintf("%dM", mbps), "-b:v", fmt.Sprintf("%dM", mbps), "-bufsize", fmt.Sprintf("%dk", mbps*1000/8),
		"-fps_mode", "passthrough", "-flush_packets", "1", "-flvflags", "no_duration_filesize+no_metadata", "-f", "flv", "pipe:1")
}

// scaled shrinks a picture to the given height and keeps its proportions.
func scaled(w, h, limit int) (int, int) {
	if limit == 0 || h <= limit {
		return w, h
	}
	return (w*limit/h + 1) &^ 1, limit
}

func resize(d display, w, h int) string {
	if w == d.W && h == d.H {
		return ""
	}
	return fmt.Sprintf(",scale=%d:%d:flags=bilinear", w, h)
}

func convert(pix string) string {
	if pix == "bgra" {
		return ""
	}
	return ",scale=out_color_matrix=bt709:out_range=tv,format=" + pix +
		",setparams=colorspace=bt709:color_primaries=bt709:color_trc=bt709:range=tv"
}

// startLocked starts a new capture. The old one runs until the new one delivers
// its first frame, so switching does not interrupt the picture.
func (v *video) startLocked(why string) {
	if v.pending != nil {
		v.pending.c.kill()
		v.pending = nil
	}
	v.seq++
	id := v.seq
	d, err := primaryDisplay()
	if err != nil {
		v.retryLocked(err)
		return
	}
	mbps := v.manual
	if mbps == 0 {
		mbps = ladder[v.level]
	}
	mbps, fps := min(mbps, v.lim.Mbps), min(v.fps, v.lim.FPS)
	w, h := scaled(d.W, d.H, v.lim.Height)
	e := encoders[v.enc]
	c, err := startOnDesktop(currentInputDesktop(), ffArgs(v.ffmpeg, d, e, mbps, fps, w, h)...)
	if err != nil {
		v.retryLocked(err)
		return
	}
	log.Printf("video: %s, %dx%d, %d fps, up to %d Mbit/s, desktop %s (%s)", e.name, w, h, fps, mbps, currentInputDesktop(), why)
	info := streamInfo{w, h, fps, mbps, e.kind}
	cp := &capture{id: id, c: c, info: info}
	v.pending = cp
	logged := make(chan struct{})
	go func() {
		logPipe("ffmpeg", c.Stderr, func(l string) {
			if strings.Contains(l, "ddagrab") {
				cp.grabFail.Store(true)
			}
		})
		close(logged)
	}()
	go func() {
		err := readFLV(bufio.NewReaderSize(c.Stdout, 1<<20), func(key bool, au []byte) { v.frame(cp, d, key, au) })
		c.Stdout.Close()
		select {
		case <-logged:
		case <-time.After(300 * time.Millisecond):
		}
		v.ended(cp, err)
	}()
	time.AfterFunc(5*time.Second, func() {
		v.mu.Lock()
		stuck := v.pending == cp
		v.mu.Unlock()
		if stuck {
			c.kill()
		}
	})
}

func (v *video) retryLocked(err error) {
	log.Printf("video: could not start: %v", err)
	id := v.seq
	time.AfterFunc(time.Second, func() {
		v.mu.Lock()
		defer v.mu.Unlock()
		if v.viewers > 0 && v.seq == id {
			v.startLocked("retrying")
		}
	})
}

func (v *video) frame(cp *capture, d display, key bool, au []byte) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.pending == cp && key {
		if v.active != nil {
			v.active.c.kill()
		}
		v.active, v.pending, v.info = cp, nil, cp.info
		v.lastKey, v.fails = time.Now(), 0
		go v.onSize(d.W, d.H)
	}
	if v.active != cp {
		return
	}
	ts := uint32(time.Since(v.t0).Milliseconds() * 90)
	for _, p := range v.pkt.Packetize(au, 0) {
		p.Timestamp = ts
		v.sent.Add(int64(p.MarshalSize()))
		v.track.WriteRTP(p)
	}
}

func (v *video) ended(cp *capture, err error) {
	killed := cp.c.killed.Load()
	cp.c.kill()
	v.mu.Lock()
	defer v.mu.Unlock()
	wasPending, wasActive := v.pending == cp, v.active == cp
	if wasPending {
		v.pending = nil
	}
	if wasActive {
		v.active = nil
	}
	if (!wasPending && !wasActive) || v.viewers == 0 {
		return
	}
	if wasPending && !cp.grabFail.Load() {
		v.fails++
		if v.fails%2 == 0 { // no picture from this encoder, try the next one
			v.enc = (v.enc + 1) % len(encoders)
		}
	}
	if v.pending == nil {
		v.retryAfterLocked(300*time.Millisecond, err, killed)
	}
}

func (v *video) retryAfterLocked(after time.Duration, err error, killed bool) {
	log.Printf("video: capture interrupted (%v, killed=%v), resuming", err, killed)
	id := v.seq
	time.AfterFunc(after, func() {
		v.mu.Lock()
		defer v.mu.Unlock()
		if v.viewers > 0 && v.seq == id {
			v.startLocked("resuming")
		}
	})
}

func logPipe(name string, r io.ReadCloser, line func(string)) {
	defer r.Close()
	s := bufio.NewScanner(r)
	for n := 0; s.Scan(); n++ {
		line(s.Text())
		if n < 4 && strings.TrimSpace(s.Text()) != "" {
			log.Printf("%s: %s", name, s.Text())
		}
	}
}

// readFLV splits an FLV stream into frames. FLV states the length of each frame,
// so there is no need to wait for the next one to begin, as in raw H.264.
func readFLV(r io.Reader, emit func(key bool, annexB []byte)) error {
	var hdr [13]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return err
	}
	if string(hdr[:3]) != "FLV" {
		return errors.New("not an FLV stream")
	}
	var params []byte
	for {
		var h [11]byte
		if _, err := io.ReadFull(r, h[:]); err != nil {
			return err
		}
		size := int(h[1])<<16 | int(h[2])<<8 | int(h[3])
		body := make([]byte, size+4)
		if _, err := io.ReadFull(r, body); err != nil {
			return err
		}
		body = body[:size]
		if h[0] != 9 || size < 5 || body[0]&0x0F != 7 {
			continue
		}
		switch body[1] {
		case 0:
			p, err := avcParams(body[5:])
			if err != nil {
				return err
			}
			params = p
		case 1:
			key := body[0]>>4 == 1
			var out []byte
			if key {
				out = append(out, params...)
			}
			for b := body[5:]; len(b) > 4; {
				n := int(binary.BigEndian.Uint32(b))
				if n < 0 || n > len(b)-4 {
					return errors.New("damaged H.264 frame")
				}
				if n > 0 {
					if t := b[4] & 0x1F; t != 7 && t != 8 || !key {
						out = append(append(out, 0, 0, 0, 1), b[4:4+n]...)
					}
				}
				b = b[4+n:]
			}
			if len(out) > 0 {
				emit(key, out)
			}
		}
	}
}

// avcParams extracts SPS and PPS from an AVCDecoderConfigurationRecord.
func avcParams(b []byte) ([]byte, error) {
	bad := errors.New("damaged H.264 header")
	if len(b) < 7 {
		return nil, bad
	}
	var out []byte
	count, b := int(b[5]&0x1F), b[6:]
	for pass := 0; pass < 2; pass++ {
		for ; count > 0; count-- {
			if len(b) < 2 {
				return nil, bad
			}
			n := int(binary.BigEndian.Uint16(b))
			if len(b) < 2+n {
				return nil, bad
			}
			out = append(append(out, 0, 0, 0, 1), b[2:2+n]...)
			b = b[2+n:]
		}
		if pass == 0 {
			if len(b) < 1 {
				return nil, bad
			}
			count, b = int(b[0]), b[1:]
		}
	}
	return out, nil
}
