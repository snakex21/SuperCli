package glaze

import (
	"fmt"
	"os"
	"runtime"
	"sync"
	"syscall"
	"unsafe"

	"github.com/ebitengine/purego"
)

// Local extension: the window and WebView background before the page paints.
// Without it the window class has no brush (black under DWM) and WebView2
// paints its default background until the first page frame, so the app
// flashed black at startup. SetDefaultBackground must be called before
// New/NewWindow; it sets
//   - the window class brush (the native window's own background),
//   - WEBVIEW2_DEFAULT_BACKGROUND_COLOR for the environment being created,
//   - ICoreWebView2Controller2.put_DefaultBackgroundColor once the
//     controller exists (before it becomes visible).
//
// ICoreWebView2Controller2, IID C979903E-D4CA-4228-92EB-47EE3FA96EAB
// (WebView2 SDK WebView2.h): ICoreWebView2Controller has IUnknown 0..2 and
// 23 methods 3..25; get_DefaultBackgroundColor is slot 26, put slot 27.
// COREWEBVIEW2_COLOR is {BYTE A, R, G, B} passed by value (one register).

var (
	bgMu    sync.Mutex
	bgSet   bool
	bgR     uint8
	bgG     uint8
	bgB     uint8
	bgBrush uintptr
)

var iidController2 = guid{0xC979903E, 0xD4CA, 0x4228, [8]byte{0x92, 0xEB, 0x47, 0xEE, 0x3F, 0xA9, 0x6E, 0xAB}}

type controller2Vtbl struct {
	iUnknownVtbl
	inherited                 [23]uintptr
	getDefaultBackgroundColor uintptr
	putDefaultBackgroundColor uintptr
}

type controller2 struct{ vtbl *controller2Vtbl }

// SetDefaultBackground sets the opaque colour shown by the window and the
// WebView before the page's first frame.
func SetDefaultBackground(r, g, b uint8) {
	bgMu.Lock()
	defer bgMu.Unlock()
	bgSet, bgR, bgG, bgB = true, r, g, b
}

func defaultBackgroundBrush() uintptr {
	bgMu.Lock()
	defer bgMu.Unlock()
	if !bgSet {
		return 0
	}
	if bgBrush != 0 {
		return bgBrush
	}
	gdi32, err := syscall.LoadLibrary("gdi32.dll")
	if err != nil {
		return 0
	}
	addr, err := syscall.GetProcAddress(gdi32, "CreateSolidBrush")
	if err != nil {
		return 0
	}
	colorref := uintptr(bgR) | uintptr(bgG)<<8 | uintptr(bgB)<<16
	bgBrush, _, _ = purego.SyscallN(addr, colorref)
	return bgBrush
}

func applyDefaultBackgroundEnv() {
	bgMu.Lock()
	defer bgMu.Unlock()
	if bgSet && os.Getenv("WEBVIEW2_DEFAULT_BACKGROUND_COLOR") == "" {
		_ = os.Setenv("WEBVIEW2_DEFAULT_BACKGROUND_COLOR", fmt.Sprintf("FF%02X%02X%02X", bgR, bgG, bgB))
	}
}

func (w *webview) applyDefaultBackground() {
	bgMu.Lock()
	set, r, g, b := bgSet, bgR, bgG, bgB
	bgMu.Unlock()
	if !set || w.controller == 0 {
		return
	}
	ctrl := asController(w.controller)
	var out uintptr
	hr, _, _ := purego.SyscallN(ctrl.vtbl.QueryInterface, w.controller,
		uintptr(unsafe.Pointer(&iidController2)), uintptr(unsafe.Pointer(&out)))
	runtime.KeepAlive(&out)
	if int32(hr) < 0 || out == 0 {
		dbg("background: ICoreWebView2Controller2 unavailable (0x%08x)", uint32(hr))
		return
	}
	c2 := (*controller2)(ptr(out))
	color := uintptr(0xFF) | uintptr(r)<<8 | uintptr(g)<<16 | uintptr(b)<<24
	hr, _, _ = purego.SyscallN(c2.vtbl.putDefaultBackgroundColor, out, color)
	dbg("background: put_DefaultBackgroundColor hr=0x%08x", uint32(hr))
	purego.SyscallN(c2.vtbl.Release, out)
	runtime.KeepAlive(c2)
}

// Start cloaked: the window is created DWM-cloaked, so it is shown, laid out
// and rendered normally (WebView2 composes, the page runs animation frames)
// but nothing is displayed until SetWindowCloaked(hwnd, false). This hides
// the frames before the page's first paint (the window brush, WebView2's
// initial document). The caller must uncloak, e.g. when the page reports its
// first frame, with a timeout fallback.
var startCloaked bool

// SetStartCloaked makes the next New/NewWindow create its window cloaked.
func SetStartCloaked(v bool) {
	bgMu.Lock()
	startCloaked = v
	bgMu.Unlock()
}

func shouldStartCloaked() bool {
	bgMu.Lock()
	defer bgMu.Unlock()
	return startCloaked
}

const dwmwaCloak = 13

var (
	dwmOnce    sync.Once
	dwmSetAttr uintptr
)

// SetWindowCloaked cloaks or uncloaks a top-level window (DWMWA_CLOAK).
func SetWindowCloaked(hwnd uintptr, cloaked bool) error {
	dwmOnce.Do(func() {
		if dll, err := syscall.LoadLibrary("dwmapi.dll"); err == nil {
			dwmSetAttr, _ = syscall.GetProcAddress(dll, "DwmSetWindowAttribute")
		}
	})
	if dwmSetAttr == 0 || hwnd == 0 {
		return fmt.Errorf("webview: DWM cloaking unavailable")
	}
	var v int32
	if cloaked {
		v = 1
	}
	hr, _, _ := purego.SyscallN(dwmSetAttr, hwnd, dwmwaCloak, uintptr(unsafe.Pointer(&v)), 4)
	runtime.KeepAlive(&v)
	if int32(hr) < 0 {
		return fmt.Errorf("webview: DwmSetWindowAttribute(CLOAK): HRESULT 0x%08x", uint32(hr))
	}
	return nil
}
