//go:build windows

package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	webview2 "github.com/jchv/go-webview2"
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

var (
	user32   = windows.NewLazySystemDLL("user32.dll")
	shell32  = windows.NewLazySystemDLL("shell32.dll")
	kernel32 = windows.NewLazySystemDLL("kernel32.dll")
	dwmapi   = windows.NewLazySystemDLL("dwmapi.dll")

	procOpenClipboard             = user32.NewProc("OpenClipboard")
	procCloseClipboard            = user32.NewProc("CloseClipboard")
	procEmptyClipboard            = user32.NewProc("EmptyClipboard")
	procGetClipboardData          = user32.NewProc("GetClipboardData")
	procSetClipboardData          = user32.NewProc("SetClipboardData")
	procGlobalAlloc               = kernel32.NewProc("GlobalAlloc")
	procGlobalLock                = kernel32.NewProc("GlobalLock")
	procGlobalUnlock              = kernel32.NewProc("GlobalUnlock")
	procGlobalFree                = kernel32.NewProc("GlobalFree")
	procShellExecuteW             = shell32.NewProc("ShellExecuteW")
	procShellNotifyIconW          = shell32.NewProc("Shell_NotifyIconW")
	procGetSystemMetrics          = user32.NewProc("GetSystemMetrics")
	procSetWindowPos              = user32.NewProc("SetWindowPos")
	procShowWindow                = user32.NewProc("ShowWindow")
	procIsIconic                  = user32.NewProc("IsIconic")
	procIsWindow                  = user32.NewProc("IsWindow")
	procIsWindowVisible           = user32.NewProc("IsWindowVisible")
	procSetForegroundWindow       = user32.NewProc("SetForegroundWindow")
	procGetForegroundWindow       = user32.NewProc("GetForegroundWindow")
	procBringWindowToTop          = user32.NewProc("BringWindowToTop")
	procGetWindowTextW            = user32.NewProc("GetWindowTextW")
	procGetClassNameW             = user32.NewProc("GetClassNameW")
	procGetWindowThreadProcessId  = user32.NewProc("GetWindowThreadProcessId")
	procAttachThreadInput         = user32.NewProc("AttachThreadInput")
	procGetCurrentThreadId        = kernel32.NewProc("GetCurrentThreadId")
	procFindWindowW               = user32.NewProc("FindWindowW")
	procSendMessageW              = user32.NewProc("SendMessageW")
	procPostMessageW              = user32.NewProc("PostMessageW")
	procLoadImageW                = user32.NewProc("LoadImageW")
	procDestroyIcon               = user32.NewProc("DestroyIcon")
	procGetModuleHandleW          = kernel32.NewProc("GetModuleHandleW")
	procCreateWindowExW           = user32.NewProc("CreateWindowExW")
	procRegisterClassExW          = user32.NewProc("RegisterClassExW")
	procDefWindowProcW            = user32.NewProc("DefWindowProcW")
	procDestroyWindow             = user32.NewProc("DestroyWindow")
	procPostQuitMessage           = user32.NewProc("PostQuitMessage")
	procCreatePopupMenu           = user32.NewProc("CreatePopupMenu")
	procAppendMenuW               = user32.NewProc("AppendMenuW")
	procTrackPopupMenu            = user32.NewProc("TrackPopupMenu")
	procDestroyMenu               = user32.NewProc("DestroyMenu")
	procGetCursorPos              = user32.NewProc("GetCursorPos")
	procSetWindowLongPtrW         = user32.NewProc("SetWindowLongPtrW")
	procCallWindowProcW           = user32.NewProc("CallWindowProcW")
	procGetMessageW               = user32.NewProc("GetMessageW")
	procTranslateMessage          = user32.NewProc("TranslateMessage")
	procDispatchMessageW          = user32.NewProc("DispatchMessageW")
	procRegisterHotKey            = user32.NewProc("RegisterHotKey")
	procUnregisterHotKey          = user32.NewProc("UnregisterHotKey")
	procSetWinEventHook           = user32.NewProc("SetWinEventHook")
	procUnhookWinEvent            = user32.NewProc("UnhookWinEvent")
	procSendInput                 = user32.NewProc("SendInput")
	procGetAsyncKeyState          = user32.NewProc("GetAsyncKeyState")
	procMessageBeep               = user32.NewProc("MessageBeep")
	procDwmSetWindowAttribute     = dwmapi.NewProc("DwmSetWindowAttribute")
	procCreateMutexW              = kernel32.NewProc("CreateMutexW")
)

const (
	cfUnicodeText = 13
	cfHDrop       = 15

	gmemMoveable = 0x0002
	gmemZeroinit = 0x0040

	smCXScreen = 0
	smCYScreen = 1

	swHide    = 0
	swShow    = 5
	swRestore = 9

	hwndTopmost   = ^uintptr(0) // -1
	hwndNoTopmost = ^uintptr(1) // -2

	swpNoSize     = 0x0001
	swpNoMove     = 0x0002
	swpNoZOrder   = 0x0004
	swpNoActivate = 0x0010
	swpShowWindow = 0x0040

	wmClose        = 0x0010
	wmSetIcon      = 0x0080
	wmCommand      = 0x0111
	wmHotkey       = 0x0312
	wmLButtonUp    = 0x0202
	wmLButtonDbl   = 0x0203
	wmRButtonUp    = 0x0205
	wmApp          = 0x8000
	wmTrayCallback = wmApp + 1
	wmUpdateHotkey = wmApp + 10
	wmBringToFront = wmApp + 77
	wmGracefulExit = wmApp + 78

	iconSmall      = 0
	iconBig        = 1
	imageIcon      = 1
	lrLoadFromFile = 0x00000010

	nimAdd    = 0x00000000
	nimModify = 0x00000001
	nimDelete = 0x00000002

	nifMessage = 0x00000001
	nifIcon    = 0x00000002
	nifTip     = 0x00000004
	nifInfo    = 0x00000010

	niifNone = 0x00000000

	mfString    = 0x00000000
	mfSeparator = 0x00000800
	mfChecked   = 0x00000008

	tpmLeftAlign   = 0x0000
	tpmBottomAlign = 0x0020
	tpmReturnCmd   = 0x0100

	gwlpWndProc = ^uintptr(3) // -4

	modAlt      = 0x0001
	modControl  = 0x0002
	modShift    = 0x0004
	modNoRepeat = 0x4000

	hotkeyID = 1

	eventSystemForeground = 0x0003
	wineventOutOfContext  = 0x0000
	wineventSkipOwnProc   = 0x0002

	inputKeyboard   = 1
	keyeventfKeyUp  = 0x0002
	vkReturn        = 0x0D
	vkShift         = 0x10
	vkControl       = 0x11
	vkMenu          = 0x12 // Alt
	vkEscape        = 0x1B
	vkSpace         = 0x20
	vkLWin          = 0x5B
	vkRWin          = 0x5C
	vkKeyV          = 0x56

	cmdOpen       = 1001
	cmdOpenFolder = 1002
	cmdAutostart  = 1003
	cmdExit       = 1004
)

type notifyIconDataW struct {
	cbSize           uint32
	hWnd             uintptr
	uID              uint32
	uFlags           uint32
	uCallbackMessage uint32
	hIcon            uintptr
	szTip            [128]uint16
	dwState          uint32
	dwStateMask      uint32
	szInfo           [256]uint16
	uVersion         uint32
	szInfoTitle      [64]uint16
	dwInfoFlags      uint32
	guidItem         windows.GUID
	hBalloonIcon     uintptr
}

type wndClassExW struct {
	cbSize        uint32
	style         uint32
	lpfnWndProc   uintptr
	cbClsExtra    int32
	cbWndExtra    int32
	hInstance     uintptr
	hIcon         uintptr
	hCursor       uintptr
	hbrBackground uintptr
	lpszMenuName  *uint16
	lpszClassName *uint16
	hIconSm       uintptr
}

type pointStruct struct {
	X int32
	Y int32
}

type msgStruct struct {
	HWnd    uintptr
	Message uint32
	WParam  uintptr
	LParam  uintptr
	Time    uint32
	Pt      pointStruct
}

// Exact Win32 amd64 INPUT structure (40 bytes)
type keybdInput struct {
	WVk         uint16
	WScan       uint16
	DwFlags     uint32
	Time        uint32
	_           uint32
	DwExtraInfo uintptr
}

type winInput struct {
	Type uint32
	_    uint32
	Ki   keybdInput
	_    [8]byte // union padding to 40 bytes (sizeof(MOUSEINPUT) == 32)
}

// Win32 DROPFILES structure (20 bytes)
type dropFiles struct {
	PFiles uint32
	Pt     pointStruct
	FNC    int32
	FWide  int32
}

// Compile-time ABI size assertions for Windows amd64
var (
	_ [40 - unsafe.Sizeof(winInput{})]byte
	_ [unsafe.Sizeof(winInput{}) - 40]byte
	_ [20 - unsafe.Sizeof(dropFiles{})]byte
	_ [unsafe.Sizeof(dropFiles{}) - 20]byte
)

var (
	singleMutex     windows.Handle
	globalApp       *App
	mainHwnd        uintptr
	trayHwnd        uintptr
	origMainWndProc uintptr
	allowClose      int32
	trayIconHandle  uintptr
	iconBigHandle   uintptr
	iconSmallHandle uintptr
	ownPID          = uint32(os.Getpid())

	targetMu   sync.RWMutex
	lastTarget TargetWindowInfo

	activeHotkeyMu sync.Mutex
	activeHotkey   = "Alt+Q"
)

func platformName() string {
	return "windows"
}

func platformDataDir() string {
	appData := os.Getenv("APPDATA")
	if appData == "" {
		home, _ := os.UserHomeDir()
		appData = filepath.Join(home, "AppData", "Roaming")
	}
	return filepath.Join(appData, "QuickSend")
}

func getProcessFullPath(pid uint32) string {
	if pid == 0 {
		return ""
	}
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return ""
	}
	defer windows.CloseHandle(h)
	var buf [512]uint16
	size := uint32(len(buf))
	if err := windows.QueryFullProcessImageName(h, 0, &buf[0], &size); err != nil {
		return ""
	}
	return windows.UTF16ToString(buf[:size])
}

func platformAcquireSingleInstance() bool {
	name, _ := windows.UTF16PtrFromString("Local\\QuickSend_SingleInstance_v1")
	h, _, err := procCreateMutexW.Call(0, 0, uintptr(unsafe.Pointer(name)))
	if h == 0 {
		return true
	}
	if err == windows.ERROR_ALREADY_EXISTS {
		titlePtr, _ := windows.UTF16PtrFromString(AppTitle)
		hwnd, _, _ := procFindWindowW.Call(0, uintptr(unsafe.Pointer(titlePtr)))
		if hwnd != 0 {
			oldPID := getWindowPID(hwnd)
			oldPath := getProcessFullPath(oldPID)
			curPath, _ := os.Executable()
			curAbs, _ := filepath.Abs(curPath)
			oldAbs, _ := filepath.Abs(oldPath)

			// If user launched a DIFFERENT QuickSend.exe (e.g. freshly downloaded update),
			// seamlessly close the old instance and take over without forcing manual exit!
			if oldPID != 0 && oldPID != ownPID && oldAbs != "" && curAbs != "" && !strings.EqualFold(oldAbs, curAbs) {
				_ = windows.CloseHandle(windows.Handle(h))
				procPostMessageW.Call(hwnd, wmGracefulExit, 0, 0)
				time.Sleep(350 * time.Millisecond)
				if ph, oerr := windows.OpenProcess(windows.PROCESS_TERMINATE|windows.SYNCHRONIZE, false, oldPID); oerr == nil {
					_ = windows.TerminateProcess(ph, 0)
					_, _ = windows.WaitForSingleObject(ph, 1500)
					_ = windows.CloseHandle(ph)
				}
				time.Sleep(150 * time.Millisecond)
				h2, _, _ := procCreateMutexW.Call(0, 0, uintptr(unsafe.Pointer(name)))
				if h2 != 0 {
					singleMutex = windows.Handle(h2)
				}
				return true
			}

			// Same executable -> just bring running tray window to front
			procShowWindow.Call(hwnd, swRestore)
			procShowWindow.Call(hwnd, swShow)
			procSetForegroundWindow.Call(hwnd)
		}
		_ = windows.CloseHandle(windows.Handle(h))
		return false
	}
	singleMutex = windows.Handle(h)
	return true
}

func platformVerifyUpdateBinary(hdr []byte) bool {
	return len(hdr) >= 2 && hdr[0] == 'M' && hdr[1] == 'Z'
}

func platformLaunchUpdaterScript(exePath, newPath string) error {
	batPath := filepath.Join(os.TempDir(), fmt.Sprintf("quicksend_update_%d.cmd", os.Getpid()))
	script := fmt.Sprintf(
		"@echo off\r\n"+
			"chcp 65001 >nul\r\n"+
			"setlocal\r\n"+
			"set \"SRC=%s\"\r\n"+
			"set \"DST=%s\"\r\n"+
			"for /L %%%%i in (1,1,20) do (\r\n"+
			"  timeout /t 1 /nobreak >nul\r\n"+
			"  move /Y \"%%SRC%%\" \"%%DST%%\" >nul 2>&1\r\n"+
			"  if not errorlevel 1 goto launched\r\n"+
			")\r\n"+
			":launched\r\n"+
			"start \"\" \"%%DST%%\"\r\n"+
			"(goto) 2>nul & del \"%%~f0\"\r\n",
		newPath, exePath,
	)
	if err := os.WriteFile(batPath, []byte(script), 0o644); err != nil {
		return fmt.Errorf("не удалось подготовить скрипт обновления: %w", err)
	}
	cmd := exec.Command("cmd.exe", "/C", batPath)
	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: 0x08000000, // CREATE_NO_WINDOW
	}
	return cmd.Start()
}

func platformGracefulExit() {
	atomic.StoreInt32(&allowClose, 1)
	uninstallKeyboardHook()
	removeTrayIcon()
	if mainHwnd != 0 {
		procPostMessageW.Call(mainHwnd, wmClose, 0, 0)
	}
	if trayHwnd != 0 {
		procPostMessageW.Call(trayHwnd, 0x0012 /* WM_QUIT */, 0, 0)
	}
}

func platformOpenURL(u string) error {
	verb, _ := windows.UTF16PtrFromString("open")
	target, _ := windows.UTF16PtrFromString(u)
	r, _, _ := procShellExecuteW.Call(0, uintptr(unsafe.Pointer(verb)), uintptr(unsafe.Pointer(target)), 0, 0, swShow)
	if r <= 32 {
		return windows.ERROR_FILE_NOT_FOUND
	}
	return nil
}

func platformOpenFolder(dir string) error {
	verb, _ := windows.UTF16PtrFromString("explore")
	target, _ := windows.UTF16PtrFromString(dir)
	r, _, _ := procShellExecuteW.Call(0, uintptr(unsafe.Pointer(verb)), uintptr(unsafe.Pointer(target)), 0, 0, swShow)
	if r <= 32 {
		return platformOpenURL(dir)
	}
	return nil
}

func platformSetAutostart(enabled bool) error {
	exePath, err := os.Executable()
	if err != nil {
		return err
	}
	key, _, err := registry.CreateKey(registry.CURRENT_USER, `Software\Microsoft\Windows\CurrentVersion\Run`, registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer key.Close()
	if enabled {
		return key.SetStringValue("QuickSend", `"`+exePath+`"`)
	}
	_ = key.DeleteValue("QuickSend")
	return nil
}

func getWindowTitle(hwnd uintptr) string {
	var buf [512]uint16
	n, _, _ := procGetWindowTextW.Call(hwnd, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
	if n == 0 {
		return ""
	}
	return strings.TrimSpace(windows.UTF16ToString(buf[:n]))
}

func getWindowClass(hwnd uintptr) string {
	var buf [256]uint16
	n, _, _ := procGetClassNameW.Call(hwnd, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
	if n == 0 {
		return ""
	}
	return windows.UTF16ToString(buf[:n])
}

func getWindowPID(hwnd uintptr) uint32 {
	var pid uint32
	procGetWindowThreadProcessId.Call(hwnd, uintptr(unsafe.Pointer(&pid)))
	return pid
}

func getProcessName(pid uint32) string {
	if pid == 0 {
		return ""
	}
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return ""
	}
	defer windows.CloseHandle(h)
	var buf [512]uint16
	size := uint32(len(buf))
	if err := windows.QueryFullProcessImageName(h, 0, &buf[0], &size); err != nil {
		return ""
	}
	return filepath.Base(windows.UTF16ToString(buf[:size]))
}

func isIgnoredTargetWindow(hwnd uintptr) bool {
	if hwnd == 0 || hwnd == mainHwnd || hwnd == trayHwnd {
		return true
	}
	pid := getWindowPID(hwnd)
	if pid == 0 || pid == ownPID {
		return true
	}
	cls := getWindowClass(hwnd)
	switch cls {
	case "Shell_TrayWnd", "Shell_SecondaryTrayWnd", "Progman", "WorkerW",
		"NotifyIconOverflowWindow", "TopLevelWindowForOverflowXamlIsland",
		"TaskListThumbnailWnd", "MultitaskingViewFrame", "ForegroundStaging",
		"XamlExplorerHostIslandWindow":
		return true
	}
	title := getWindowTitle(hwnd)
	if title == "" && (cls == "Windows.UI.Core.CoreWindow" || cls == "ApplicationFrameWindow") {
		return true
	}
	return false
}

func formatTargetLabel(proc, title string) string {
	lowProc := strings.ToLower(proc)
	appName := strings.TrimSuffix(proc, filepath.Ext(proc))
	switch {
	case strings.Contains(lowProc, "telegram"):
		appName = "Telegram"
	case lowProc == "max.exe" || strings.Contains(strings.ToLower(title), "max"):
		appName = "MAX"
	case strings.Contains(lowProc, "whatsapp"):
		appName = "WhatsApp"
	case strings.Contains(lowProc, "chrome"):
		appName = "Chrome"
	case strings.Contains(lowProc, "msedge"):
		appName = "Edge"
	case strings.Contains(lowProc, "browser") && strings.Contains(lowProc, "yandex"):
		appName = "Яндекс Браузер"
	case strings.Contains(lowProc, "firefox"):
		appName = "Firefox"
	}
	if title == "" {
		return appName
	}
	shortTitle := title
	if len([]rune(shortTitle)) > 44 {
		r := []rune(shortTitle)
		shortTitle = string(r[:43]) + "…"
	}
	if strings.EqualFold(appName, shortTitle) {
		return appName
	}
	return fmt.Sprintf("%s · %s", appName, shortTitle)
}

func recordTargetWindow(hwnd uintptr) {
	if isIgnoredTargetWindow(hwnd) {
		return
	}
	pid := getWindowPID(hwnd)
	title := getWindowTitle(hwnd)
	proc := getProcessName(pid)
	if proc == "" && title == "" {
		return
	}
	info := TargetWindowInfo{
		HWND:    hwnd,
		PID:     pid,
		Title:   title,
		Process: proc,
		Label:   formatTargetLabel(proc, title),
		Valid:   true,
	}
	targetMu.Lock()
	lastTarget = info
	targetMu.Unlock()
}

func captureForegroundNow() {
	fg, _, _ := procGetForegroundWindow.Call()
	recordTargetWindow(fg)
}

func platformGetTargetInfo() TargetWindowInfo {
	// Also inspect live foreground if user isn't currently focused on QuickSend
	captureForegroundNow()

	targetMu.RLock()
	info := lastTarget
	targetMu.RUnlock()

	if info.HWND == 0 {
		return TargetWindowInfo{Valid: false}
	}
	valid, _, _ := procIsWindow.Call(info.HWND)
	if valid == 0 {
		return TargetWindowInfo{Valid: false}
	}
	// Refresh title in case user switched chats inside the same window
	if freshTitle := getWindowTitle(info.HWND); freshTitle != "" {
		info.Title = freshTitle
		info.Label = formatTargetLabel(info.Process, freshTitle)
	}
	return info
}

func applyWindowThemeAndTopmost(theme string, alwaysOnTop bool) {
	if mainHwnd == 0 {
		return
	}
	var dark uint32
	if theme != "light" {
		dark = 1
	}
	// DWMWA_USE_IMMUTABLE_DARK_MODE = 20 (Win11 & Win10 20H1+), fallback 19
	procDwmSetWindowAttribute.Call(mainHwnd, 20, uintptr(unsafe.Pointer(&dark)), 4)
	procDwmSetWindowAttribute.Call(mainHwnd, 19, uintptr(unsafe.Pointer(&dark)), 4)

	z := hwndNoTopmost
	if alwaysOnTop {
		z = hwndTopmost
	}
	procSetWindowPos.Call(mainHwnd, z, 0, 0, 0, 0, swpNoMove|swpNoSize|swpNoActivate)
}

func platformSyncSnippets(enabled bool, items []SnippetItem) {
	updateSnippetHookCache(enabled, items)
}

func platformApplySettings(s AppSettings) {
	_ = platformSetAutostart(s.Autostart)
	applyWindowThemeAndTopmost(s.Theme, s.AlwaysOnTop)

	activeHotkeyMu.Lock()
	changed := activeHotkey != s.Hotkey
	activeHotkey = s.Hotkey
	activeHotkeyMu.Unlock()

	if changed && trayHwnd != 0 {
		procPostMessageW.Call(trayHwnd, wmUpdateHotkey, 0, 0)
	}
}

func parseHotkeySpec(spec string) (uint32, uint32) {
	switch strings.TrimSpace(spec) {
	case "Alt+S":
		return modAlt | modNoRepeat, 'S'
	case "Alt+W":
		return modAlt | modNoRepeat, 'W'
	case "Ctrl+Shift+Q":
		return modControl | modShift | modNoRepeat, 'Q'
	case "Ctrl+Shift+Space":
		return modControl | modShift | modNoRepeat, vkSpace
	case "F8":
		return modNoRepeat, 0x77 // VK_F8
	case "F9":
		return modNoRepeat, 0x78 // VK_F9
	default: // "Alt+Q"
		return modAlt | modNoRepeat, 'Q'
	}
}

func registerActiveHotkey(hwnd uintptr) {
	procUnregisterHotKey.Call(hwnd, hotkeyID)
	activeHotkeyMu.Lock()
	spec := activeHotkey
	activeHotkeyMu.Unlock()
	mods, vk := parseHotkeySpec(spec)
	procRegisterHotKey.Call(hwnd, hotkeyID, uintptr(mods), uintptr(vk))
}

func loadAppIcons() {
	data, err := embeddedWeb.ReadFile("web/app.ico")
	if err != nil || len(data) == 0 {
		return
	}
	icoPath := filepath.Join(platformDataDir(), "app.ico")
	if st, err := os.Stat(icoPath); err != nil || st.Size() != int64(len(data)) {
		_ = os.WriteFile(icoPath, data, 0o644)
	}
	p, err := windows.UTF16PtrFromString(icoPath)
	if err != nil {
		return
	}
	iconBigHandle, _, _ = procLoadImageW.Call(0, uintptr(unsafe.Pointer(p)), imageIcon, 48, 48, lrLoadFromFile)
	iconSmallHandle, _, _ = procLoadImageW.Call(0, uintptr(unsafe.Pointer(p)), imageIcon, 24, 24, lrLoadFromFile)
	trayIconHandle = iconSmallHandle
	if trayIconHandle == 0 {
		trayIconHandle = iconBigHandle
	}
}

func platformShowWindow() {
	if mainHwnd == 0 {
		return
	}
	captureForegroundNow()
	procShowWindow.Call(mainHwnd, swRestore)
	procShowWindow.Call(mainHwnd, swShow)
	if globalApp != nil {
		globalApp.mu.RLock()
		s := globalApp.settings
		globalApp.mu.RUnlock()
		applyWindowThemeAndTopmost(s.Theme, s.AlwaysOnTop)
	}
	forceForegroundWindow(mainHwnd)
}

func platformHideWindow() {
	if mainHwnd == 0 {
		return
	}
	procShowWindow.Call(mainHwnd, swHide)
}

func forceForegroundWindow(hwnd uintptr) {
	if hwnd == 0 {
		return
	}
	iconic, _, _ := procIsIconic.Call(hwnd)
	if iconic != 0 {
		procShowWindow.Call(hwnd, swRestore)
	}
	fg, _, _ := procGetForegroundWindow.Call()
	if fg == hwnd {
		return
	}
	curThread, _, _ := procGetCurrentThreadId.Call()
	var fgThread uintptr
	if fg != 0 {
		fgThread, _, _ = procGetWindowThreadProcessId.Call(fg, 0)
	}
	targetThread, _, _ := procGetWindowThreadProcessId.Call(hwnd, 0)

	attachedFg := false
	attachedTarget := false
	if fgThread != 0 && fgThread != curThread {
		r, _, _ := procAttachThreadInput.Call(curThread, fgThread, 1)
		attachedFg = r != 0
	}
	if targetThread != 0 && targetThread != curThread && targetThread != fgThread {
		r, _, _ := procAttachThreadInput.Call(curThread, targetThread, 1)
		attachedTarget = r != 0
	}

	procBringWindowToTop.Call(hwnd)
	procSetForegroundWindow.Call(hwnd)

	if attachedTarget {
		procAttachThreadInput.Call(curThread, targetThread, 0)
	}
	if attachedFg {
		procAttachThreadInput.Call(curThread, fgThread, 0)
	}
}

func mainWndProcSubclass(hwnd uintptr, msg uint32, wParam, lParam uintptr) uintptr {
	if msg == wmClose && atomic.LoadInt32(&allowClose) == 0 {
		procShowWindow.Call(hwnd, swHide)
		return 0
	}
	if msg == wmBringToFront {
		platformShowWindow()
		return 0
	}
	if msg == wmGracefulExit {
		platformGracefulExit()
		return 0
	}
	ret, _, _ := procCallWindowProcW.Call(origMainWndProc, hwnd, uintptr(msg), wParam, lParam)
	return ret
}

func showTrayMenu(hwnd uintptr) {
	menu, _, _ := procCreatePopupMenu.Call()
	if menu == 0 {
		return
	}
	defer procDestroyMenu.Call(menu)

	activeHotkeyMu.Lock()
	hk := activeHotkey
	activeHotkeyMu.Unlock()

	autostart := false
	if globalApp != nil {
		globalApp.mu.RLock()
		autostart = globalApp.settings.Autostart
		globalApp.mu.RUnlock()
	}

	sOpen, _ := windows.UTF16PtrFromString("Открыть (" + hk + ")")
	sFolder, _ := windows.UTF16PtrFromString("Папка шаблонов")
	sAuto, _ := windows.UTF16PtrFromString("Автозапуск с Windows")
	sExit, _ := windows.UTF16PtrFromString("Выход")

	procAppendMenuW.Call(menu, mfString, cmdOpen, uintptr(unsafe.Pointer(sOpen)))
	procAppendMenuW.Call(menu, mfString, cmdOpenFolder, uintptr(unsafe.Pointer(sFolder)))
	autoFlags := uintptr(mfString)
	if autostart {
		autoFlags |= mfChecked
	}
	procAppendMenuW.Call(menu, autoFlags, cmdAutostart, uintptr(unsafe.Pointer(sAuto)))
	procAppendMenuW.Call(menu, mfSeparator, 0, 0)
	procAppendMenuW.Call(menu, mfString, cmdExit, uintptr(unsafe.Pointer(sExit)))

	var pt pointStruct
	procGetCursorPos.Call(uintptr(unsafe.Pointer(&pt)))
	procSetForegroundWindow.Call(hwnd)
	cmd, _, _ := procTrackPopupMenu.Call(menu, tpmLeftAlign|tpmBottomAlign|tpmReturnCmd, uintptr(pt.X), uintptr(pt.Y), 0, hwnd, 0)

	switch cmd {
	case cmdOpen:
		platformShowWindow()
	case cmdOpenFolder:
		if globalApp != nil {
			_ = platformOpenFolder(globalApp.templatesDir())
		}
	case cmdAutostart:
		if globalApp != nil {
			globalApp.mu.Lock()
			globalApp.settings.Autostart = !globalApp.settings.Autostart
			next := globalApp.settings.Autostart
			_ = globalApp.saveSettingsLocked()
			globalApp.mu.Unlock()
			_ = platformSetAutostart(next)
		}
	case cmdExit:
		atomic.StoreInt32(&allowClose, 1)
		removeTrayIcon()
		if mainHwnd != 0 {
			procPostMessageW.Call(mainHwnd, wmClose, 0, 0)
		}
		procPostQuitMessage.Call(0)
	}
}

func removeTrayIcon() {
	if trayHwnd == 0 {
		return
	}
	var nid notifyIconDataW
	nid.cbSize = uint32(unsafe.Sizeof(nid))
	nid.hWnd = trayHwnd
	nid.uID = 1
	procShellNotifyIconW.Call(nimDelete, uintptr(unsafe.Pointer(&nid)))
}

func trayWndProc(hwnd uintptr, msg uint32, wParam, lParam uintptr) uintptr {
	switch msg {
	case wmHotkey:
		if wParam == hotkeyID {
			captureForegroundNow()
			vis, _, _ := procIsWindowVisible.Call(mainHwnd)
			fg, _, _ := procGetForegroundWindow.Call()
			if vis != 0 && fg == mainHwnd {
				platformHideWindow()
			} else {
				platformShowWindow()
			}
			return 0
		}
	case wmUpdateHotkey:
		registerActiveHotkey(hwnd)
		return 0
	case wmTrayCallback:
		switch lParam {
		case wmLButtonUp, wmLButtonDbl:
			platformShowWindow()
		case wmRButtonUp:
			showTrayMenu(hwnd)
		}
		return 0
	}
	ret, _, _ := procDefWindowProcW.Call(hwnd, uintptr(msg), wParam, lParam)
	return ret
}

func winEventProc(hHook uintptr, event uint32, hwnd uintptr, idObject, idChild int32, idEventThread, dwmsEventTime uint32) uintptr {
	if event == eventSystemForeground && hwnd != 0 {
		resetSnippetBuffer()
		recordTargetWindow(hwnd)
	}
	return 0
}

func startTrayAndHotkeyThread() {
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()

		hInst, _, _ := procGetModuleHandleW.Call(0)
		className, _ := windows.UTF16PtrFromString("QuickSendTrayClass")
		var wc wndClassExW
		wc.cbSize = uint32(unsafe.Sizeof(wc))
		wc.lpfnWndProc = syscall.NewCallback(trayWndProc)
		wc.hInstance = hInst
		wc.lpszClassName = className
		procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc)))

		hwnd, _, _ := procCreateWindowExW.Call(
			0,
			uintptr(unsafe.Pointer(className)),
			uintptr(unsafe.Pointer(className)),
			0, 0, 0, 0, 0, 0, 0, hInst, 0,
		)
		if hwnd == 0 {
			return
		}
		trayHwnd = hwnd

		// Register system tray icon
		var nid notifyIconDataW
		nid.cbSize = uint32(unsafe.Sizeof(nid))
		nid.hWnd = hwnd
		nid.uID = 1
		nid.uFlags = nifMessage | nifIcon | nifTip
		nid.uCallbackMessage = wmTrayCallback
		nid.hIcon = trayIconHandle
		tip, _ := windows.UTF16FromString("БыстраяОтправка — QuickSend")
		copy(nid.szTip[:], tip)
		procShellNotifyIconW.Call(nimAdd, uintptr(unsafe.Pointer(&nid)))

		// Register global hotkey
		registerActiveHotkey(hwnd)

		// Install system-wide keyboard hook for text replacement (Автозамена)
		installKeyboardHook()

		// Watch foreground window changes (0% CPU, event-driven)
		hookCb := syscall.NewCallback(winEventProc)
		hHook, _, _ := procSetWinEventHook.Call(
			eventSystemForeground,
			eventSystemForeground,
			0,
			hookCb,
			0,
			0,
			wineventOutOfContext|wineventSkipOwnProc,
		)
		defer func() {
			uninstallKeyboardHook()
			if hHook != 0 {
				procUnhookWinEvent.Call(hHook)
			}
			procUnregisterHotKey.Call(hwnd, hotkeyID)
			removeTrayIcon()
			procDestroyWindow.Call(hwnd)
		}()

		var m msgStruct
		for {
			r, _, _ := procGetMessageW.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
			if int32(r) <= 0 {
				break
			}
			procTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
			procDispatchMessageW.Call(uintptr(unsafe.Pointer(&m)))
		}
	}()
}

// ============================================================
// Win32 Clipboard & Keyboard Automation
// ============================================================

func openClipboardWithRetry() bool {
	for i := 0; i < 20; i++ {
		r, _, _ := procOpenClipboard.Call(0)
		if r != 0 {
			return true
		}
		time.Sleep(20 * time.Millisecond)
	}
	return false
}

func winClipboardGetText() (string, bool) {
	if !openClipboardWithRetry() {
		return "", false
	}
	defer procCloseClipboard.Call()
	h, _, _ := procGetClipboardData.Call(cfUnicodeText)
	if h == 0 {
		return "", false
	}
	ptr, _, _ := procGlobalLock.Call(h)
	if ptr == 0 {
		return "", false
	}
	defer procGlobalUnlock.Call(h)
	return windows.UTF16PtrToString((*uint16)(unsafe.Pointer(ptr))), true
}

func winClipboardSetText(text string) error {
	norm := strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\r", "\n")
	norm = strings.ReplaceAll(norm, "\n", "\r\n")
	u16, err := windows.UTF16FromString(norm)
	if err != nil {
		return err
	}
	byteLen := uintptr(len(u16) * 2)

	hMem, _, _ := procGlobalAlloc.Call(gmemMoveable|gmemZeroinit, byteLen)
	if hMem == 0 {
		return errors.New("не удалось выделить память для буфера обмена")
	}
	ptr, _, _ := procGlobalLock.Call(hMem)
	if ptr == 0 {
		procGlobalFree.Call(hMem)
		return errors.New("ошибка блокировки памяти буфера обмена")
	}
	dst := unsafe.Slice((*uint16)(unsafe.Pointer(ptr)), len(u16))
	copy(dst, u16)
	procGlobalUnlock.Call(hMem)

	if !openClipboardWithRetry() {
		procGlobalFree.Call(hMem)
		return errors.New("буфер обмена занят другой программой")
	}
	defer procCloseClipboard.Call()

	procEmptyClipboard.Call()
	r, _, _ := procSetClipboardData.Call(cfUnicodeText, hMem)
	if r == 0 {
		procGlobalFree.Call(hMem)
		return errors.New("не удалось записать текст в буфер обмена")
	}
	return nil
}

func winClipboardSetFiles(paths []string) error {
	if len(paths) == 0 {
		return errors.New("пустой список файлов")
	}
	var utf16Payload []uint16
	for _, p := range paths {
		abs, err := filepath.Abs(p)
		if err != nil {
			abs = p
		}
		u, err := windows.UTF16FromString(abs) // includes single trailing null
		if err != nil {
			return err
		}
		utf16Payload = append(utf16Payload, u...)
	}
	// Double-null terminator required by CF_HDROP
	utf16Payload = append(utf16Payload, 0)

	headerSize := unsafe.Sizeof(dropFiles{}) // 20 bytes
	totalBytes := headerSize + uintptr(len(utf16Payload)*2)

	hMem, _, _ := procGlobalAlloc.Call(gmemMoveable|gmemZeroinit, totalBytes)
	if hMem == 0 {
		return errors.New("не удалось выделить память для файлов")
	}
	ptr, _, _ := procGlobalLock.Call(hMem)
	if ptr == 0 {
		procGlobalFree.Call(hMem)
		return errors.New("ошибка блокировки памяти файлов")
	}

	df := (*dropFiles)(unsafe.Pointer(ptr))
	df.PFiles = uint32(headerSize)
	df.FWide = 1

	dst := unsafe.Slice((*uint16)(unsafe.Add(unsafe.Pointer(ptr), headerSize)), len(utf16Payload))
	copy(dst, utf16Payload)
	procGlobalUnlock.Call(hMem)

	if !openClipboardWithRetry() {
		procGlobalFree.Call(hMem)
		return errors.New("буфер обмена занят другой программой")
	}
	defer procCloseClipboard.Call()

	procEmptyClipboard.Call()
	r, _, _ := procSetClipboardData.Call(cfHDrop, hMem)
	if r == 0 {
		procGlobalFree.Call(hMem)
		return errors.New("не удалось поместить файлы в буфер обмена")
	}
	return nil
}

func sendKeyInputs(inputs []winInput) {
	if len(inputs) == 0 {
		return
	}
	procSendInput.Call(
		uintptr(len(inputs)),
		uintptr(unsafe.Pointer(&inputs[0])),
		unsafe.Sizeof(winInput{}),
	)
}

func releaseModifiers() {
	keys := []uint16{vkMenu, vkShift, vkControl, vkLWin, vkRWin}
	var ups []winInput
	for _, vk := range keys {
		state, _, _ := procGetAsyncKeyState.Call(uintptr(vk))
		if state&0x8000 != 0 {
			ups = append(ups, winInput{
				Type: inputKeyboard,
				Ki:   keybdInput{WVk: vk, DwFlags: keyeventfKeyUp},
			})
		}
	}
	if len(ups) > 0 {
		sendKeyInputs(ups)
		time.Sleep(40 * time.Millisecond)
	}
}

func sendCtrlV() {
	inputs := []winInput{
		{Type: inputKeyboard, Ki: keybdInput{WVk: vkControl}},
		{Type: inputKeyboard, Ki: keybdInput{WVk: vkKeyV}},
		{Type: inputKeyboard, Ki: keybdInput{WVk: vkKeyV, DwFlags: keyeventfKeyUp}},
		{Type: inputKeyboard, Ki: keybdInput{WVk: vkControl, DwFlags: keyeventfKeyUp}},
	}
	sendKeyInputs(inputs)
}

func sendEnterKey(ctrlEnter bool) {
	if ctrlEnter {
		inputs := []winInput{
			{Type: inputKeyboard, Ki: keybdInput{WVk: vkControl}},
			{Type: inputKeyboard, Ki: keybdInput{WVk: vkReturn}},
			{Type: inputKeyboard, Ki: keybdInput{WVk: vkReturn, DwFlags: keyeventfKeyUp}},
			{Type: inputKeyboard, Ki: keybdInput{WVk: vkControl, DwFlags: keyeventfKeyUp}},
		}
		sendKeyInputs(inputs)
		return
	}
	inputs := []winInput{
		{Type: inputKeyboard, Ki: keybdInput{WVk: vkReturn}},
		{Type: inputKeyboard, Ki: keybdInput{WVk: vkReturn, DwFlags: keyeventfKeyUp}},
	}
	sendKeyInputs(inputs)
}

func isEscPressed() bool {
	state, _, _ := procGetAsyncKeyState.Call(vkEscape)
	return state&0x8000 != 0
}

func showTrayNotification(title, body string) {
	if trayHwnd == 0 {
		return
	}
	var nid notifyIconDataW
	nid.cbSize = uint32(unsafe.Sizeof(nid))
	nid.hWnd = trayHwnd
	nid.uID = 1
	nid.uFlags = nifInfo
	nid.dwInfoFlags = niifNone

	if t16, err := windows.UTF16FromString(title); err == nil {
		if len(t16) > len(nid.szInfoTitle) {
			t16 = append(t16[:len(nid.szInfoTitle)-1], 0)
		}
		copy(nid.szInfoTitle[:], t16)
	}
	if b16, err := windows.UTF16FromString(body); err == nil {
		if len(b16) > len(nid.szInfo) {
			b16 = append(b16[:len(nid.szInfo)-1], 0)
		}
		copy(nid.szInfo[:], b16)
	}
	procShellNotifyIconW.Call(nimModify, uintptr(unsafe.Pointer(&nid)))
}

type sendTimings struct {
	focusWait           time.Duration
	afterTextOnlyPaste  time.Duration
	afterTextOnlySend   time.Duration
	afterMediaOnlyPaste time.Duration
	afterMediaCapPaste  time.Duration
	videoExtraBase      time.Duration
	videoExtraPerMB     time.Duration
	videoExtraCap       time.Duration
	extraPerFile        time.Duration
	afterCaptionPaste   time.Duration
	afterMediaSend      time.Duration
	afterVideoSend      time.Duration
}

func getSendTimings(speed string) sendTimings {
	switch speed {
	case "safe":
		return sendTimings{
			focusWait:           320 * time.Millisecond,
			afterTextOnlyPaste:  240 * time.Millisecond,
			afterTextOnlySend:   360 * time.Millisecond,
			afterMediaOnlyPaste: 820 * time.Millisecond,
			afterMediaCapPaste:  980 * time.Millisecond,
			videoExtraBase:      2400 * time.Millisecond,
			videoExtraPerMB:     110 * time.Millisecond,
			videoExtraCap:       5000 * time.Millisecond,
			extraPerFile:        320 * time.Millisecond,
			afterCaptionPaste:   380 * time.Millisecond,
			afterMediaSend:      700 * time.Millisecond,
			afterVideoSend:      1500 * time.Millisecond,
		}
	case "standard":
		return sendTimings{
			focusWait:           220 * time.Millisecond,
			afterTextOnlyPaste:  160 * time.Millisecond,
			afterTextOnlySend:   220 * time.Millisecond,
			afterMediaOnlyPaste: 520 * time.Millisecond,
			afterMediaCapPaste:  640 * time.Millisecond,
			videoExtraBase:      1800 * time.Millisecond,
			videoExtraPerMB:     90 * time.Millisecond,
			videoExtraCap:       4000 * time.Millisecond,
			extraPerFile:        220 * time.Millisecond,
			afterCaptionPaste:   240 * time.Millisecond,
			afterMediaSend:      450 * time.Millisecond,
			afterVideoSend:      1200 * time.Millisecond,
		}
	default: // "fast" — smart adaptive speed (default)
		return sendTimings{
			focusWait:           160 * time.Millisecond,
			afterTextOnlyPaste:  110 * time.Millisecond,
			afterTextOnlySend:   140 * time.Millisecond,
			afterMediaOnlyPaste: 360 * time.Millisecond,
			afterMediaCapPaste:  430 * time.Millisecond,
			videoExtraBase:      1400 * time.Millisecond,
			videoExtraPerMB:     80 * time.Millisecond,
			videoExtraCap:       3500 * time.Millisecond,
			extraPerFile:        150 * time.Millisecond,
			afterCaptionPaste:   160 * time.Millisecond,
			afterMediaSend:      300 * time.Millisecond,
			afterVideoSend:      950 * time.Millisecond,
		}
	}
}

func computeVideoOrLargeFileExtra(files []string, t sendTimings) (bool, time.Duration) {
	hasVideo := false
	var totalBytes int64
	for _, fp := range files {
		if fileKind(fp) == "video" {
			hasVideo = true
		}
		if st, err := os.Stat(fp); err == nil {
			totalBytes += st.Size()
		}
	}
	totalMB := totalBytes / (1024 * 1024)
	if !hasVideo && totalMB < 4 {
		return false, 0
	}
	extra := t.videoExtraBase + time.Duration(totalMB)*t.videoExtraPerMB
	if extra > t.videoExtraCap {
		extra = t.videoExtraCap
	}
	return true, extra
}

func platformRunSend(
	target TargetWindowInfo,
	steps []SendStepPayload,
	settings AppSettings,
	onProgress func(idx int, title string),
	isCancelled func() bool,
) (int, error) {
	if target.HWND == 0 {
		return 0, errors.New("окно мессенджера не найдено")
	}

	prevClip, hadClip := winClipboardGetText()
	defer func() {
		if hadClip {
			time.Sleep(100 * time.Millisecond)
			_ = winClipboardSetText(prevClip)
		}
	}()

	timings := getSendTimings(settings.Speed)
	useCtrlEnter := settings.SendKey == "ctrl_enter"

	checkSafety := func(sent int) error {
		if isCancelled() || isEscPressed() {
			return fmt.Errorf("остановлено по Esc (ушло %d из %d)", sent, len(steps))
		}
		fg, _, _ := procGetForegroundWindow.Call()
		if fg == 0 {
			return fmt.Errorf("остановлено: окно потеряло фокус (ушло %d из %d)", sent, len(steps))
		}
		fgPID := getWindowPID(fg)
		if fgPID != target.PID {
			return fmt.Errorf("остановлено: переключилось окно (ушло %d из %d)", sent, len(steps))
		}
		return nil
	}

	safeSleep := func(d time.Duration, sent int) error {
		deadline := time.Now().Add(d)
		for time.Now().Before(deadline) {
			if err := checkSafety(sent); err != nil {
				return err
			}
			rem := time.Until(deadline)
			if rem > 20*time.Millisecond {
				rem = 20 * time.Millisecond
			}
			time.Sleep(rem)
		}
		return checkSafety(sent)
	}

	// Hide QuickSend and return focus to messenger
	platformHideWindow()
	time.Sleep(70 * time.Millisecond)
	forceForegroundWindow(target.HWND)
	releaseModifiers()

	if err := safeSleep(timings.focusWait, 0); err != nil {
		return 0, err
	}

	// Automatically focus the chat's message input box even if user didn't click inside it
	ensureChatInputFocused(target.HWND, target, true)
	if err := checkSafety(0); err != nil {
		return 0, err
	}

	sent := 0
	prevHadFiles := false
	for i, step := range steps {
		onProgress(i+1, step.Title)
		if err := checkSafety(sent); err != nil {
			return sent, err
		}
		// Only re-verify focus after media steps (text-only steps keep cursor in input box)
		if i > 0 && prevHadFiles {
			ensureChatInputFocused(target.HWND, target, false)
			if err := checkSafety(sent); err != nil {
				return sent, err
			}
		}

		hasFiles := len(step.Files) > 0
		hasText := strings.TrimSpace(step.Text) != ""

		// Case 1: Text-only message (ultra-fast path)
		if !hasFiles {
			if !hasText {
				continue
			}
			if err := winClipboardSetText(step.Text); err != nil {
				return sent, fmt.Errorf("ошибка буфера на «%s»: %w", step.Title, err)
			}
			if err := safeSleep(40*time.Millisecond, sent); err != nil {
				return sent, err
			}
			sendCtrlV()
			if err := safeSleep(timings.afterTextOnlyPaste, sent); err != nil {
				return sent, err
			}
			sendEnterKey(useCtrlEnter)
			sent++
			prevHadFiles = false
			if i < len(steps)-1 {
				if err := safeSleep(timings.afterTextOnlySend, sent); err != nil {
					return sent, err
				}
			}
			continue
		}

		// Case 2 & 3: Media/files only OR media/files + caption (with automatic extra wait for videos / large files)
		isHeavyMedia, heavyExtra := computeVideoOrLargeFileExtra(step.Files, timings)
		mediaWaitBase := timings.afterMediaOnlyPaste
		if hasText {
			mediaWaitBase = timings.afterMediaCapPaste
		}

		if settings.PasteOneByOne && len(step.Files) > 1 {
			for _, fp := range step.Files {
				_, perFileExtra := computeVideoOrLargeFileExtra([]string{fp}, timings)
				if err := winClipboardSetFiles([]string{fp}); err != nil {
					return sent, fmt.Errorf("ошибка файла в «%s»: %w", step.Title, err)
				}
				if err := safeSleep(75*time.Millisecond, sent); err != nil {
					return sent, err
				}
				sendCtrlV()
				if err := safeSleep(mediaWaitBase+perFileExtra, sent); err != nil {
					return sent, err
				}
			}
		} else {
			if err := winClipboardSetFiles(step.Files); err != nil {
				return sent, fmt.Errorf("ошибка файлов в «%s»: %w", step.Title, err)
			}
			if err := safeSleep(75*time.Millisecond, sent); err != nil {
				return sent, err
			}
			sendCtrlV()
			waitMedia := mediaWaitBase + heavyExtra
			if len(step.Files) > 1 {
				waitMedia += time.Duration(len(step.Files)-1) * timings.extraPerFile
			}
			if err := safeSleep(waitMedia, sent); err != nil {
				return sent, err
			}
		}

		if hasText {
			if err := winClipboardSetText(step.Text); err != nil {
				return sent, fmt.Errorf("ошибка подписи в «%s»: %w", step.Title, err)
			}
			if err := safeSleep(60*time.Millisecond, sent); err != nil {
				return sent, err
			}
			sendCtrlV()
			capWait := timings.afterCaptionPaste
			if isHeavyMedia {
				capWait += 140 * time.Millisecond
			}
			if err := safeSleep(capWait, sent); err != nil {
				return sent, err
			}
		}

		sendEnterKey(useCtrlEnter)
		sent++
		prevHadFiles = true
		if i < len(steps)-1 {
			postWait := timings.afterMediaSend
			if isHeavyMedia {
				postWait = timings.afterVideoSend
			}
			if err := safeSleep(postWait, sent); err != nil {
				return sent, err
			}
		}
	}

	procMessageBeep.Call(0)
	showTrayNotification(
		"Готово · БыстраяОтправка",
		fmt.Sprintf("Отправлено %d сообщ. → %s", sent, target.Label),
	)
	return sent, nil
}

func platformRunUI(app *App, url string) {
	runtime.LockOSThread()
	globalApp = app

	app.mu.RLock()
	initSettings := app.settings
	app.mu.RUnlock()

	activeHotkeyMu.Lock()
	activeHotkey = initSettings.Hotkey
	activeHotkeyMu.Unlock()

	if initSettings.Autostart {
		_ = platformSetAutostart(true)
	}

	loadAppIcons()
	startTrayAndHotkeyThread()

	dataPath := filepath.Join(app.dataDir, "webview2")
	_ = os.MkdirAll(dataPath, 0o755)

	w := webview2.NewWithOptions(webview2.WebViewOptions{
		Debug:     false,
		AutoFocus: true,
		DataPath:  dataPath,
		WindowOptions: webview2.WindowOptions{
			Title:  AppTitle,
			Width:  490,
			Height: 710,
			IconId: 1,
			Center: true,
		},
	})
	if w == nil {
		// Fallback if WebView2 runtime is missing
		_ = platformOpenURL(url)
		select {}
	}
	defer w.Destroy()

	mainHwnd = uintptr(w.Window())
	if mainHwnd != 0 {
		if iconBigHandle != 0 {
			procSendMessageW.Call(mainHwnd, wmSetIcon, iconBig, iconBigHandle)
		}
		if iconSmallHandle != 0 {
			procSendMessageW.Call(mainHwnd, wmSetIcon, iconSmall, iconSmallHandle)
		}
		// Subclass to hide to tray on close
		cb := syscall.NewCallback(mainWndProcSubclass)
		origMainWndProc, _, _ = procSetWindowLongPtrW.Call(mainHwnd, gwlpWndProc, cb)
		applyWindowThemeAndTopmost(initSettings.Theme, initSettings.AlwaysOnTop)
	}

	w.SetSize(490, 710, webview2.HintNone)
	w.SetSize(420, 560, webview2.HintMin)
	w.Navigate(url)
	w.Run()

	removeTrayIcon()
	if singleMutex != 0 {
		_ = windows.CloseHandle(singleMutex)
	}
}
