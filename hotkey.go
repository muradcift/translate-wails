package main

import (
	"os"
	goruntime "runtime"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	wailsruntime "github.com/wailsapp/wails/v2/pkg/runtime"
)

const (
	hotkeyID        = 1
	captureDeadline = 1200 * time.Millisecond
)

type kbdllhookstruct struct {
	vkCode      uint32
	scanCode    uint32
	flags       uint32
	time        uint32
	dwExtraInfo uintptr
}

var (
	translatorTitle = [...]uint16{'T', 'r', 'a', 'n', 's', 'l', 'a', 't', 'o', 'r'}

	enumMu        sync.Mutex
	enumTarget    uintptr
	enumWindowsCb = syscall.NewCallback(enumTranslatorWindowProc)
	enumMyPid     = uint32(os.Getpid())
	enumTitleBuf  [256]uint16

	translatorHwndCache uintptr // hotkey-thread only
	toolwindowApplied   bool    // hotkey-thread only

	appRef            *App
	hotkeyThreadId    atomic.Uintptr
	hookHwndCache     uintptr // hook-thread only
	winTArmed         bool    // hook-thread only
	winComboSwallowed bool    // hook-thread only
)

func isTranslatorTitle(buf []uint16) bool {
	if len(buf) != len(translatorTitle) {
		return false
	}
	for i, c := range translatorTitle {
		if buf[i] != c {
			return false
		}
	}
	return true
}

func enumTranslatorWindowProc(hwnd, _ uintptr) uintptr {
	var pid uint32
	procGetWindowThreadProcessId.Call(hwnd, uintptr(unsafe.Pointer(&pid)))
	if pid != enumMyPid {
		return 1
	}
	n, _, _ := procGetWindowTextW.Call(hwnd, uintptr(unsafe.Pointer(&enumTitleBuf[0])), 256)
	if isTranslatorTitle(enumTitleBuf[:n]) {
		enumTarget = hwnd
		return 0
	}
	return 1
}

func translatorHwndValid(hwnd uintptr) bool {
	if hwnd == 0 {
		return false
	}
	var pid uint32
	procGetWindowThreadProcessId.Call(hwnd, uintptr(unsafe.Pointer(&pid)))
	if pid != enumMyPid {
		return false
	}
	var buf [16]uint16
	n, _, _ := procGetWindowTextW.Call(hwnd, uintptr(unsafe.Pointer(&buf[0])), 16)
	return isTranslatorTitle(buf[:n])
}

func findTranslatorWindow() uintptr {
	enumMu.Lock()
	enumTarget = 0
	procEnumWindows.Call(enumWindowsCb, 0)
	h := enumTarget
	enumMu.Unlock()
	return h
}

func isWindowVisible(hwnd uintptr) bool {
	r, _, _ := procIsWindowVisible.Call(hwnd)
	return r != 0
}

// Win+T hotkey thread (pinned, GetMessage pump, no COM).
func (a *App) startHotkeyLoop() {
	go func() {
		goruntime.LockOSThread()
		defer goruntime.UnlockOSThread()

		var msg [48]byte
		procPeekMessageW.Call(uintptr(unsafe.Pointer(&msg[0])), 0, 0, 0, 0)
		procRegisterHotKey.Call(0, hotkeyID, modWin|modNoRepeat, vkT)
		id, _, _ := procGetCurrentThreadId.Call()
		hotkeyThreadId.Store(id)

		for {
			r, _, _ := procGetMessageW.Call(uintptr(unsafe.Pointer(&msg[0])), 0, 0, 0)
			if int32(r) == 0 || int32(r) == -1 {
				return
			}
			msgID := *(*uint32)(unsafe.Pointer(&msg[8]))
			wParam := *(*uintptr)(unsafe.Pointer(&msg[16]))
			if (msgID == wmHotkey && int(wParam) == hotkeyID) || msgID == wmAppHotkey {
				a.handleHotkey()
			}
			procTranslateMessage.Call(uintptr(unsafe.Pointer(&msg[0])))
			procDispatchMessageW.Call(uintptr(unsafe.Pointer(&msg[0])))
		}
	}()
}

// Order is sacred: show without activating (SW_SHOWNA) -> hotkey-pressed ->
// capture selection (previous app still focused) -> foreground if visible -> prefill.
func (a *App) handleHotkey() {
	hwnd := translatorHwndCache
	if hwnd != 0 && !translatorHwndValid(hwnd) {
		hwnd = 0
		translatorHwndCache = 0
	}
	if hwnd == 0 {
		hwnd = findTranslatorWindow()
		translatorHwndCache = hwnd
	}
	if hwnd != 0 {
		hideFromTaskbar(hwnd)
		procShowWindow.Call(hwnd, swShowNA)
		if !isWindowVisible(hwnd) {
			hwnd = findTranslatorWindow()
			translatorHwndCache = hwnd
			if hwnd != 0 {
				hideFromTaskbar(hwnd)
				procShowWindow.Call(hwnd, swShowNA)
			}
		}
	}

	if a.ctx != nil {
		wailsruntime.EventsEmit(a.ctx, "hotkey-pressed")
	}

	ch := make(chan string, 1)
	go func() { ch <- captureSelection() }()
	var text string
	timer := time.NewTimer(captureDeadline)
	select {
	case text = <-ch:
		timer.Stop()
	case <-timer.C:
	}

	if hwnd != 0 && isWindowVisible(hwnd) {
		foregroundTranslatorWindow(hwnd)
	}
	if a.ctx != nil {
		wailsruntime.EventsEmit(a.ctx, "prefill", text)
	}
}

func hideFromTaskbar(hwnd uintptr) {
	if toolwindowApplied {
		return
	}
	toolwindowApplied = true
	r, _, _ := procGetWindowLongPtrW.Call(hwnd, gwlExstyle)
	procSetWindowLongPtrW.Call(hwnd, gwlExstyle, r|wsExToolwindow)
	procSetWindowPos.Call(hwnd, 0, 0, 0, 0, 0, swpNoactivate|swpNomove|swpNosize|swpNozorder|swpFramechanged)
}

func foregroundTranslatorWindow(hwnd uintptr) {
	if r, _, _ := procIsIconic.Call(hwnd); r != 0 {
		procShowWindow.Call(hwnd, swRestore)
	} else {
		procShowWindow.Call(hwnd, swShow)
	}
	fg, _, _ := procGetForegroundWindow.Call()
	if fg == hwnd {
		return
	}
	var fgThread uintptr
	if fg != 0 {
		fgThread, _, _ = procGetWindowThreadProcessId.Call(fg, 0)
	}
	thisThread, _, _ := procGetCurrentThreadId.Call()
	var attached uintptr
	if fgThread != 0 && fgThread != thisThread {
		attached, _, _ = procAttachThreadInput.Call(thisThread, fgThread, 1)
	}
	if ok, _, _ := procSetForegroundWindow.Call(hwnd); ok == 0 {
		sendKeys(keyStroke{vkMenu, false}, keyStroke{vkMenu, true})
		procSetForegroundWindow.Call(hwnd)
	}
	if attached != 0 {
		procAttachThreadInput.Call(thisThread, fgThread, 0)
	}
}

// Low-level keyboard hook on its own pinned thread: Win+T (global) and Win+, (focus-scoped).
func (a *App) startKbdHook() {
	appRef = a
	go func() {
		goruntime.LockOSThread()
		defer goruntime.UnlockOSThread()

		var msg [48]byte
		procPeekMessageW.Call(uintptr(unsafe.Pointer(&msg[0])), 0, 0, 0, 0)
		if h, _, _ := procSetWindowsHookExW.Call(whKeyboardLl, kbdHookProc, 0, 0); h == 0 {
			wailsruntime.LogErrorf(a.ctx, "Win+, hook could not be installed; settings shortcut disabled.")
			return
		}
		for {
			r, _, _ := procGetMessageW.Call(uintptr(unsafe.Pointer(&msg[0])), 0, 0, 0)
			if int32(r) == 0 || int32(r) == -1 {
				return
			}
			procTranslateMessage.Call(uintptr(unsafe.Pointer(&msg[0])))
			procDispatchMessageW.Call(uintptr(unsafe.Pointer(&msg[0])))
		}
	}()
}

var kbdHookProc = syscall.NewCallback(func(nCode, wParam, lParam uintptr) uintptr {
	if int32(nCode) >= 0 && lParam != 0 {
		msg := uint32(wParam)
		if msg == wmKeydown || msg == wmSyskeydown || msg == wmKeyup || msg == wmSyskeyup {
			var kb kbdllhookstruct
			procRtlMoveMemory.Call(uintptr(unsafe.Pointer(&kb)), lParam, unsafe.Sizeof(kb))
			if kb.flags&llkhfInjected == 0 {
				switch kb.vkCode {
				case vkT:
					if kb.flags&llkhfUp != 0 {
						winTArmed = false
						if winKeyDown() {
							return 1
						}
					} else if winKeyDown() {
						if !winTArmed {
							winTArmed = true
							winComboSwallowed = true
							sendKeys(keyStroke{vkMenuMask, false}, keyStroke{vkMenuMask, true})
							if tid := hotkeyThreadId.Load(); tid != 0 {
								procPostThreadMessageW.Call(tid, wmAppHotkey, 0, 0)
							}
						}
						return 1
					}
				case vkLwin, vkRwin:
					if kb.flags&llkhfUp == 0 {
						winComboSwallowed = false
						winTArmed = false
					} else if winComboSwallowed {
						winComboSwallowed = false
						sendKeys(
							keyStroke{vkMenuMask, false},
							keyStroke{vkMenuMask, true},
							keyStroke{uint16(kb.vkCode), true},
						)
						return 1
					}
				case vkOemComma:
					if winKeyDown() && translatorIsForeground() {
						if kb.flags&llkhfUp == 0 {
							winComboSwallowed = true
							sendKeys(keyStroke{vkMenuMask, false}, keyStroke{vkMenuMask, true})
							if appRef != nil && appRef.ctx != nil {
								wailsruntime.EventsEmit(appRef.ctx, "open-settings")
							}
						}
						return 1
					}
				}
			}
		}
	}
	r, _, _ := procCallNextHookEx.Call(0, nCode, wParam, lParam)
	return r
})

func winKeyDown() bool {
	r1, _, _ := procGetAsyncKeyState.Call(vkLwin)
	if r1&0x8000 != 0 {
		return true
	}
	r2, _, _ := procGetAsyncKeyState.Call(vkRwin)
	return r2&0x8000 != 0
}

func translatorIsForeground() bool {
	fg, _, _ := procGetForegroundWindow.Call()
	if fg == 0 {
		return false
	}
	if hookHwndCache == 0 {
		hookHwndCache = findTranslatorWindow()
	}
	return fg == hookHwndCache
}
