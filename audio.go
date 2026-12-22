package main

// System sound: WASAPI loopback -> ffmpeg (Opus) -> WebRTC.

import (
	"bufio"
	"fmt"
	"io"
	"log"
	"runtime"
	"sync/atomic"
	"time"
	"unsafe"

	"github.com/pion/webrtc/v4"
	"github.com/pion/webrtc/v4/pkg/media"
	"golang.org/x/sys/windows"
)

var (
	ole32             = windows.NewLazySystemDLL("ole32.dll")
	pCoCreateInstance = ole32.NewProc("CoCreateInstance")
)

type audio struct {
	ffmpeg string
	track  *webrtc.TrackLocalStaticSample
	active func() bool
	sent   atomic.Int64
}

func newAudio(ffmpeg string, active func() bool) (*audio, error) {
	tr, err := webrtc.NewTrackLocalStaticSample(webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeOpus, ClockRate: 48000, Channels: 2}, "audio", "winbeam-audio")
	return &audio{ffmpeg: ffmpeg, track: tr, active: active}, err
}

func (a *audio) run() {
	runtime.LockOSThread()
	windows.CoInitializeEx(0, windows.COINIT_MULTITHREADED)
	var last string
	for ; ; time.Sleep(time.Second) {
		if !a.active() {
			continue
		}
		if err := a.session(); err != nil && err.Error() != last {
			last = err.Error()
			log.Printf("audio: %v", err)
		}
	}
}

const frameBytes = 4 // stereo, 16 bit

func (a *audio) session() error {
	clsid, iid := mustGUID("{BCDE0395-E52F-467C-8E3D-C4579291692E}"), mustGUID("{A95664D2-9614-4F35-A746-DE8DB63617E6}")
	var enum *comObj
	if r, _, _ := pCoCreateInstance.Call(uintptr(unsafe.Pointer(&clsid)), 0, 1, uintptr(unsafe.Pointer(&iid)), uintptr(unsafe.Pointer(&enum))); int32(r) < 0 {
		return fmt.Errorf("MMDeviceEnumerator: 0x%x", uint32(r))
	}
	defer enum.release()
	dev, id, err := defaultOutput(enum)
	if err != nil {
		return err
	}
	defer dev.release()
	iidClient := mustGUID("{1CB9AD4C-DBFA-4c32-B178-C2F568A703B2}")
	var cl *comObj
	if err := dev.call(3, uintptr(unsafe.Pointer(&iidClient)), 1, 0, uintptr(unsafe.Pointer(&cl))); err != nil {
		return err
	}
	defer cl.release()
	wf := struct {
		tag, ch     uint16
		rate, bytes uint32
		align, bits uint16
		cb          uint16
	}{1, 2, 48000, 48000 * frameBytes, frameBytes, 16, 0}
	const loopback, autoConvert, srcQuality = 0x00020000, 0x80000000, 0x08000000
	if err := cl.call(3, 0, loopback|autoConvert|srcQuality, 1000000, 0, uintptr(unsafe.Pointer(&wf)), 0); err != nil {
		return fmt.Errorf("initialize: %w", err)
	}
	iidCap := mustGUID("{C8ADBD64-E71E-48a0-A4DE-185C395CD317}")
	var capt *comObj
	if err := cl.call(14, uintptr(unsafe.Pointer(&iidCap)), uintptr(unsafe.Pointer(&capt))); err != nil {
		return err
	}
	defer capt.release()

	ff, err := startOnDesktop("Default", a.ffmpeg, "-hide_banner", "-loglevel", "warning",
		"-probesize", "32", "-analyzeduration", "0", "-fflags", "nobuffer",
		"-f", "s16le", "-ar", "48000", "-ch_layout", "stereo", "-i", "pipe:0",
		"-c:a", "libopus", "-application", "lowdelay", "-frame_duration", "10", "-b:a", "160k", "-vbr", "on",
		"-page_duration", "10000", "-flush_packets", "1", "-f", "ogg", "pipe:1")
	if err != nil {
		return err
	}
	defer ff.kill()
	go logPipe("ffmpeg (audio)", ff.Stderr, func(string) {})
	go a.forward(ff.Stdout)

	if err := cl.call(10); err != nil {
		return err
	}
	defer cl.call(11)
	log.Printf("audio: started")
	start, checked := time.Now(), time.Now()
	written := int64(0) // samples
	silence := make([]byte, 480*frameBytes)
	for a.active() {
		time.Sleep(5 * time.Millisecond)
		for {
			var n uint32
			if err := capt.call(5, uintptr(unsafe.Pointer(&n))); err != nil {
				return err // e.g. the device was changed
			}
			if n == 0 {
				break
			}
			var p unsafe.Pointer
			var frames, flags uint32
			if err := capt.call(3, uintptr(unsafe.Pointer(&p)), uintptr(unsafe.Pointer(&frames)), uintptr(unsafe.Pointer(&flags)), 0, 0); err != nil {
				return err
			}
			buf := make([]byte, int(frames)*frameBytes)
			if flags&2 == 0 && frames > 0 {
				copy(buf, unsafe.Slice((*byte)(p), len(buf)))
			}
			capt.call(4, uintptr(frames))
			if _, err := ff.Stdin.Write(buf); err != nil {
				return err
			}
			written += int64(frames)
		}
		// Windows gives no samples while nothing plays. Fill in silence, or
		// the browser would keep raising its delay.
		want := int64(time.Since(start).Seconds() * 48000)
		if want-written > 48000 { // e.g. after the PC slept
			start, written, want = time.Now(), 0, 0
		}
		for want-written > 48*60 {
			if _, err := ff.Stdin.Write(silence); err != nil {
				return err
			}
			written += 480
		}
		if time.Since(checked) > 2*time.Second {
			checked = time.Now()
			d, now, err := defaultOutput(enum)
			if err == nil {
				d.release()
			}
			if now != id {
				return fmt.Errorf("output device changed")
			}
		}
	}
	return nil
}

func defaultOutput(enum *comObj) (*comObj, string, error) {
	var dev *comObj
	if err := enum.call(4, 0, 0, uintptr(unsafe.Pointer(&dev))); err != nil {
		return nil, "", fmt.Errorf("no output device: %w", err)
	}
	var p *uint16
	if err := dev.call(5, uintptr(unsafe.Pointer(&p))); err != nil {
		dev.release()
		return nil, "", err
	}
	defer windows.CoTaskMemFree(unsafe.Pointer(p))
	return dev, windows.UTF16PtrToString(p), nil
}

func (a *audio) forward(r io.ReadCloser) {
	defer r.Close()
	br := bufio.NewReader(r)
	for {
		packets, err := oggPage(br)
		if err != nil {
			return
		}
		for _, p := range packets {
			if len(p) >= 8 && (string(p[:8]) == "OpusHead" || string(p[:8]) == "OpusTags") {
				continue
			}
			a.sent.Add(int64(len(p) + 12))
			a.track.WriteSample(media.Sample{Data: p, Duration: 10 * time.Millisecond})
		}
	}
}

// oggPage reads one Ogg page and splits it into packets.
func oggPage(r io.Reader) ([][]byte, error) {
	var h [27]byte
	if _, err := io.ReadFull(r, h[:]); err != nil {
		return nil, err
	}
	if string(h[:4]) != "OggS" {
		return nil, fmt.Errorf("not an Ogg stream")
	}
	segs := make([]byte, h[26])
	if _, err := io.ReadFull(r, segs); err != nil {
		return nil, err
	}
	var out [][]byte
	var cur []byte
	for _, s := range segs {
		b := make([]byte, s)
		if _, err := io.ReadFull(r, b); err != nil {
			return nil, err
		}
		cur = append(cur, b...)
		if s < 255 {
			out = append(out, cur)
			cur = nil
		}
	}
	return out, nil
}
