// SPDX-License-Identifier: MIT

package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	user32   = windows.NewLazySystemDLL("user32.dll")
	shell32  = windows.NewLazySystemDLL("shell32.dll")
	kernel32 = windows.NewLazySystemDLL("kernel32.dll")

	procRegisterClassExW         = user32.NewProc("RegisterClassExW")
	procCreateWindowExW          = user32.NewProc("CreateWindowExW")
	procDefWindowProcW           = user32.NewProc("DefWindowProcW")
	procDestroyWindow            = user32.NewProc("DestroyWindow")
	procPostQuitMessage          = user32.NewProc("PostQuitMessage")
	procPostMessageW             = user32.NewProc("PostMessageW")
	procGetMessageW              = user32.NewProc("GetMessageW")
	procTranslateMessage         = user32.NewProc("TranslateMessage")
	procDispatchMessageW         = user32.NewProc("DispatchMessageW")
	procRegisterWindowMessageW   = user32.NewProc("RegisterWindowMessageW")
	procCreatePopupMenu          = user32.NewProc("CreatePopupMenu")
	procAppendMenuW              = user32.NewProc("AppendMenuW")
	procTrackPopupMenu           = user32.NewProc("TrackPopupMenu")
	procDestroyMenu              = user32.NewProc("DestroyMenu")
	procSetForegroundWindow      = user32.NewProc("SetForegroundWindow")
	procGetCursorPos             = user32.NewProc("GetCursorPos")
	procGetSystemMetrics         = user32.NewProc("GetSystemMetrics")
	procCreateIconFromResourceEx = user32.NewProc("CreateIconFromResourceEx")
	procDestroyIcon              = user32.NewProc("DestroyIcon")
	procOpenClipboard            = user32.NewProc("OpenClipboard")
	procCloseClipboard           = user32.NewProc("CloseClipboard")
	procEmptyClipboard           = user32.NewProc("EmptyClipboard")
	procSetClipboardData         = user32.NewProc("SetClipboardData")

	procShellNotifyIconW = shell32.NewProc("Shell_NotifyIconW")
	procShellExecuteExW  = shell32.NewProc("ShellExecuteExW")

	procGlobalAlloc   = kernel32.NewProc("GlobalAlloc")
	procGlobalFree    = kernel32.NewProc("GlobalFree")
	procGlobalLock    = kernel32.NewProc("GlobalLock")
	procGlobalUnlock  = kernel32.NewProc("GlobalUnlock")
	procRtlMoveMemory = kernel32.NewProc("RtlMoveMemory")
)

func utf16(s string) *uint16 {
	p, err := windows.UTF16PtrFromString(strings.ReplaceAll(s, "\x00", ""))
	if err != nil {
		panic(err) // no NUL left
	}
	return p
}

func messageBox(text string, flags uint32) int32 {
	r, _ := windows.MessageBox(0, utf16(text), utf16("LANShare"), flags|windows.MB_SETFOREGROUND)
	return r
}

// setClipboard puts text on the clipboard, owned by the window owner.
func setClipboard(owner uintptr, text string) error {
	const cfUnicodeText, gmemMoveable = 13, 2
	chars, err := windows.UTF16FromString(text)
	if err != nil {
		return err
	}
	size := uintptr(len(chars) * 2)
	mem, _, e := procGlobalAlloc.Call(gmemMoveable, size)
	if mem == 0 {
		return fmt.Errorf("GlobalAlloc: %w", e)
	}
	defer func() {
		if mem != 0 { // still ours
			procGlobalFree.Call(mem)
		}
	}()
	p, _, e := procGlobalLock.Call(mem)
	if p == 0 {
		return fmt.Errorf("GlobalLock: %w", e)
	}
	procRtlMoveMemory.Call(p, uintptr(unsafe.Pointer(&chars[0])), size)
	procGlobalUnlock.Call(mem)
	opened := false
	for range 20 { // another program may hold it for a moment
		if r, _, _ := procOpenClipboard.Call(owner); r != 0 {
			opened = true
			break
		}
		windows.SleepEx(10, false)
	}
	if !opened {
		return errors.New("the clipboard is busy")
	}
	defer procCloseClipboard.Call()
	procEmptyClipboard.Call()
	if r, _, e := procSetClipboardData.Call(cfUnicodeText, mem); r == 0 {
		return fmt.Errorf("SetClipboardData: %w", e)
	}
	mem = 0 // the system owns it now
	return nil
}

type shellExecuteInfo struct {
	size       uint32
	mask       uint32
	hwnd       uintptr
	verb       *uint16
	file       *uint16
	parameters *uint16
	directory  *uint16
	show       int32
	instApp    uintptr
	idList     uintptr
	class      *uint16
	keyClass   uintptr
	hotKey     uint32
	icon       uintptr
	process    windows.Handle
}

// runElevated runs a program as administrator (UAC prompt) and waits for it.
func runElevated(file, parameters string) error {
	const noCloseProcess = 0x40
	info := shellExecuteInfo{mask: noCloseProcess, verb: utf16("runas"), file: utf16(file),
		parameters: utf16(parameters)}
	info.size = uint32(unsafe.Sizeof(info))
	if r, _, e := procShellExecuteExW.Call(uintptr(unsafe.Pointer(&info))); r == 0 {
		return e // ERROR_CANCELLED when the user says no
	}
	if info.process == 0 {
		return errors.New("the program did not start")
	}
	defer windows.CloseHandle(info.process)
	if _, err := windows.WaitForSingleObject(info.process, windows.INFINITE); err != nil {
		return err
	}
	var code uint32
	if err := windows.GetExitCodeProcess(info.process, &code); err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("%s ended with code %d", filepath.Base(file), code)
	}
	return nil
}

// netsh runs netsh with an already quoted command line, without a console.
func netsh(path, args string) (string, error) {
	c := exec.Command(path)
	c.SysProcAttr = &syscall.SysProcAttr{CmdLine: `"` + path + `" ` + args, CreationFlags: windows.CREATE_NO_WINDOW}
	out, err := c.Output()
	if err != nil {
		return string(out), fmt.Errorf("netsh: %w", err)
	}
	return string(out), nil
}

func windowsFirewall(dataDir string) firewallSystem {
	dir, err := windows.GetSystemDirectory()
	if err != nil {
		dir = `C:\Windows\System32`
	}
	path := filepath.Join(dir, "netsh.exe")
	memory := filepath.Join(dataDir, "firewall-refused")
	ruleFile := filepath.Join(dataDir, "firewall-rule")
	cmd := filepath.Join(dir, "cmd.exe")
	return firewallSystem{
		show:     func(args string) (string, error) { return netsh(path, args) },
		elevated: windows.GetCurrentProcessToken().IsElevated(),
		run: func(commands []string) error {
			var err error
			for _, args := range commands {
				_, err = netsh(path, args)
			}
			return err
		},
		// One UAC prompt for all commands: cmd /s /c "netsh a & netsh b"
		// (its exit code is the last command's).
		runAs: func(commands []string) error {
			parts := make([]string, len(commands))
			for i, args := range commands {
				parts[i] = `"` + path + `" ` + args
			}
			return runElevated(cmd, `/s /c "`+strings.Join(parts, " & ")+`"`)
		},
		ruleFor: func() string {
			b, _ := os.ReadFile(ruleFile)
			return strings.TrimSpace(string(b))
		},
		setRuleFor: func(program string) {
			if os.MkdirAll(dataDir, 0o700) == nil {
				os.WriteFile(ruleFile, []byte(program), 0o600)
			}
		},
		refused: func() string {
			b, _ := os.ReadFile(memory)
			return strings.TrimSpace(string(b))
		},
		remember: func(program string) {
			if program == "" {
				os.Remove(memory)
			} else if os.MkdirAll(dataDir, 0o700) == nil {
				os.WriteFile(memory, []byte(program), 0o600)
			}
		},
	}
}
