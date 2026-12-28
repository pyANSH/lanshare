// SPDX-License-Identifier: MIT

package main

import (
	"runtime"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

func TestNativeMenu(t *testing.T) {
	menu := popupMenu([]menuItem{{id: 7, text: "R&D"}, {separator: true}, {text: "2 viewers", disabled: true}})
	if menu == 0 {
		t.Fatal("no menu")
	}
	defer procDestroyMenu.Call(menu)
	count, _, _ := user32.NewProc("GetMenuItemCount").Call(menu)
	if count != 3 {
		t.Fatal("items", count)
	}
	read := func(position int) string {
		buf := make([]uint16, 100)
		user32.NewProc("GetMenuStringW").Call(menu, uintptr(position), uintptr(unsafe.Pointer(&buf[0])), 100, 0x400)
		return windows.UTF16ToString(buf)
	}
	if read(0) != "R&&D" || read(2) != "2 viewers" {
		t.Fatal(read(0), read(2))
	}
	state, _, _ := user32.NewProc("GetMenuState").Call(menu, 2, 0x400)
	if state&mfGrayed == 0 {
		t.Fatal("not disabled")
	}
}

// The window takes commands, refreshes and closes. Without a desktop (CI
// services) there may be no window to make.
func TestTrayMessages(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	var got []int
	var tr *tray
	var err error
	tr, err = newTray(trayModel{
		state:   func() menuState { return menuState{viewers: 3} },
		command: func(_ uintptr, id int, _ menuState) { got = append(got, id) },
	})
	if err != nil {
		t.Skip("no window here:", err)
	}
	procPostMessageW.Call(tr.hwnd, wmCommand, cmdNewPassword, 0)
	tr.refresh()
	procPostMessageW.Call(tr.hwnd, wmCommand, cmdOpen, 0)
	procPostMessageW.Call(tr.hwnd, wmCommand, cmdQuit, 0)
	stuck := time.AfterFunc(20*time.Second, func() { panic("the tray did not quit") })
	defer stuck.Stop()
	tr.run()
	if len(got) != 2 || got[0] != cmdNewPassword || got[1] != cmdOpen {
		t.Fatal("commands", got)
	}
}

func TestIconLoads(t *testing.T) {
	dib := iconDIB(16)
	h, _, e := procCreateIconFromResourceEx.Call(uintptr(unsafe.Pointer(&dib[0])), uintptr(len(dib)),
		1, 0x00030000, 16, 16, 0)
	if h == 0 {
		t.Fatal(e)
	}
	procDestroyIcon.Call(h)
}

func TestNetshReportsAMissingRule(t *testing.T) {
	sys := windowsFirewall(t.TempDir())
	if out, err := sys.show(`advfirewall firewall show rule name="LANShare no such rule" verbose`); err == nil {
		t.Fatal("found", out)
	}
	sys.remember(`C:\x.exe`)
	if sys.refused() != `C:\x.exe` {
		t.Fatal("not remembered")
	}
	sys.remember("")
	if sys.refused() != "" {
		t.Fatal("not forgotten")
	}
}
