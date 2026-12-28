//go:build windows

package main

import (
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"
)

var (
	procSetWindowsHookExW   = user32.NewProc("SetWindowsHookExW")
	procUnhookWindowsHookEx = user32.NewProc("UnhookWindowsHookEx")
	procCallNextHookEx      = user32.NewProc("CallNextHookEx")
	procGetKeyboardLayout   = user32.NewProc("GetKeyboardLayout")
	procToUnicodeEx         = user32.NewProc("ToUnicodeEx")
	procGetKeyState         = user32.NewProc("GetKeyState")
)

const (
	whKeyboardLL  = 13
	wmKeyDown     = 0x0100
	wmSysKeyDown  = 0x0104
	llkhfInjected = 0x00000010

	vkBack    = 0x08
	vkTab     = 0x09
	vkCapital = 0x14
	vkLeft    = 0x25
	vkUp      = 0x26
	vkRight   = 0x27
	vkDown    = 0x28
	vkHome    = 0x24
	vkEnd     = 0x23
	vkPrior   = 0x21
	vkNext    = 0x22
	vkDelete  = 0x2E
)

type kbdLLHookStruct struct {
	VkCode      uint32
	ScanCode    uint32
	Flags       uint32
	Time        uint32
	DwExtraInfo uintptr
}

var (
	kbHookHandle uintptr
	kbHookCb     uintptr

	snipBufMu   sync.Mutex
	snipBuf     []rune
	snipLastKey time.Time
	snipSnapMu  sync.RWMutex
	snipEnabled bool
	snipCache   []SnippetItem

	snipExpanding atomic.Bool
)

const maxSnipBufLen = 96

func resetSnippetBuffer() {
	snipBufMu.Lock()
	snipBuf = snipBuf[:0]
	snipBufMu.Unlock()
}

func updateSnippetHookCache(enabled bool, items []SnippetItem) {
	cp := make([]SnippetItem, len(items))
	copy(cp, items)
	snipSnapMu.Lock()
	snipEnabled = enabled
	snipCache = cp
	snipSnapMu.Unlock()
	resetSnippetBuffer()
}

func isSnippetActive() (bool, []SnippetItem) {
	snipSnapMu.RLock()
	en := snipEnabled
	items := snipCache
	snipSnapMu.RUnlock()
	if !en || len(items) == 0 {
		return false, nil
	}
	return true, items
}

func isKeyDown(vk uintptr) bool {
	s, _, _ := procGetAsyncKeyState.Call(vk)
	return s&0x8000 != 0
}

func translateVKToRunes(vkCode, scanCode uint32, fgHwnd uintptr) []rune {
	var keyState [256]byte
	if isKeyDown(vkShift) {
		keyState[vkShift] = 0x80
	}
	if capState, _, _ := procGetKeyState.Call(vkCapital); capState&0x0001 != 0 {
		keyState[vkCapital] = 0x01
	}

	fgThread, _, _ := procGetWindowThreadProcessId.Call(fgHwnd, 0)
	hkl, _, _ := procGetKeyboardLayout.Call(fgThread)

	var outBuf [8]uint16
	// Flag 0x04 preserves dead-key keyboard state on Win10 1607+
	r, _, _ := procToUnicodeEx.Call(
		uintptr(vkCode),
		uintptr(scanCode),
		uintptr(unsafe.Pointer(&keyState[0])),
		uintptr(unsafe.Pointer(&outBuf[0])),
		uintptr(len(outBuf)),
		0x04,
		hkl,
	)
	n := int32(r)
	if n <= 0 {
		return nil
	}
	if int(n) > len(outBuf) {
		n = int32(len(outBuf))
	}
	runes := make([]rune, 0, n)
	for i := int32(0); i < n; i++ {
		ch := rune(outBuf[i])
		if ch >= 32 {
			runes = append(runes, ch)
		}
	}
	return runes
}

func expandSnippetAsync(triggerRuneLen int, replacement string) {
	if !snipExpanding.CompareAndSwap(false, true) {
		return
	}
	defer snipExpanding.Store(false)

	// Brief pause so the swallowed trigger key settles cleanly
	time.Sleep(15 * time.Millisecond)

	// 1. Save current clipboard text
	prevClip, hadClip := winClipboardGetText()

	// 2. Erase the typed trigger with a single batched SendInput of Backspaces
	if triggerRuneLen > 0 {
		inputs := make([]winInput, 0, triggerRuneLen*2)
		for i := 0; i < triggerRuneLen; i++ {
			inputs = append(inputs,
				winInput{Type: inputKeyboard, Ki: keybdInput{WVk: vkBack}},
				winInput{Type: inputKeyboard, Ki: keybdInput{WVk: vkBack, DwFlags: keyeventfKeyUp}},
			)
		}
		sendKeyInputs(inputs)
	}

	time.Sleep(35 * time.Millisecond)

	// 3. Paste full replacement phrase via clipboard (handles Cyrillic, emojis, multi-line text!)
	if err := winClipboardSetText(replacement); err == nil {
		time.Sleep(25 * time.Millisecond)
		sendCtrlV()
	}

	// 4. Restore user's original clipboard cleanly
	if hadClip {
		time.Sleep(130 * time.Millisecond)
		_ = winClipboardSetText(prevClip)
	}
}

func lowLevelKeyboardProc(nCode int32, wParam uintptr, lParam uintptr) uintptr {
	if nCode < 0 {
		r, _, _ := procCallNextHookEx.Call(kbHookHandle, uintptr(nCode), wParam, lParam)
		return r
	}

	if wParam != wmKeyDown && wParam != wmSysKeyDown {
		r, _, _ := procCallNextHookEx.Call(kbHookHandle, uintptr(nCode), wParam, lParam)
		return r
	}

	active, items := isSnippetActive()
	if !active || snipExpanding.Load() {
		r, _, _ := procCallNextHookEx.Call(kbHookHandle, uintptr(nCode), wParam, lParam)
		return r
	}

	kb := (*kbdLLHookStruct)(unsafe.Pointer(lParam))
	// Never intercept our own injected SendInput keystrokes
	if kb.Flags&llkhfInjected != 0 {
		r, _, _ := procCallNextHookEx.Call(kbHookHandle, uintptr(nCode), wParam, lParam)
		return r
	}

	// Don't expand while user is typing inside QuickSend itself (e.g. editing triggers!)
	fg, _, _ := procGetForegroundWindow.Call()
	if fg == 0 || fg == mainHwnd || getWindowPID(fg) == ownPID {
		resetSnippetBuffer()
		r, _, _ := procCallNextHookEx.Call(kbHookHandle, uintptr(nCode), wParam, lParam)
		return r
	}

	// Modifier shortcuts (Ctrl/Alt/Win) break current typing sequence
	if isKeyDown(vkControl) || isKeyDown(vkMenu) || isKeyDown(vkLWin) || isKeyDown(vkRWin) {
		resetSnippetBuffer()
		r, _, _ := procCallNextHookEx.Call(kbHookHandle, uintptr(nCode), wParam, lParam)
		return r
	}

	vk := kb.VkCode

	switch vk {
	case vkBack:
		snipBufMu.Lock()
		if len(snipBuf) > 0 {
			snipBuf = snipBuf[:len(snipBuf)-1]
		}
		snipBufMu.Unlock()
		r, _, _ := procCallNextHookEx.Call(kbHookHandle, uintptr(nCode), wParam, lParam)
		return r

	case vkReturn, vkEscape, vkLeft, vkUp, vkRight, vkDown, vkHome, vkEnd, vkPrior, vkNext, vkDelete:
		resetSnippetBuffer()
		r, _, _ := procCallNextHookEx.Call(kbHookHandle, uintptr(nCode), wParam, lParam)
		return r

	case vkSpace, vkTab:
		snipBufMu.Lock()
		matched, trigLen, ok := matchSnippetTail(snipBuf, items)
		if ok {
			snipBuf = snipBuf[:0]
			snipBufMu.Unlock()
			go expandSnippetAsync(trigLen, matched.Replacement)
			// Swallow triggering Space/Tab so only the clean replacement phrase is pasted
			return 1
		}
		if vk == vkSpace {
			snipBuf = append(snipBuf, ' ')
			if len(snipBuf) > maxSnipBufLen {
				snipBuf = snipBuf[len(snipBuf)-maxSnipBufLen:]
			}
		} else {
			snipBuf = snipBuf[:0]
		}
		snipBufMu.Unlock()
		r, _, _ := procCallNextHookEx.Call(kbHookHandle, uintptr(nCode), wParam, lParam)
		return r
	}

	// Ignore standalone modifier keys
	if vk == vkShift || vk == 0xA0 || vk == 0xA1 || vk == vkCapital {
		r, _, _ := procCallNextHookEx.Call(kbHookHandle, uintptr(nCode), wParam, lParam)
		return r
	}

	runes := translateVKToRunes(kb.VkCode, kb.ScanCode, fg)
	if len(runes) > 0 {
		now := time.Now()
		snipBufMu.Lock()
		if !snipLastKey.IsZero() && now.Sub(snipLastKey) > 6*time.Second {
			snipBuf = snipBuf[:0]
		}
		snipLastKey = now
		snipBuf = append(snipBuf, runes...)
		if len(snipBuf) > maxSnipBufLen {
			snipBuf = snipBuf[len(snipBuf)-maxSnipBufLen:]
		}
		snipBufMu.Unlock()
	}

	r, _, _ := procCallNextHookEx.Call(kbHookHandle, uintptr(nCode), wParam, lParam)
	return r
}

func installKeyboardHook() {
	if kbHookHandle != 0 {
		return
	}
	kbHookCb = syscall.NewCallback(lowLevelKeyboardProc)
	h, _, _ := procSetWindowsHookExW.Call(whKeyboardLL, kbHookCb, 0, 0)
	kbHookHandle = h
}

func uninstallKeyboardHook() {
	if kbHookHandle != 0 {
		procUnhookWindowsHookEx.Call(kbHookHandle)
		kbHookHandle = 0
	}
}
