//go:build windows

package webgui

import (
	"encoding/base64"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	"github.com/crgimenes/glaze"
	"golang.org/x/sys/windows"
)

var (
	user32DLL          = windows.NewLazySystemDLL("user32.dll")
	kernel32DLL        = windows.NewLazySystemDLL("kernel32.dll")
	shell32DLL         = windows.NewLazySystemDLL("shell32.dll")
	shcoreDLL          = windows.NewLazySystemDLL("shcore.dll")
	loadImageW         = user32DLL.NewProc("LoadImageW")
	sendMessageW       = user32DLL.NewProc("SendMessageW")
	getSystemMetricsW  = user32DLL.NewProc("GetSystemMetrics")
	getWindowPlacement = user32DLL.NewProc("GetWindowPlacement")
	showWindowW        = user32DLL.NewProc("ShowWindow")
	setWindowLongW     = user32DLL.NewProc("SetWindowLongPtrW")
	setClassLongW      = user32DLL.NewProc("SetClassLongPtrW")
	callWindowProcW    = user32DLL.NewProc("CallWindowProcW")
	messageBoxW        = user32DLL.NewProc("MessageBoxW")
	setForegroundW     = user32DLL.NewProc("SetForegroundWindow")
	isIconicW          = user32DLL.NewProc("IsIconic")
	getModuleW         = kernel32DLL.NewProc("GetModuleHandleW")
	setAppID           = shell32DLL.NewProc("SetCurrentProcessExplicitAppUserModelID")
	setDPIContext      = user32DLL.NewProc("SetProcessDpiAwarenessContext")
	setDPIAware        = user32DLL.NewProc("SetProcessDPIAware")
	setDPIShcore       = shcoreDLL.NewProc("SetProcessDpiAwareness")
	nativeWebViewEnvMu sync.Mutex
)

const (
	imageIcon      = 1
	lrDefaultSize  = 0x0040
	lrLoadFromFile = 0x0010
	lrShared       = 0x8000
	wmSetIcon      = 0x0080
	iconSmall      = 0
	iconBig        = 1
	gclpHIcon      = -14
	gclpHIconSmall = -34
	appIconID      = 1
	smCXScreen     = 0
	smCYScreen     = 1
	wmSize         = 0x0005
	wmClose        = 0x0010
	mbYesNoCancel  = 0x00000003
	mbIconWarning  = 0x00000030
	idYes          = 6
	idNo           = 7
	swHide         = 0
	swShow         = 5
	swRestore      = 9
	swMaximize     = 3
)

type nativePoint struct {
	X int32
	Y int32
}

type nativeRect struct {
	Left   int32
	Top    int32
	Right  int32
	Bottom int32
}

type nativeWindowPlacement struct {
	Length         uint32
	Flags          uint32
	ShowCommand    uint32
	MinPosition    nativePoint
	MaxPosition    nativePoint
	NormalPosition nativeRect
}

type nativeSaveResult struct {
	Saved bool   `json:"saved"`
	Path  string `json:"path,omitempty"`
}

// runNativeAppWindow hosts the local GUI in a real Win32 window backed by the
// system WebView2 runtime. The process therefore has SuperCli's own taskbar and
// Alt+Tab identity instead of appearing as a Chrome/Edge app-mode window.
func runNativeAppWindow(opts nativeWindowOptions) error {
	url, appName, dataDir, iconPath := opts.URL, opts.AppName, opts.DataDir, opts.IconPath
	enablePerMonitorDPI()
	setNativeAppIdentity(appName)
	// Manual DevTools access only when explicitly enabled. Accidental browser
	// shortcuts are blocked independently, including in diagnostic mode.
	// NestCafe turns this on via SUPERCLI_DEVTOOLS=1 when "Szczegóły
	// diagnostyczne" is saved in webgui-settings.json.
	devtoolsEnv := strings.TrimSpace(strings.ToLower(os.Getenv("SUPERCLI_DEVTOOLS")))
	devtools := devtoolsEnv == "1" || devtoolsEnv == "true" || devtoolsEnv == "yes" || devtoolsEnv == "on"
	// No black or white frame before the page: the window and WebView2
	// start with the theme's background, and the window stays cloaked (DWM:
	// rendered but not displayed) until the page reports its first frame.
	startCloaked := false
	if r, g, b, ok := parseHexColor(opts.Background); ok {
		glaze.SetDefaultBackground(r, g, b)
		startCloaked = true
	}
	glaze.SetStartCloaked(startCloaked)
	defer glaze.SetStartCloaked(false)
	var w glaze.WebView
	StartupTimingf("window: creating WebView2")
	err := withPortableWebViewProfile(dataDir, func() error {
		var createErr error
		w, createErr = glaze.New(devtools)
		return createErr
	})
	if err != nil {
		return fmt.Errorf("native WebView2 unavailable: %w", err)
	}
	StartupTimingf("window: WebView2 ready")
	if devtools {
		log.Printf("WebView2 DevTools enabled (manual access; browser keyboard shortcuts protected)")
	}
	defer w.Destroy()
	if err := installDesktopShortcutProtection(w, url); err != nil {
		log.Printf("native shortcut filter unavailable (document-start fallback retained): %v", err)
	}

	w.SetTitle(appName)
	badge, badgeErr := newNativeTaskbarBadge(uintptr(w.Window()))
	if badgeErr != nil {
		log.Printf("native taskbar badge unavailable: %v", badgeErr)
	}
	if badge != nil {
		defer badge.Close()
		defer registerNativeCompletion(badge.Completed)()
		log.Printf("native taskbar badge ready")
	}
	// WebView2 does not consistently expose the web Badging API. Use the native
	// taskbar overlay when available and retain the title counter only as a
	// fallback for Windows editions/configurations that suppress overlays.
	_ = w.Bind("supercliSetBadge", func(count int) {
		if badge != nil {
			badge.Set(count)
			w.SetTitle(appName)
			return
		}
		if count > 0 {
			w.SetTitle(fmt.Sprintf("(%d) %s", count, appName))
			return
		}
		w.SetTitle(appName)
	})
	if err := w.Bind("supercliSaveFile", func(filename, encoded string) (nativeSaveResult, error) {
		if len(encoded) > 64<<20 {
			return nativeSaveResult{}, fmt.Errorf("file is too large to save")
		}
		data, err := base64.StdEncoding.DecodeString(encoded)
		if err != nil {
			return nativeSaveResult{}, fmt.Errorf("decode file: %w", err)
		}
		name := filepath.Base(strings.TrimSpace(filename))
		if name == "" || name == "." {
			name = "document"
		}
		extension := strings.TrimPrefix(strings.ToLower(filepath.Ext(name)), ".")
		filters := []glaze.FileFilter{{Name: "Wszystkie pliki", Extensions: []string{"*"}}}
		if extension != "" {
			filters = []glaze.FileFilter{{Name: "Dokument " + strings.ToUpper(extension), Extensions: []string{extension}}}
		}
		path, err := w.SaveFile(glaze.FileDialogOptions{
			Title:    "Zapisz dokument — " + appName,
			Filename: name,
			Filters:  filters,
		})
		if err != nil {
			return nativeSaveResult{}, err
		}
		if path == "" {
			return nativeSaveResult{Saved: false}, nil
		}
		if filepath.Ext(path) == "" && extension != "" {
			path += "." + extension
		}
		if err := os.WriteFile(path, data, 0o600); err != nil {
			return nativeSaveResult{}, fmt.Errorf("save file: %w", err)
		}
		return nativeSaveResult{Saved: true, Path: path}, nil
	}); err != nil {
		log.Printf("native file save unavailable: %v", err)
	}
	memoryPolicy := newNativeMemoryPolicy(w)
	hwnd := uintptr(w.Window())
	background := &backgroundRunner{
		hasActiveWork:  opts.HasActiveWork,
		needsAttention: opts.NeedsAttention,
		hide: func() {
			w.Dispatch(func() {
				_, _, _ = showWindowW.Call(hwnd, swHide)
				memoryPolicy.onSize(1)
			})
		},
		show: func() {
			w.Dispatch(func() {
				_, _, _ = showWindowW.Call(hwnd, swShow)
				// Restoring a maximized window would shrink it; only undo minimize.
				if minimized, _, _ := isIconicW.Call(hwnd); minimized != 0 {
					_, _, _ = showWindowW.Call(hwnd, swRestore)
				}
				_, _, _ = setForegroundW.Call(hwnd)
				memoryPolicy.onSize(0)
			})
		},
		quit:     w.Terminate,
		interval: time.Second,
		// A hidden page may have its timers throttled to about one per minute,
		// so wait long enough for a queued follow-up message to start.
		idleGrace: 90 * time.Second,
	}
	stopShowListener := listenForShowRequests(opts.ShowEvent, background.leave)
	defer stopShowListener()
	closeCallback, closeErr := installNativeCloseConfirmation(w.Window(), dataDir, appName, opts.HasActiveWork, background.enter, memoryPolicy.onSize)
	if closeErr != nil {
		log.Printf("native close confirmation unavailable: %v", closeErr)
	}
	setNativeWindowIcon(w.Window(), iconPath)
	width, height := nativeWindowSize()
	maxWidth, maxHeight := nativeWindowMaximum()
	windowState := loadWindowState(dataDir, width, height, maxWidth, maxHeight)
	w.SetSize(windowState.Width, windowState.Height, glaze.HintNone)
	// The web UI switches to an overlay drawer well before this minimum, so a
	// compact laptop screen keeps a useful conversation area instead of a
	// permanently docked inspector consuming half of the client width.
	w.SetSize(720, 520, glaze.HintMin)
	if startCloaked {
		var revealOnce sync.Once
		reveal := func(reason string) {
			revealOnce.Do(func() {
				w.Dispatch(func() {
					if err := glaze.SetWindowCloaked(hwnd, false); err != nil {
						log.Printf("window uncloak: %v", err)
					}
					StartupTimingf("window: shown (" + reason + ")")
				})
			})
		}
		_ = w.Bind("supercliWindowReady", func() { reveal("first frame") })
		// Never leave the window invisible: show it anyway after 3 s.
		time.AfterFunc(3*time.Second, func() { reveal("timeout") })
	}
	w.Navigate(url)
	StartupTimingf("window: navigate")
	if windowState.Maximized {
		_, _, _ = showWindowW.Call(uintptr(w.Window()), swMaximize)
	}
	w.Run()
	runtime.KeepAlive(closeCallback)
	return nil
}

// glaze v0.0.31 derives WebView2's user-data directory from APPDATA and the
// executable name. Scope that lookup to SuperCLI's adjacent data directory,
// then restore the process environment immediately. This keeps cache, cookies
// and GPU state portable without redirecting unrelated provider/auth lookups
// for the lifetime of the engine.
func withPortableWebViewProfile(dataDir string, open func() error) error {
	if open == nil {
		return fmt.Errorf("native WebView2 opener is nil")
	}
	profileRoot := filepath.Join(dataDir, "browser-profile")
	if err := os.MkdirAll(profileRoot, 0o755); err != nil {
		return fmt.Errorf("create portable WebView2 profile: %w", err)
	}

	nativeWebViewEnvMu.Lock()
	defer nativeWebViewEnvMu.Unlock()
	previous, existed := os.LookupEnv("APPDATA")
	if err := os.Setenv("APPDATA", profileRoot); err != nil {
		return fmt.Errorf("set portable WebView2 profile: %w", err)
	}
	defer func() {
		if existed {
			_ = os.Setenv("APPDATA", previous)
		} else {
			_ = os.Unsetenv("APPDATA")
		}
	}()
	return open()
}

// listenForShowRequests reveals the window whenever another launch signals
// the named event. It returns a function that stops listening.
func listenForShowRequests(name string, show func()) func() {
	if strings.TrimSpace(name) == "" {
		return func() {}
	}
	namePtr, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return func() {}
	}
	event, err := windows.CreateEvent(nil, 0, 0, namePtr)
	if err != nil {
		log.Printf("native show event unavailable: %v", err)
		return func() {}
	}
	var stopped atomic.Bool
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer windows.CloseHandle(event)
		for !stopped.Load() {
			result, waitErr := windows.WaitForSingleObject(event, 500)
			if waitErr != nil {
				return
			}
			if result == windows.WAIT_OBJECT_0 && !stopped.Load() {
				show()
			}
		}
	}()
	return func() {
		stopped.Store(true)
		<-done
	}
}

func installNativeCloseConfirmation(window unsafe.Pointer, dataDir, appName string, hasActiveWork func() bool, toBackground func(), onSize func(uintptr)) (uintptr, error) {
	hwnd := uintptr(window)
	if hwnd == 0 {
		return 0, fmt.Errorf("window handle is empty")
	}
	var previous uintptr
	callback := syscall.NewCallback(func(messageWindow, message, wParam, lParam uintptr) uintptr {
		if message == wmSize && onSize != nil {
			onSize(wParam)
		}
		if message == wmClose {
			if shouldConfirmClose(dataDir, hasActiveWork) {
				text, textErr := windows.UTF16PtrFromString(
					nativeCloseText(dataDir, appName),
				)
				title, titleErr := windows.UTF16PtrFromString(appName)
				if textErr == nil && titleErr == nil {
					result, _, _ := messageBoxW.Call(
						messageWindow,
						uintptr(unsafe.Pointer(text)),
						uintptr(unsafe.Pointer(title)),
						mbYesNoCancel|mbIconWarning,
					)
					switch {
					case result == idYes && toBackground != nil:
						// Keep the page and its streams alive; only the window goes.
						if err := saveNativeWindowSize(messageWindow, dataDir); err != nil {
							log.Printf("native window size save failed: %v", err)
						}
						toBackground()
						return 0
					case result != idNo:
						return 0
					}
				}
			}
			if err := saveNativeWindowSize(messageWindow, dataDir); err != nil {
				log.Printf("native window size save failed: %v", err)
			}
		}
		result, _, _ := callWindowProcW.Call(previous, messageWindow, message, wParam, lParam)
		return result
	})
	previous, _, _ = setWindowLongW.Call(hwnd, ^uintptr(3), callback)
	if previous == 0 {
		return 0, fmt.Errorf("SetWindowLongPtrW failed")
	}
	return callback, nil
}

func nativeWindowSize() (int, int) {
	maxWidth, maxHeight := nativeWindowMaximum()
	width, height := 1440, 900
	if width > maxWidth {
		width = maxWidth
	}
	if height > maxHeight {
		height = maxHeight
	}
	return width, height
}

func nativeWindowMaximum() (int, int) {
	width, height := 1440, 900
	screenWidth, _, _ := getSystemMetricsW.Call(smCXScreen)
	screenHeight, _, _ := getSystemMetricsW.Call(smCYScreen)
	if screenWidth > 0 {
		width = int(screenWidth) - 64
	}
	if screenHeight > 0 {
		height = int(screenHeight) - 96
	}
	if width < 720 {
		width = 720
	}
	if height < 520 {
		height = 520
	}
	return width, height
}

func saveNativeWindowSize(hwnd uintptr, dataDir string) error {
	placement := nativeWindowPlacement{Length: uint32(unsafe.Sizeof(nativeWindowPlacement{}))}
	ok, _, callErr := getWindowPlacement.Call(hwnd, uintptr(unsafe.Pointer(&placement)))
	if ok == 0 {
		return fmt.Errorf("GetWindowPlacement: %v", callErr)
	}
	width := int(placement.NormalPosition.Right - placement.NormalPosition.Left)
	height := int(placement.NormalPosition.Bottom - placement.NormalPosition.Top)
	return saveWindowState(dataDir, width, height, placement.ShowCommand == swMaximize)
}

func enablePerMonitorDPI() {
	// DPI_AWARENESS_CONTEXT_PER_MONITOR_AWARE_V2 is the signed pseudo-handle
	// -4. It makes WebView2 rasterize at the monitor's native scale instead of
	// letting Windows bitmap-stretch a lower-resolution window (visible blur at
	// 125%/150%). Fall back for older Windows builds.
	perMonitorV2 := ^uintptr(3)
	if setDPIContext.Find() == nil {
		if ok, _, _ := setDPIContext.Call(perMonitorV2); ok != 0 {
			return
		}
	}
	if setDPIShcore.Find() == nil {
		const processPerMonitorDPIAware = 2
		if hr, _, _ := setDPIShcore.Call(processPerMonitorDPIAware); int32(hr) >= 0 {
			return
		}
	}
	if setDPIAware.Find() == nil {
		_, _, _ = setDPIAware.Call()
	}
}

func setNativeAppIdentity(appName string) {
	id, err := windows.UTF16PtrFromString(appName + ".Desktop")
	if err == nil {
		_, _, _ = setAppID.Call(uintptr(unsafe.Pointer(id)))
	}
}

func setNativeWindowIcon(window unsafe.Pointer, iconPath string) {
	var icon uintptr
	if strings.TrimSpace(iconPath) != "" {
		if path, err := windows.UTF16PtrFromString(iconPath); err == nil {
			icon, _, _ = loadImageW.Call(0, uintptr(unsafe.Pointer(path)), imageIcon, 0, 0, lrDefaultSize|lrLoadFromFile)
		}
	}
	if icon == 0 {
		instance, _, _ := getModuleW.Call(0)
		icon, _, _ = loadImageW.Call(instance, appIconID, imageIcon, 0, 0, lrDefaultSize|lrShared)
	}
	if icon == 0 {
		return
	}
	_, _, _ = sendMessageW.Call(uintptr(window), wmSetIcon, iconBig, icon)
	_, _, _ = sendMessageW.Call(uintptr(window), wmSetIcon, iconSmall, icon)
	// Explorer's taskbar context menu can use the Win32 class icon instead of
	// WM_GETICON. Set both so the small icon beside "NestCafe.exe" cannot fall
	// back to the engine's former SuperCli icon.
	bigClassIndex := int32(gclpHIcon)
	smallClassIndex := int32(gclpHIconSmall)
	_, _, _ = setClassLongW.Call(uintptr(window), uintptr(bigClassIndex), icon)
	_, _, _ = setClassLongW.Call(uintptr(window), uintptr(smallClassIndex), icon)
}
