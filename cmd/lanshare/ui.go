// SPDX-License-Identifier: MIT

package main

import (
	"net"
	"slices"
	"strconv"
	"strings"
	"time"
)

// netInterface is what lanAddresses needs of a network interface.
type netInterface struct {
	name  string
	up    bool
	addrs []net.IP
}

func systemInterfaces() []netInterface {
	interfaces, err := net.Interfaces()
	if err != nil {
		return nil
	}
	var out []netInterface
	for _, i := range interfaces {
		n := netInterface{name: i.Name, up: i.Flags&net.FlagUp != 0 && i.Flags&net.FlagLoopback == 0}
		addrs, err := i.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			if ipnet, ok := a.(*net.IPNet); ok {
				n.addrs = append(n.addrs, ipnet.IP)
			}
		}
		out = append(out, n)
	}
	return out
}

// hostOnly names Windows adapters that other devices on the network cannot
// reach: the Hyper-V default switch and WSL's.
func hostOnly(name string) bool {
	return strings.HasPrefix(name, "vEthernet (WSL") || strings.HasPrefix(name, "vEthernet (Default Switch")
}

// lanAddresses lists the IPv4 addresses others can use: preferred (the one of
// the default route) first, then private network ones, then the rest.
func lanAddresses(interfaces []netInterface, preferred net.IP) []net.IP {
	var out []net.IP
	for _, i := range interfaces {
		if !i.up || hostOnly(i.name) {
			continue
		}
		for _, ip := range i.addrs {
			v4 := ip.To4()
			if v4 == nil || v4.IsLoopback() || v4.IsLinkLocalUnicast() || v4.IsUnspecified() {
				continue
			}
			out = append(out, v4)
		}
	}
	rank := func(ip net.IP) int {
		switch {
		case ip.Equal(preferred):
			return 0
		case ip.IsPrivate():
			return 1
		}
		return 2
	}
	slices.SortStableFunc(out, func(a, b net.IP) int { return rank(a) - rank(b) })
	return out
}

// defaultRouteIP is the source address towards the internet. Nothing is sent.
func defaultRouteIP() net.IP {
	c, err := net.Dial("udp4", "192.0.2.1:9")
	if err != nil {
		return nil
	}
	defer c.Close()
	return c.LocalAddr().(*net.UDPAddr).IP
}

func currentAddresses() []net.IP { return lanAddresses(systemInterfaces(), defaultRouteIP()) }

// mdnsHost is the host name as one DNS label, without a domain.
func mdnsHost(hostname string) string {
	name, _, _ := strings.Cut(hostname, ".")
	if name == "" {
		return "lanshare"
	}
	return name
}

// shareURLs are the page's addresses: by each IP address, then by name.
func shareURLs(ips []net.IP, hostname string, port int) []string {
	p := strconv.Itoa(port)
	var out []string
	for _, ip := range ips {
		out = append(out, "http://"+net.JoinHostPort(ip.String(), p))
	}
	return append(out, "http://"+net.JoinHostPort(strings.ToLower(mdnsHost(hostname))+".local", p))
}

// mainURL is what "Copy URL" copies.
func mainURL(ips []net.IP, port int) string {
	host := "localhost"
	if len(ips) > 0 {
		host = ips[0].String()
	}
	return "http://" + net.JoinHostPort(host, strconv.Itoa(port))
}

func localURL(port int) string { return "http://localhost:" + strconv.Itoa(port) }

func viewerText(n int) string {
	if n == 1 {
		return "1 viewer"
	}
	return strconv.Itoa(n) + " viewers"
}

func expiryText(expires time.Time) string { return "expires " + expires.Local().Format("15:04") }

// Menu commands. They are also accepted as WM_COMMAND by the tray window.
const (
	cmdNone = iota
	cmdCopyURL
	cmdCopyPassword
	cmdNewPassword
	cmdOpen
	cmdQuit
	cmdFirewall
	cmdAddress = 100 // cmdAddress+i copies the i-th URL
)

type menuItem struct {
	id        int
	text      string
	separator bool
	disabled  bool
}

type menuState struct {
	urls       []string
	password   string
	expires    time.Time
	viewers    int
	captureErr string
	firewall   bool // Windows Firewall may block other devices
}

// shortened keeps an error message readable in a menu.
func shortened(s string, limit int) string {
	r := []rune(strings.Join(strings.Fields(s), " "))
	if len(r) <= limit {
		return string(r)
	}
	return string(r[:limit-1]) + "…"
}

func buildMenu(s menuState) []menuItem {
	var items []menuItem
	line := menuItem{separator: true}
	if s.captureErr != "" {
		items = append(items, menuItem{text: "No picture: " + shortened(s.captureErr, 70), disabled: true})
	}
	if s.firewall {
		items = append(items, menuItem{id: cmdFirewall, text: "Windows Firewall may block viewers…"})
	}
	if len(items) > 0 {
		items = append(items, line)
	}
	for i, url := range s.urls {
		items = append(items, menuItem{id: cmdAddress + i, text: url})
	}
	return append(items,
		line,
		menuItem{id: cmdCopyPassword, text: "Password: " + s.password + " (" + expiryText(s.expires) + ")"},
		line,
		menuItem{id: cmdCopyURL, text: "Copy URL"},
		menuItem{id: cmdCopyPassword, text: "Copy Password"},
		menuItem{id: cmdNewPassword, text: "New Password"},
		line,
		menuItem{text: viewerText(s.viewers), disabled: true},
		menuItem{id: cmdOpen, text: "Open Web Page"},
		menuItem{id: cmdQuit, text: "Quit"},
	)
}

func tooltip(viewers int, captureErr string) string {
	if captureErr != "" {
		return "LANShare: no picture"
	}
	return "LANShare: " + viewerText(viewers)
}
