package main

import (
	"encoding/json"
	"runtime"
	"sync"
	"time"
	"unicode/utf16"
	"unsafe"
)

var pSendInput = user32.NewProc("SendInput")

// event is a control message from the browser.
type event struct {
	T    string  `json:"t"`
	X    float64 `json:"x"`
	Y    float64 `json:"y"`
	S    uint32  `json:"s"`
	B    int     `json:"b"`
	D    bool    `json:"d"`
	C    string  `json:"c"`
	Text string  `json:"u"`
	Last bool    `json:"last"`
	Q    string  `json:"q"`
	FPS  int     `json:"fps"`
}

type inputMsg struct {
	from any
	ev   event
}

type injector struct {
	ch      chan inputMsg
	mu      sync.Mutex
	keys    map[string]any // held key -> who pressed it
	buttons map[int]any
}

func newInjector() *injector {
	i := &injector{ch: make(chan inputMsg, 512), keys: map[string]any{}, buttons: map[int]any{}}
	go i.loop()
	return i
}

func (i *injector) send(from any, raw []byte) {
	var ev event
	if json.Unmarshal(raw, &ev) == nil {
		i.push(from, ev)
	}
}

func (i *injector) push(from any, ev event) {
	if ev.T == "m" { // moves may be lost, nothing else may
		select {
		case i.ch <- inputMsg{from, ev}:
		default:
		}
		return
	}
	select {
	case i.ch <- inputMsg{from, ev}:
	case <-time.After(time.Second):
	}
}

func (i *injector) loop() {
	runtime.LockOSThread()
	var desk deskThread
	for m := range i.ch {
		desk.follow()
		i.apply(m)
	}
}

const (
	mMove, mAbs                     = 0x0001, 0x8000
	mWheel, mHWheel                 = 0x0800, 0x1000
	kExtended, kUp, kUnicode, kScan = 1, 2, 4, 8
)

var btnFlags = map[int][3]uint32{ // button -> down, up, data
	0: {0x0002, 0x0004, 0}, 1: {0x0020, 0x0040, 0}, 2: {0x0008, 0x0010, 0},
	3: {0x0080, 0x0100, 1}, 4: {0x0080, 0x0100, 2},
}

func (i *injector) apply(m inputMsg) {
	ev := m.ev
	switch ev.T {
	case "m":
		mouse(mMove|mAbs, ev.X, ev.Y, 0)
	case "b":
		f, ok := btnFlags[ev.B]
		if !ok {
			return
		}
		mouse(mMove|mAbs, ev.X, ev.Y, 0)
		if ev.D {
			i.buttons[ev.B] = m.from
			mouse(f[0], 0, 0, f[2])
		} else if _, held := i.buttons[ev.B]; held {
			delete(i.buttons, ev.B)
			mouse(f[1], 0, 0, f[2])
		}
	case "w":
		if d := clampWheel(ev.Y); d != 0 {
			mouse(mWheel, 0, 0, uint32(int32(-d)))
		}
		if d := clampWheel(ev.X); d != 0 {
			mouse(mHWheel, 0, 0, uint32(int32(d)))
		}
	case "k":
		sc, ok := scancodes[ev.C]
		if !ok {
			return
		}
		if ev.D {
			i.keys[ev.C] = m.from
		} else if _, held := i.keys[ev.C]; held {
			delete(i.keys, ev.C)
		} else {
			return
		}
		key(sc, ev.D)
	case "u":
		if len(ev.Text) > 64 {
			return
		}
		for _, u := range utf16.Encode([]rune(ev.Text)) {
			keyRaw(0, u, kUnicode)
			keyRaw(0, u, kUnicode|kUp)
		}
	case "r": // release everything this browser holds
		for c, who := range i.keys {
			if who == m.from {
				key(scancodes[c], false)
				delete(i.keys, c)
			}
		}
		for b, who := range i.buttons {
			if who == m.from {
				mouse(btnFlags[b][1], 0, 0, btnFlags[b][2])
				delete(i.buttons, b)
			}
		}
	}
}

func clampWheel(v float64) int { return int(min(max(v, -2400), 2400)) }

func norm(v float64) int32 { return int32(min(max(v, 0), 1) * 65535) }

type mouseInput struct {
	typ              uint32
	_                uint32
	dx, dy           int32
	data, flags, tim uint32
	_                uint32
	extra            uintptr
}

type keyInput struct {
	typ        uint32
	_          uint32
	vk, scan   uint16
	flags, tim uint32
	_          uint32
	extra      uintptr
	_          [8]byte
}

func mouse(flags uint32, x, y float64, data uint32) {
	in := mouseInput{typ: 0, flags: flags, data: data}
	if flags&mAbs != 0 {
		in.dx, in.dy = norm(x), norm(y)
	}
	pSendInput.Call(1, uintptr(unsafe.Pointer(&in)), unsafe.Sizeof(in))
}

func key(sc uint16, down bool) {
	f := uint32(kScan)
	if sc&0xE000 != 0 {
		f |= kExtended
	}
	if !down {
		f |= kUp
	}
	keyRaw(0, sc&0xFF, f)
}

func keyRaw(vk, scan uint16, flags uint32) {
	in := keyInput{typ: 1, vk: vk, scan: scan, flags: flags}
	pSendInput.Call(1, uintptr(unsafe.Pointer(&in)), unsafe.Sizeof(in))
}

// scancodes maps KeyboardEvent.code to PC scan codes (0xE0xx = extended).
var scancodes = map[string]uint16{
	"Escape": 0x01, "Digit1": 0x02, "Digit2": 0x03, "Digit3": 0x04, "Digit4": 0x05, "Digit5": 0x06,
	"Digit6": 0x07, "Digit7": 0x08, "Digit8": 0x09, "Digit9": 0x0A, "Digit0": 0x0B, "Minus": 0x0C, "Equal": 0x0D,
	"Backspace": 0x0E, "Tab": 0x0F, "KeyQ": 0x10, "KeyW": 0x11, "KeyE": 0x12, "KeyR": 0x13, "KeyT": 0x14,
	"KeyY": 0x15, "KeyU": 0x16, "KeyI": 0x17, "KeyO": 0x18, "KeyP": 0x19, "BracketLeft": 0x1A, "BracketRight": 0x1B,
	"Enter": 0x1C, "ControlLeft": 0x1D, "KeyA": 0x1E, "KeyS": 0x1F, "KeyD": 0x20, "KeyF": 0x21, "KeyG": 0x22,
	"KeyH": 0x23, "KeyJ": 0x24, "KeyK": 0x25, "KeyL": 0x26, "Semicolon": 0x27, "Quote": 0x28, "Backquote": 0x29,
	"ShiftLeft": 0x2A, "Backslash": 0x2B, "KeyZ": 0x2C, "KeyX": 0x2D, "KeyC": 0x2E, "KeyV": 0x2F, "KeyB": 0x30,
	"KeyN": 0x31, "KeyM": 0x32, "Comma": 0x33, "Period": 0x34, "Slash": 0x35, "ShiftRight": 0x36,
	"NumpadMultiply": 0x37, "AltLeft": 0x38, "Space": 0x39, "CapsLock": 0x3A,
	"F1": 0x3B, "F2": 0x3C, "F3": 0x3D, "F4": 0x3E, "F5": 0x3F, "F6": 0x40, "F7": 0x41, "F8": 0x42, "F9": 0x43, "F10": 0x44,
	"NumLock": 0xE045, "ScrollLock": 0x46, "Numpad7": 0x47, "Numpad8": 0x48, "Numpad9": 0x49, "NumpadSubtract": 0x4A,
	"Numpad4": 0x4B, "Numpad5": 0x4C, "Numpad6": 0x4D, "NumpadAdd": 0x4E, "Numpad1": 0x4F, "Numpad2": 0x50,
	"Numpad3": 0x51, "Numpad0": 0x52, "NumpadDecimal": 0x53, "IntlBackslash": 0x56, "F11": 0x57, "F12": 0x58,
	"NumpadEnter": 0xE01C, "ControlRight": 0xE01D, "NumpadDivide": 0xE035, "PrintScreen": 0xE037, "AltRight": 0xE038,
	"Home": 0xE047, "ArrowUp": 0xE048, "PageUp": 0xE049, "ArrowLeft": 0xE04B, "ArrowRight": 0xE04D, "End": 0xE04F,
	"ArrowDown": 0xE050, "PageDown": 0xE051, "Insert": 0xE052, "Delete": 0xE053,
	"MetaLeft": 0xE05B, "MetaRight": 0xE05C, "ContextMenu": 0xE05D,
	"AudioVolumeMute": 0xE020, "AudioVolumeDown": 0xE02E, "AudioVolumeUp": 0xE030, "MediaPlayPause": 0xE022,
	"MediaTrackNext": 0xE019, "MediaTrackPrevious": 0xE010,
}
