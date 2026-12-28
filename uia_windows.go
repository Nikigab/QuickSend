//go:build windows

package main

import (
	"runtime"
	"strings"
	"syscall"
	"time"
	"unsafe"

	ole "github.com/go-ole/go-ole"
	uia "github.com/hnakamur/w32uiautomation"
)

const (
	inputMouse           = 0
	mouseeventfLeftDown  = 0x0002
	mouseeventfLeftUp    = 0x0004
	uiaEditControlType   = 50004
	uiaDocControlType    = 50030
	uiaControlTypePropID = 30003
)

type mouseInput struct {
	Dx          int32
	Dy          int32
	MouseData   uint32
	DwFlags     uint32
	Time        uint32
	_           uint32
	DwExtraInfo uintptr
}

type winMouseInput struct {
	Type uint32
	_    uint32
	Mi   mouseInput
}

var (
	_ [40 - unsafe.Sizeof(winMouseInput{})]byte
	_ [unsafe.Sizeof(winMouseInput{}) - 40]byte
)

type winRect struct {
	Left   int32
	Top    int32
	Right  int32
	Bottom int32
}

var (
	procGetWindowRect   = user32.NewProc("GetWindowRect")
	procGetClientRect   = user32.NewProc("GetClientRect")
	procClientToScreen  = user32.NewProc("ClientToScreen")
	procSetCursorPos    = user32.NewProc("SetCursorPos")
	procGetDpiForWindow = user32.NewProc("GetDpiForWindow")
)

type uiaElementArrayVtbl struct {
	ole.IUnknownVtbl
	GetLength  uintptr
	GetElement uintptr
}

type uiaElementArray struct {
	ole.IUnknown
}

func (a *uiaElementArray) vtable() *uiaElementArrayVtbl {
	return (*uiaElementArrayVtbl)(unsafe.Pointer(a.RawVTable))
}

func (a *uiaElementArray) Length() int {
	var length int32
	hr, _, _ := syscall.SyscallN(
		a.vtable().GetLength,
		uintptr(unsafe.Pointer(a)),
		uintptr(unsafe.Pointer(&length)),
	)
	if hr != 0 || length < 0 {
		return 0
	}
	return int(length)
}

func (a *uiaElementArray) GetElement(index int) *uia.IUIAutomationElement {
	var el *uia.IUIAutomationElement
	hr, _, _ := syscall.SyscallN(
		a.vtable().GetElement,
		uintptr(unsafe.Pointer(a)),
		uintptr(index),
		uintptr(unsafe.Pointer(&el)),
	)
	if hr != 0 {
		return nil
	}
	return el
}

func uiaElementFromHandle(auto *uia.IUIAutomation, hwnd uintptr) *uia.IUIAutomationElement {
	var el *uia.IUIAutomationElement
	hr, _, _ := syscall.SyscallN(
		auto.VTable().ElementFromHandle,
		uintptr(unsafe.Pointer(auto)),
		hwnd,
		uintptr(unsafe.Pointer(&el)),
	)
	if hr != 0 {
		return nil
	}
	return el
}

func uiaCreateOrCondition(auto *uia.IUIAutomation, c1, c2 *uia.IUIAutomationCondition) *uia.IUIAutomationCondition {
	var out *uia.IUIAutomationCondition
	hr, _, _ := syscall.SyscallN(
		auto.VTable().CreateOrCondition,
		uintptr(unsafe.Pointer(auto)),
		uintptr(unsafe.Pointer(c1)),
		uintptr(unsafe.Pointer(c2)),
		uintptr(unsafe.Pointer(&out)),
	)
	if hr != 0 {
		return nil
	}
	return out
}

func uiaFindAll(el *uia.IUIAutomationElement, scope uia.TreeScope, cond *uia.IUIAutomationCondition) *uiaElementArray {
	var arr *uiaElementArray
	hr, _, _ := syscall.SyscallN(
		el.VTable().FindAll,
		uintptr(unsafe.Pointer(el)),
		uintptr(scope),
		uintptr(unsafe.Pointer(cond)),
		uintptr(unsafe.Pointer(&arr)),
	)
	if hr != 0 {
		return nil
	}
	return arr
}

func uiaGetInt32(el *uia.IUIAutomationElement, fn uintptr) (int32, bool) {
	var val int32
	hr, _, _ := syscall.SyscallN(fn, uintptr(unsafe.Pointer(el)), uintptr(unsafe.Pointer(&val)))
	if hr != 0 {
		return 0, false
	}
	return val, true
}

func uiaGetBool(el *uia.IUIAutomationElement, fn uintptr) bool {
	v, ok := uiaGetInt32(el, fn)
	return ok && v != 0
}

func clickScreenPointPreserveCursor(x, y int32) {
	var oldPt pointStruct
	haveOld, _, _ := procGetCursorPos.Call(uintptr(unsafe.Pointer(&oldPt)))

	procSetCursorPos.Call(uintptr(x), uintptr(y))
	time.Sleep(18 * time.Millisecond)

	inputs := []winMouseInput{
		{Type: inputMouse, Mi: mouseInput{DwFlags: mouseeventfLeftDown}},
		{Type: inputMouse, Mi: mouseInput{DwFlags: mouseeventfLeftUp}},
	}
	procSendInput.Call(
		uintptr(len(inputs)),
		uintptr(unsafe.Pointer(&inputs[0])),
		unsafe.Sizeof(winMouseInput{}),
	)
	time.Sleep(25 * time.Millisecond)

	if haveOld != 0 {
		procSetCursorPos.Call(uintptr(oldPt.X), uintptr(oldPt.Y))
	}
}

type uiaFocusResult struct {
	found         bool
	alreadyFocus  bool
	clickX        int32
	clickY        int32
}

func findChatInputViaUIA(hwnd uintptr) uiaFocusResult {
	resCh := make(chan uiaFocusResult, 1)

	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()

		if err := ole.CoInitializeEx(0, ole.COINIT_MULTITHREADED); err == nil {
			defer ole.CoUninitialize()
		}

		var wr winRect
		r, _, _ := procGetWindowRect.Call(hwnd, uintptr(unsafe.Pointer(&wr)))
		if r == 0 {
			resCh <- uiaFocusResult{}
			return
		}
		winW := wr.Right - wr.Left
		winH := wr.Bottom - wr.Top
		if winW < 100 || winH < 100 {
			resCh <- uiaFocusResult{}
			return
		}

		auto, err := uia.NewUIAutomation()
		if err != nil || auto == nil {
			resCh <- uiaFocusResult{}
			return
		}
		defer auto.Release()

		winEl := uiaElementFromHandle(auto, hwnd)
		if winEl == nil {
			resCh <- uiaFocusResult{}
			return
		}
		defer winEl.Release()

		condEdit, err1 := auto.CreatePropertyCondition(uiaControlTypePropID, ole.NewVariant(ole.VT_I4, uiaEditControlType))
		if err1 != nil || condEdit == nil {
			resCh <- uiaFocusResult{}
			return
		}
		defer condEdit.Release()

		condDoc, err2 := auto.CreatePropertyCondition(uiaControlTypePropID, ole.NewVariant(ole.VT_I4, uiaDocControlType))
		var searchCond *uia.IUIAutomationCondition
		if err2 == nil && condDoc != nil {
			defer condDoc.Release()
			if orCond := uiaCreateOrCondition(auto, condEdit, condDoc); orCond != nil {
				defer orCond.Release()
				searchCond = orCond
			}
		}
		if searchCond == nil {
			searchCond = condEdit
		}

		scanOnce := func() (uiaFocusResult, bool) {
			arr := uiaFindAll(winEl, uia.TreeScope_Descendants, searchCond)
			if arr == nil {
				return uiaFocusResult{}, false
			}
			defer arr.Release()

			n := arr.Length()
			if n == 0 {
				return uiaFocusResult{}, false
			}
			if n > 250 {
				n = 250
			}

			var bestEl *uia.IUIAutomationElement
			bestScore := -999999
			bestRes := uiaFocusResult{}

			for i := 0; i < n; i++ {
				el := arr.GetElement(i)
				if el == nil {
					continue
				}
				vt := el.VTable()

				enabled := uiaGetBool(el, vt.Get_CurrentIsEnabled)
				offscreen := uiaGetBool(el, vt.Get_CurrentIsOffscreen)
				focusable := uiaGetBool(el, vt.Get_CurrentIsKeyboardFocusable)
				if !enabled || offscreen || !focusable {
					el.Release()
					continue
				}

				rawRect, err := el.Get_CurrentBoundingRectangle()
				if err != nil {
					el.Release()
					continue
				}
				left := int32(rawRect.Left)
				top := int32(rawRect.Top)
				right := int32(rawRect.Right)
				bottom := int32(rawRect.Bottom)
				ew := right - left
				eh := bottom - top

				// Must be a realistic composer box inside the bottom half of the window
				if ew < 70 || eh < 14 || eh > int32(float64(winH)*0.45) {
					el.Release()
					continue
				}
				if left < wr.Left-8 || right > wr.Right+8 || top < wr.Top || bottom > wr.Bottom+8 {
					el.Release()
					continue
				}
				midY := (top + bottom) / 2
				if midY < wr.Top+int32(float64(winH)*0.52) {
					el.Release()
					continue
				}

				score := int(bottom - wr.Top)
				if ctype, ok := uiaGetInt32(el, vt.Get_CurrentControlType); ok && ctype == uiaEditControlType {
					score += 250
				}
				if left >= wr.Left+int32(float64(winW)*0.20) {
					score += 220
				}

				name, _ := el.Get_CurrentName()
				lowName := strings.ToLower(name)
				for _, kw := range []string{"сообщ", "message", "напис", "write", "введ", "чат", "chat", "подпис", "caption"} {
					if strings.Contains(lowName, kw) {
						score += 1500
						break
					}
				}
				for _, bad := range []string{"поиск", "search", "адрес", "address", "url", "фильтр", "filter"} {
					if strings.Contains(lowName, bad) {
						score -= 2500
						break
					}
				}

				if score > bestScore {
					if bestEl != nil {
						bestEl.Release()
					}
					bestEl = el
					bestScore = score
					hasFocus := uiaGetBool(el, vt.Get_CurrentHasKeyboardFocus)
					offsetX := ew / 3
					if offsetX > 80 {
						offsetX = 80
					}
					if offsetX < 18 {
						offsetX = ew / 2
					}
					bestRes = uiaFocusResult{
						found:        true,
						alreadyFocus: hasFocus,
						clickX:       left + offsetX,
						clickY:       midY,
					}
				} else {
					el.Release()
				}
			}

			if bestEl != nil {
				if !bestRes.alreadyFocus {
					_ = bestEl.SetFocus()
				}
				bestEl.Release()
				return bestRes, true
			}
			return uiaFocusResult{}, false
		}

		res, ok := scanOnce()
		if !ok {
			// Give Chromium/Electron web accessibility tree a brief moment to wake up on first query
			time.Sleep(150 * time.Millisecond)
			res, ok = scanOnce()
		}
		resCh <- res
	}()

	select {
	case res := <-resCh:
		return res
	case <-time.After(950 * time.Millisecond):
		return uiaFocusResult{}
	}
}

func isMessengerOrBrowser(target TargetWindowInfo) bool {
	p := strings.ToLower(target.Process)
	t := strings.ToLower(target.Title)
	for _, kw := range []string{
		"telegram", "max", "chrome", "msedge", "yandex", "browser",
		"firefox", "opera", "brave", "vivaldi", "whatsapp", "electron",
	} {
		if strings.Contains(p, kw) || strings.Contains(t, kw) {
			return true
		}
	}
	return false
}

func focusChatInputFallbackClick(hwnd uintptr) bool {
	var cr winRect
	r, _, _ := procGetClientRect.Call(hwnd, uintptr(unsafe.Pointer(&cr)))
	if r == 0 || cr.Right < 200 || cr.Bottom < 200 {
		return false
	}
	topLeft := pointStruct{X: 0, Y: 0}
	botRight := pointStruct{X: cr.Right, Y: cr.Bottom}
	procClientToScreen.Call(hwnd, uintptr(unsafe.Pointer(&topLeft)))
	procClientToScreen.Call(hwnd, uintptr(unsafe.Pointer(&botRight)))

	clientW := botRight.X - topLeft.X
	clientH := botRight.Y - topLeft.Y
	if clientW < 200 || clientH < 200 {
		return false
	}

	dpi := uint32(96)
	if procGetDpiForWindow.Find() == nil {
		if d, _, _ := procGetDpiForWindow.Call(hwnd); d >= 72 && d <= 384 {
			dpi = uint32(d)
		}
	}
	scale := float64(dpi) / 96.0

	// Bottom-right chat composer area (to the right of sidebar, left of send/emoji buttons)
	x := topLeft.X + int32(float64(clientW)*0.60)
	y := botRight.Y - int32(30.0*scale)
	if y <= topLeft.Y+clientH/2 {
		return false
	}

	clickScreenPointPreserveCursor(x, y)
	return true
}

// ensureChatInputFocused guarantees the text cursor is inside the open chat's message input box
// in Telegram Desktop, MAX Desktop, and MAX / Telegram in browsers (Chrome, Edge, Yandex, Firefox).
func ensureChatInputFocused(hwnd uintptr, target TargetWindowInfo, allowFallbackClick bool) {
	res := findChatInputViaUIA(hwnd)
	if res.found {
		if res.alreadyFocus {
			return
		}
		clickScreenPointPreserveCursor(res.clickX, res.clickY)
		time.Sleep(110 * time.Millisecond)
		return
	}
	if allowFallbackClick && isMessengerOrBrowser(target) {
		if focusChatInputFallbackClick(hwnd) {
			time.Sleep(110 * time.Millisecond)
		}
	}
}
