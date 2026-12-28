// SPDX-License-Identifier: MIT

package main

import (
	"fmt"
	"runtime"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	trayClass = "LANShareTray"

	wmDestroy     = 0x0002
	wmClose       = 0x0010
	wmEndSession  = 0x0016
	wmContextMenu = 0x007B
	wmCommand     = 0x0111
	wmLButtonUp   = 0x0202
	wmRButtonUp   = 0x0205
	wmTray        = 0x8000 + 1 // mouse events on the icon
	wmRefresh     = 0x8000 + 2 // the tooltip is out of date

	nimAdd, nimModify, nimDelete = 0, 1, 2
	nifMessage, nifIcon, nifTip  = 1, 2, 4

	mfString, mfGrayed, mfSeparator = 0x0, 0x1, 0x800

	tpmRightButton, tpmReturnCmd, tpmNoNotify = 0x2, 0x100, 0x80
)

type wndClassEx struct {
	size       uint32
	style      uint32
	wndProc    uintptr
	clsExtra   int32
	wndExtra   int32
	instance   windows.Handle
	icon       windows.Handle
	cursor     windows.Handle
	background windows.Handle
	menuName   *uint16
	className  *uint16
	iconSm     windows.Handle
}

type notifyIconData struct {
	size             uint32
	hwnd             uintptr
	id               uint32
	flags            uint32
	callbackMessage  uint32
	icon             uintptr
	tip              [128]uint16
	state            uint32
	stateMask        uint32
	info             [256]uint16
	timeoutOrVersion uint32
	infoTitle        [64]uint16
	infoFlags        uint32
	guidItem         windows.GUID
	balloonIcon      uintptr
}

type point struct{ x, y int32 }

type message struct {
	hwnd    uintptr
	message uint32
	wParam  uintptr
	lParam  uintptr
	time    uint32
	pt      point
	private uint32
}

// trayModel is what the tray shows and does.
type trayModel struct {
	state func() menuState
	// command runs a menu command other than Quit, with the state the menu
	// showed. It is called on the tray's thread.
	command func(owner uintptr, id int, shown menuState)
}

type tray struct {
	model          trayModel
	hwnd           uintptr
	icon           uintptr
	taskbarCreated uint32
	menuOpen       bool
}

var (
	activeTray *tray // one per process; the window procedure finds it here
	trayProc   = windows.NewCallback(trayWindowProc)
)

// newTray makes the hidden window and the icon. run must follow on the same
// goroutine, which newTray locks to its thread.
func newTray(model trayModel) (*tray, error) {
	runtime.LockOSThread()
	var module windows.Handle
	if err := windows.GetModuleHandleEx(0, nil, &module); err != nil {
		return nil, fmt.Errorf("GetModuleHandleEx: %w", err)
	}
	wc := wndClassEx{wndProc: trayProc, instance: module, className: utf16(trayClass)}
	wc.size = uint32(unsafe.Sizeof(wc))
	if r, _, e := procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc))); r == 0 && e != windows.ERROR_CLASS_ALREADY_EXISTS {
		return nil, fmt.Errorf("RegisterClassEx: %w", e)
	}
	t := &tray{model: model}
	activeTray = t
	name, _, _ := procRegisterWindowMessageW.Call(uintptr(unsafe.Pointer(utf16("TaskbarCreated"))))
	t.taskbarCreated = uint32(name)
	// Not a message-only window: those miss TaskbarCreated.
	hwnd, _, e := procCreateWindowExW.Call(0, uintptr(unsafe.Pointer(wc.className)),
		uintptr(unsafe.Pointer(utf16("LANShare"))), 0, 0, 0, 0, 0, 0, 0, uintptr(module), 0)
	if hwnd == 0 {
		return nil, fmt.Errorf("CreateWindowEx: %w", e)
	}
	t.hwnd = hwnd
	size, _, _ := procGetSystemMetrics.Call(49) // SM_CXSMICON
	if size == 0 {
		size = 16
	}
	dib := iconDIB(int(size))
	t.icon, _, _ = procCreateIconFromResourceEx.Call(uintptr(unsafe.Pointer(&dib[0])), uintptr(len(dib)),
		1, 0x00030000, size, size, 0)
	// Fails when the taskbar is not up yet (at logon): TaskbarCreated retries.
	t.notify(nimAdd)
	return t, nil
}

func (t *tray) notify(action uintptr) bool {
	data := notifyIconData{hwnd: t.hwnd, id: 1, flags: nifMessage | nifIcon | nifTip,
		callbackMessage: wmTray, icon: t.icon}
	data.size = uint32(unsafe.Sizeof(data))
	if action != nimDelete {
		s := t.model.state()
		text, _ := windows.UTF16FromString(tooltip(s.viewers, s.captureErr))
		copy(data.tip[:len(data.tip)-1], text)
	}
	r, _, _ := procShellNotifyIconW.Call(action, uintptr(unsafe.Pointer(&data)))
	return r != 0
}

// refresh may be called from any goroutine.
func (t *tray) refresh() { procPostMessageW.Call(t.hwnd, wmRefresh, 0, 0) }

// quit may be called from any goroutine.
func (t *tray) quit() { procPostMessageW.Call(t.hwnd, wmClose, 0, 0) }

// run handles messages until the window is closed.
func (t *tray) run() {
	var m message
	for {
		r, _, _ := procGetMessageW.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
		if int32(r) <= 0 {
			break
		}
		procTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
		procDispatchMessageW.Call(uintptr(unsafe.Pointer(&m)))
	}
	if t.icon != 0 {
		procDestroyIcon.Call(t.icon)
	}
	runtime.UnlockOSThread()
}

// popupMenu turns items into a native menu.
func popupMenu(items []menuItem) uintptr {
	menu, _, _ := procCreatePopupMenu.Call()
	for _, item := range items {
		if item.separator {
			procAppendMenuW.Call(menu, mfSeparator, 0, 0)
			continue
		}
		flags := uintptr(mfString)
		if item.disabled {
			flags |= mfGrayed
		}
		// A single & would underline the next letter.
		text := utf16(strings.ReplaceAll(item.text, "&", "&&"))
		procAppendMenuW.Call(menu, flags, uintptr(item.id), uintptr(unsafe.Pointer(text)))
	}
	return menu
}

func (t *tray) showMenu() {
	if t.menuOpen {
		return
	}
	t.menuOpen = true
	defer func() { t.menuOpen = false }()
	shown := t.model.state()
	menu := popupMenu(buildMenu(shown))
	defer procDestroyMenu.Call(menu)
	var at point
	procGetCursorPos.Call(uintptr(unsafe.Pointer(&at)))
	// Both calls make a click elsewhere close the menu.
	procSetForegroundWindow.Call(t.hwnd)
	id, _, _ := procTrackPopupMenu.Call(menu, tpmRightButton|tpmReturnCmd|tpmNoNotify,
		uintptr(at.x), uintptr(at.y), 0, t.hwnd, 0)
	procPostMessageW.Call(t.hwnd, 0, 0, 0)
	if id != cmdNone {
		t.command(int(id), shown)
	}
}

func (t *tray) command(id int, shown menuState) {
	if id == cmdQuit {
		t.quit()
		return
	}
	t.model.command(t.hwnd, id, shown)
}

func trayWindowProc(hwnd, msg, wParam, lParam uintptr) uintptr {
	t := activeTray
	if t != nil && (t.hwnd == hwnd || t.hwnd == 0) {
		switch uint32(msg) {
		case wmTray:
			switch uint32(lParam) {
			case wmLButtonUp, wmRButtonUp, wmContextMenu:
				t.showMenu()
			}
			return 0
		case wmCommand:
			t.command(int(wParam&0xFFFF), t.model.state())
			return 0
		case wmRefresh:
			t.notify(nimModify)
			return 0
		case wmClose:
			procDestroyWindow.Call(hwnd)
			return 0
		case wmEndSession:
			if wParam != 0 {
				procDestroyWindow.Call(hwnd)
			}
			return 0
		case wmDestroy:
			t.notify(nimDelete)
			procPostQuitMessage.Call(0)
			return 0
		case t.taskbarCreated:
			t.notify(nimAdd)
			return 0
		}
	}
	r, _, _ := procDefWindowProcW.Call(hwnd, msg, wParam, lParam)
	return r
}
