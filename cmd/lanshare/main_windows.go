// SPDX-License-Identifier: MIT

// Command lanshare is LANShare for Windows: a tray icon that shares the primary
// screen with browsers on the local network.
package main

import (
	"errors"
	"log"
	"net"
	"os"
	"path/filepath"
	"sync/atomic"

	"golang.org/x/sys/windows"

	"lanshare"
	"lanshare/internal/capture"
	"lanshare/internal/core"
	"lanshare/internal/mdns"
)

// version is set by scripts/build-windows.sh.
var version = "dev"

func main() {
	if err := run(); err != nil {
		log.Print(err)
		messageBox("LANShare could not start.\n\n"+err.Error(), windows.MB_ICONERROR)
		os.Exit(1)
	}
}

func dataDir() string {
	base := os.Getenv("LOCALAPPDATA")
	if base == "" {
		base = os.TempDir()
	}
	return filepath.Join(base, "LANShare")
}

// openLog sends the log to a file: a windowed program has no console.
func openLog(dir string) {
	if os.MkdirAll(dir, 0o700) != nil {
		return
	}
	path := filepath.Join(dir, "lanshare.log")
	flags := os.O_CREATE | os.O_WRONLY | os.O_APPEND
	if info, err := os.Stat(path); err == nil && info.Size() > 1<<20 {
		flags = os.O_CREATE | os.O_WRONLY | os.O_TRUNC
	}
	if f, err := os.OpenFile(path, flags, 0o600); err == nil {
		log.SetOutput(f)
	}
}

func run() error {
	// One instance per user session; the handle lives as long as the process.
	if _, err := windows.CreateMutex(nil, false, utf16(`Local\LANShare`)); errors.Is(err, windows.ERROR_ALREADY_EXISTS) {
		messageBox("LANShare is already running. Look for its icon next to the clock.", windows.MB_ICONINFORMATION)
		return nil
	} else if err != nil {
		return err
	}
	dir := dataDir()
	openLog(dir)
	log.Printf("LANShare %s starting", version)

	ports, err := testPorts(os.Getenv("LANSHARE_TEST_PORT"))
	if err != nil {
		return err
	}
	program, err := os.Executable()
	if err != nil {
		return err
	}
	// Before listening, so that with the rule in place Windows does not ask.
	var firewallBlocked atomic.Bool
	system := windowsFirewall(dir)
	tellFirewall := false
	if os.Getenv("LANSHARE_NO_FIREWALL") != "1" {
		if err := ensureFirewall(program, system, false); err != nil {
			log.Print(err)
			firewallBlocked.Store(true)
			tellFirewall = !errors.Is(err, errRefusedBefore)
		}
	}

	// The tray comes after the app, which reports changes from the start on.
	var icon atomic.Pointer[tray]
	refresh := func() {
		if t := icon.Load(); t != nil {
			t.refresh()
		}
	}
	a, err := startApp(appConfig{
		Ports:        ports,
		PasswordFile: os.Getenv("LANSHARE_TEST_PASSWORD_FILE"),
		Web:          lanshare.WebFS(),
		Open: func(onError func(error)) (core.VideoSource, error) {
			return capture.Open(capture.Options{OnError: onError})
		},
		Log:     func(m string) { log.Print(m) },
		Changed: refresh,
	})
	if err != nil {
		return err
	}
	defer a.stop()
	log.Printf("listening on port %d", a.port)

	hostname, err := os.Hostname()
	if err != nil {
		hostname = "lanshare"
	}
	host := mdnsHost(hostname)
	stopMDNS, err := mdns.Advertise("LANShare on "+host, host, a.port, func() []net.IP { return currentAddresses() })
	if err != nil {
		log.Print("mDNS: ", err)
	} else {
		defer stopMDNS()
	}

	t, err := newTray(trayModel{
		state: func() menuState {
			current := a.passwords.Current()
			return menuState{
				urls:       shareURLs(currentAddresses(), hostname, a.port),
				password:   current.Password,
				expires:    current.ExpiresAt,
				viewers:    a.server.ViewerCount(),
				captureErr: a.captureError(),
				firewall:   firewallBlocked.Load(),
			}
		},
		command: func(owner uintptr, id int, shown menuState) {
			copyText := func(text string) {
				if err := setClipboard(owner, text); err != nil {
					log.Print("copy: ", err)
					messageBox("Could not copy: "+err.Error(), windows.MB_ICONWARNING)
				}
			}
			switch {
			case id == cmdCopyURL:
				copyText(mainURL(currentAddresses(), a.port))
			case id == cmdCopyPassword:
				copyText(a.passwords.Current().Password)
			case id == cmdNewPassword:
				a.passwords.Renew()
			case id == cmdOpen:
				err := windows.ShellExecute(0, utf16("open"), utf16(localURL(a.port)), nil, nil, windows.SW_SHOWNORMAL)
				if err != nil {
					log.Print("open page: ", err)
				}
			case id == cmdFirewall:
				// Off the tray's thread: the prompts wait for the user.
				go func() {
					if messageBox(firewallHelp(program)+"\n\nTry to add the rule again?",
						windows.MB_YESNO|windows.MB_ICONWARNING) != 6 { // IDYES
						return
					}
					if err := ensureFirewall(program, system, true); err != nil {
						log.Print(err)
						messageBox(firewallHelp(program), windows.MB_ICONWARNING)
						return
					}
					firewallBlocked.Store(false)
				}()
			case id >= cmdAddress && id-cmdAddress < len(shown.urls):
				copyText(shown.urls[id-cmdAddress])
			}
		},
	})
	if err != nil {
		return err
	}
	icon.Store(t)
	if tellFirewall {
		go messageBox(firewallHelp(program), windows.MB_ICONWARNING)
	}
	t.run()
	log.Print("quitting")
	return nil
}
