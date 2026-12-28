// SPDX-License-Identifier: MIT

package main

import (
	"bytes"
	"encoding/json"
	"io"
	"io/fs"
	"net/http"
	"os"
	"slices"
	"strconv"
	"testing"

	"lanshare"
	"lanshare/internal/core"
)

// Two access units: AUD SPS PPS IDR, then AUD and a delta.
var annexB = []byte("\x00\x00\x00\x01\x09\xf0\x00\x00\x00\x01\x67\x64\x00\x28\xac\x00\x00\x00\x01\x68\xeb\xe3\x00\x00\x01\x65\x11\x22" +
	"\x00\x00\x00\x01\x09\xf0\x00\x00\x01\x41\x33")

func TestLoadH264(t *testing.T) {
	config, units, err := loadH264(annexB)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(config, []byte{1, 0x64, 0, 0x28, 0xFF, 0xE1}) || len(units) != 2 || !units[0].key || units[1].key {
		t.Fatalf("config %x units %+v", config, units)
	}
	if !bytes.Equal(units[0].data, []byte("\x00\x00\x00\x03\x65\x11\x22")) || !bytes.Equal(units[1].data, []byte("\x00\x00\x00\x02\x41\x33")) {
		t.Errorf("units %x %x", units[0].data, units[1].data)
	}
	for _, bad := range [][]byte{nil, []byte("junk"), {0, 0, 1}} {
		if _, _, err := loadH264(bad); err == nil {
			t.Errorf("accepted %x", bad)
		}
	}
}

func TestEmbeddedPageIsWebDirectory(t *testing.T) {
	embedded := lanshare.WebFS()
	for _, name := range []string{"index.html", "app.js", "lib.js", "mp4.js", "style.css"} {
		got, err := fs.ReadFile(embedded, name)
		want, err2 := os.ReadFile("../../web/" + name)
		if err != nil || err2 != nil || !bytes.Equal(got, want) {
			t.Errorf("%s differs: %v %v", name, err, err2)
		}
	}
	for _, name := range []string{"package.json", "test"} {
		if _, err := fs.Stat(embedded, name); err == nil {
			t.Errorf("%s is embedded", name)
		}
	}
}

func TestWebDirOverrideStaysInside(t *testing.T) {
	dir, outside := t.TempDir(), t.TempDir()
	os.WriteFile(dir+"/index.html", []byte("dev"), 0o644)
	os.WriteFile(outside+"/secret", []byte("s"), 0o644)
	linked := os.Symlink(outside+"/secret", dir+"/link") == nil // not on every system
	t.Setenv("LANSHARE_WEB_DIR", dir)
	web := lanshare.WebFS()
	if got, err := fs.ReadFile(web, "index.html"); err != nil || string(got) != "dev" {
		t.Errorf("index %q %v", got, err)
	}
	if _, err := fs.ReadFile(web, "link"); linked && err == nil {
		t.Error("symlink escaped the web directory")
	}
}

func TestControlAndApp(t *testing.T) {
	h, err := start(0, 0, lanshare.WebFS(), annexB, []byte("jpg"))
	if err != nil {
		t.Fatal(err)
	}
	defer h.stop()
	control := func(path string) map[string]any {
		t.Helper()
		res, err := http.Get("http://127.0.0.1:" + strconv.Itoa(h.ctrlPort) + path)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		var m map[string]any
		if err := json.NewDecoder(res.Body).Decode(&m); err != nil {
			t.Fatal(err)
		}
		return m
	}
	first := control("/password")["password"]
	renewed := control("/renew")["password"]
	expired := control("/advance?86401")["password"]
	if first == renewed || renewed == expired {
		t.Errorf("passwords %v %v %v", first, renewed, expired)
	}
	if modes, ok := control("/modes")["modes"].([]any); !ok || len(modes) != 0 {
		t.Errorf("modes %v", modes)
	}
	res, err := http.Get("http://127.0.0.1:" + strconv.Itoa(h.appPort) + "/")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != 200 || !bytes.Contains(body, []byte("<video")) {
		t.Errorf("page %d %s", res.StatusCode, body)
	}
}

func TestSourceFollowsDemand(t *testing.T) {
	config, units, _ := loadH264(annexB)
	s := newFileSource(config, units, []byte("jpg"))
	var got []core.StreamOutput
	s.SetOutput(func(o core.StreamOutput) { got = append(got, o) })
	s.tick()
	if len(got) != 0 {
		t.Fatal("output without demand")
	}
	s.SetDemand(true, true)
	s.tick()
	s.tick()
	s.RequestKeyFrame()
	s.tick()
	var keys []bool
	for _, o := range got {
		if o.Kind == core.OutputH264 {
			keys = append(keys, o.Key)
			if o.Key != (o.Config != nil) {
				t.Error("config belongs to key frames")
			}
		}
	}
	if !slices.Equal(keys, []bool{true, false, true}) || len(got) != 6 {
		t.Errorf("keys %v outputs %d", keys, len(got))
	}
}
