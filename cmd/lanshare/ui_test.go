// SPDX-License-Identifier: MIT

package main

import (
	"bytes"
	"encoding/binary"
	"net"
	"slices"
	"strings"
	"testing"
	"time"
)

func ips(s ...string) (out []net.IP) {
	for _, v := range s {
		out = append(out, net.ParseIP(v))
	}
	return out
}

func TestLANAddresses(t *testing.T) {
	interfaces := []netInterface{
		{"Loopback", false, ips("127.0.0.1")},
		{"Tailscale", true, ips("100.86.31.16", "fe80::1")},
		{"Wi-Fi", true, ips("169.254.49.239")},
		{"vEthernet (WSL (Hyper-V firewall))", true, ips("172.20.0.1")},
		{"vEthernet (Default Switch)", true, ips("172.21.0.1")},
		{"vEthernet (External)", true, ips("10.1.2.3")},
		{"Ethernet", true, ips("192.168.1.36", "2001:db8::1")},
		{"Down", false, ips("192.168.9.9")},
	}
	got := lanAddresses(interfaces, net.ParseIP("192.168.1.36"))
	want := []string{"192.168.1.36", "10.1.2.3", "100.86.31.16"}
	var text []string
	for _, ip := range got {
		text = append(text, ip.String())
	}
	if !slices.Equal(text, want) {
		t.Fatalf("%v, want %v", text, want)
	}
}

func TestURLs(t *testing.T) {
	got := shareURLs(ips("192.168.1.36", "10.0.0.2"), "My-PC.lan", 8081)
	want := []string{"http://192.168.1.36:8081", "http://10.0.0.2:8081", "http://my-pc.local:8081"}
	if !slices.Equal(got, want) {
		t.Fatal(got)
	}
	if u := mainURL(ips("192.168.1.36"), 8080); u != "http://192.168.1.36:8080" {
		t.Fatal(u)
	}
	if u := mainURL(nil, 8080); u != "http://localhost:8080" {
		t.Fatal(u)
	}
	if localURL(8083) != "http://localhost:8083" || mdnsHost("") != "lanshare" {
		t.Fatal("localURL or mdnsHost")
	}
}

func texts(items []menuItem) string {
	var out []string
	for _, i := range items {
		if i.separator {
			out = append(out, "-")
		} else {
			out = append(out, i.text)
		}
	}
	return strings.Join(out, "\n")
}

func TestMenu(t *testing.T) {
	expires := time.Date(2027, 1, 2, 9, 5, 0, 0, time.Local)
	s := menuState{urls: []string{"http://192.168.1.36:8080", "http://pc.local:8080"},
		password: "maple-river-42", expires: expires, viewers: 1}
	items := buildMenu(s)
	want := "http://192.168.1.36:8080\nhttp://pc.local:8080\n-\nPassword: maple-river-42 (expires 09:05)\n-\n" +
		"Copy URL\nCopy Password\nNew Password\n-\n1 viewer\nOpen Web Page\nQuit"
	if texts(items) != want {
		t.Fatal(texts(items))
	}
	if items[0].id != cmdAddress || items[1].id != cmdAddress+1 || items[3].id != cmdCopyPassword {
		t.Fatal("ids")
	}
	for _, i := range items {
		if !i.separator && !i.disabled && i.id == cmdNone {
			t.Error(i.text, "does nothing")
		}
	}

	s.captureErr, s.firewall, s.viewers = "no\nencoder "+strings.Repeat("x", 100), true, 0
	items = buildMenu(s)
	if !strings.HasPrefix(items[0].text, "No picture: no encoder") || !items[0].disabled ||
		len([]rune(items[0].text)) > 82 || items[1].id != cmdFirewall || !strings.Contains(texts(items), "0 viewers") {
		t.Fatal(texts(items))
	}
	if tooltip(2, "") != "LANShare: 2 viewers" || tooltip(2, "x") != "LANShare: no picture" {
		t.Fatal("tooltip")
	}
}

func TestIcon(t *testing.T) {
	for _, size := range []int{16, 20, 32} {
		dib := iconDIB(size)
		mask := (size + 31) / 32 * 4 * size
		if len(dib) != 40+size*size*4+mask || binary.LittleEndian.Uint32(dib[8:]) != uint32(2*size) {
			t.Fatal("size", size, len(dib))
		}
		if bytes.Count(dib[40:len(dib)-mask], []byte{235, 130, 30, 255}) < size*size/4 {
			t.Fatal("no screen at", size)
		}
	}
}
