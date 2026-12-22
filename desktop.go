package main

// Cursor shape and the text clipboard.

import (
	"bytes"
	"encoding/base64"
	"image"
	"image/color"
	"image/png"
	"runtime"
	"syscall"
	"time"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	pGetCursorInfo      = user32.NewProc("GetCursorInfo")
	pGetIconInfo        = user32.NewProc("GetIconInfo")
	pDrawIconEx         = user32.NewProc("DrawIconEx")
	pGetObject          = gdi32.NewProc("GetObjectW")
	pCreateCompatibleDC = gdi32.NewProc("CreateCompatibleDC")
	pCreateDIBSection   = gdi32.NewProc("CreateDIBSection")
	pSelectObject       = gdi32.NewProc("SelectObject")
	pDeleteObject       = gdi32.NewProc("DeleteObject")
	pDeleteDC           = gdi32.NewProc("DeleteDC")

	pGetClipSeq       = user32.NewProc("GetClipboardSequenceNumber")
	pOpenClipboard    = user32.NewProc("OpenClipboard")
	pCloseClipboard   = user32.NewProc("CloseClipboard")
	pEmptyClipboard   = user32.NewProc("EmptyClipboard")
	pGetClipboardData = user32.NewProc("GetClipboardData")
	pSetClipboardData = user32.NewProc("SetClipboardData")
	pIsFormatAvail    = user32.NewProc("IsClipboardFormatAvailable")
	pRegisterFormat   = user32.NewProc("RegisterClipboardFormatW")
	pGlobalAlloc      = kernel32.NewProc("GlobalAlloc")
	pGlobalLock       = kernel32.NewProc("GlobalLock")
	pGlobalUnlock     = kernel32.NewProc("GlobalUnlock")
	pGlobalSize       = kernel32.NewProc("GlobalSize")
	pGlobalFree       = kernel32.NewProc("GlobalFree")
	pRtlMoveMemory    = kernel32.NewProc("RtlMoveMemory")
)

type cursorMsg struct {
	T   string `json:"t"` // "cur"
	PNG string `json:"png"`
	X   int    `json:"x"`
	Y   int    `json:"y"`
}

func watchCursor(active func() bool, changed func(cursorMsg)) {
	runtime.LockOSThread()
	var desk deskThread
	last := ^uintptr(0)
	for ; ; time.Sleep(30 * time.Millisecond) {
		if !active() {
			last = ^uintptr(0)
			time.Sleep(200 * time.Millisecond)
			continue
		}
		desk.follow()
		ci := struct {
			size, flags uint32
			cur         uintptr
			x, y        int32
		}{}
		ci.size = uint32(unsafe.Sizeof(ci))
		if r, _, _ := pGetCursorInfo.Call(uintptr(unsafe.Pointer(&ci))); r == 0 {
			continue
		}
		if ci.flags&1 == 0 {
			ci.cur = 0
		}
		if ci.cur == last {
			continue
		}
		last = ci.cur
		m := cursorMsg{T: "cur"}
		if ci.cur != 0 {
			if img, x, y := cursorImage(ci.cur); img != nil {
				var b bytes.Buffer
				png.Encode(&b, img)
				m.PNG, m.X, m.Y = base64.StdEncoding.EncodeToString(b.Bytes()), x, y
			}
		}
		changed(m)
	}
}

func cursorImage(cur uintptr) (*image.NRGBA, int, int) {
	var ii struct {
		icon        int32
		hx, hy      uint32
		mask, color uintptr
	}
	if r, _, _ := pGetIconInfo.Call(cur, uintptr(unsafe.Pointer(&ii))); r == 0 {
		return nil, 0, 0
	}
	defer pDeleteObject.Call(ii.mask)
	var bm struct {
		typ, w, h, wb int32
		planes, bpp   uint16
		bits          uintptr
	}
	src := ii.mask
	if ii.color != 0 {
		defer pDeleteObject.Call(ii.color)
		src = ii.color
	}
	pGetObject.Call(src, unsafe.Sizeof(bm), uintptr(unsafe.Pointer(&bm)))
	w, h := int(bm.w), int(bm.h)
	if ii.color == 0 {
		h /= 2 // AND and XOR masks, one below the other
	}
	if w <= 0 || h <= 0 || w > 256 || h > 256 {
		return nil, 0, 0
	}
	black, white := drawIcon(cur, w, h, 0), drawIcon(cur, w, h, 0xFF)
	if black == nil || white == nil {
		return nil, 0, 0
	}
	// Transparency follows from the difference between black and white backgrounds.
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	inv := make([]bool, w*h)
	for i := 0; i < w*h; i++ {
		b, g, r := int(black[i*4]), int(black[i*4+1]), int(black[i*4+2])
		diff := int(white[i*4+1]) - g
		if diff < -128 { // a pixel that inverts the background, as in the text cursor
			inv[i] = true
			img.SetNRGBA(i%w, i/w, color.NRGBA{0, 0, 0, 255})
			continue
		}
		a := 255 - min(max(diff, 0), 255)
		if a == 0 {
			continue
		}
		un := func(v int) uint8 { return uint8(min(v*255/a, 255)) }
		img.SetNRGBA(i%w, i/w, color.NRGBA{un(r), un(g), un(b), uint8(a)})
	}
	// A white outline keeps inverting cursors visible on dark backgrounds too.
	for i, v := range inv {
		if !v {
			continue
		}
		for _, d := range [][2]int{{-1, 0}, {1, 0}, {0, -1}, {0, 1}} {
			x, y := i%w+d[0], i/w+d[1]
			if x >= 0 && y >= 0 && x < w && y < h && img.NRGBAAt(x, y).A == 0 {
				img.SetNRGBA(x, y, color.NRGBA{255, 255, 255, 220})
			}
		}
	}
	return img, int(ii.hx), int(ii.hy)
}

func drawIcon(cur uintptr, w, h int, bg byte) []byte {
	dc, _, _ := pCreateCompatibleDC.Call(0)
	if dc == 0 {
		return nil
	}
	defer pDeleteDC.Call(dc)
	bi := struct {
		size          uint32
		w, h          int32
		planes, bpp   uint16
		comp, imgSize uint32
		xp, yp        int32
		used, imp     uint32
		_             uint32
	}{size: 40, w: int32(w), h: int32(-h), planes: 1, bpp: 32}
	var bits unsafe.Pointer
	bmp, _, _ := pCreateDIBSection.Call(dc, uintptr(unsafe.Pointer(&bi)), 0, uintptr(unsafe.Pointer(&bits)), 0, 0)
	if bmp == 0 {
		return nil
	}
	defer pDeleteObject.Call(bmp)
	old, _, _ := pSelectObject.Call(dc, bmp)
	defer pSelectObject.Call(dc, old)
	px := unsafe.Slice((*byte)(bits), w*h*4)
	for i := range px {
		px[i] = bg
	}
	pDrawIconEx.Call(dc, 0, 0, cur, uintptr(w), uintptr(h), 0, 0, 3)
	return append([]byte(nil), px...)
}

// ---- clipboard ----

const (
	cfUnicodeText = 13
	maxClip       = 1 << 20
)

func openClip() bool {
	for n := 0; n < 10; n++ {
		if r, _, _ := pOpenClipboard.Call(0); r != 0 {
			return true
		}
		time.Sleep(15 * time.Millisecond)
	}
	return false
}

type clipboard struct {
	set     chan clipSet
	changed func(string)
	active  func() bool
}

type clipSet struct {
	text string
	done chan struct{}
}

func newClipboard(active func() bool, changed func(string)) *clipboard {
	c := &clipboard{set: make(chan clipSet, 4), changed: changed, active: active}
	go c.loop()
	return c
}

func (c *clipboard) write(text string) {
	s := clipSet{text, make(chan struct{})}
	select {
	case c.set <- s:
	case <-time.After(time.Second):
		return
	}
	select {
	case <-s.done:
	case <-time.After(time.Second):
	}
}

func (c *clipboard) loop() {
	runtime.LockOSThread()
	private, _, _ := pRegisterFormat.Call(uintptr(unsafe.Pointer(syscall.StringToUTF16Ptr("ExcludeClipboardContentFromMonitorProcessing"))))
	last, _, _ := pGetClipSeq.Call()
	var own string
	tick := time.NewTicker(200 * time.Millisecond)
	for {
		select {
		case s := <-c.set:
			if currentInputDesktop() == "Default" && writeClip(s.text) {
				own = s.text
			}
			close(s.done)
		case <-tick.C:
			seq, _, _ := pGetClipSeq.Call()
			if seq == last {
				continue
			}
			last = seq
			if !c.active() || currentInputDesktop() != "Default" {
				continue
			}
			// Password managers mark entries that must not be passed on.
			if r, _, _ := pIsFormatAvail.Call(private); r != 0 {
				continue
			}
			if t := readClip(); t != "" && t != own {
				c.changed(t)
			}
			own = ""
		}
	}
}

func readClip() string {
	if !openClip() {
		return ""
	}
	defer pCloseClipboard.Call()
	h, _, _ := pGetClipboardData.Call(cfUnicodeText)
	if h == 0 {
		return ""
	}
	n, _, _ := pGlobalSize.Call(h)
	if n < 2 || n > maxClip*2 {
		return ""
	}
	p, _, _ := pGlobalLock.Call(h)
	if p == 0 {
		return ""
	}
	defer pGlobalUnlock.Call(h)
	u := make([]uint16, n/2)
	pRtlMoveMemory.Call(uintptr(unsafe.Pointer(&u[0])), p, uintptr(len(u)*2))
	return windows.UTF16ToString(u)
}

func writeClip(s string) bool {
	u := append(utf16.Encode([]rune(s)), 0)
	h, _, _ := pGlobalAlloc.Call(2, uintptr(len(u)*2))
	if h == 0 {
		return false
	}
	p, _, _ := pGlobalLock.Call(h)
	pRtlMoveMemory.Call(p, uintptr(unsafe.Pointer(&u[0])), uintptr(len(u)*2))
	pGlobalUnlock.Call(h)
	if !openClip() {
		pGlobalFree.Call(h)
		return false
	}
	defer pCloseClipboard.Call()
	pEmptyClipboard.Call()
	if r, _, _ := pSetClipboardData.Call(cfUnicodeText, h); r == 0 {
		pGlobalFree.Call(h)
		return false
	}
	return true
}
