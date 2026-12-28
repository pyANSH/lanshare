// SPDX-License-Identifier: MIT

package mdns

import (
	"bytes"
	"math/rand/v2"
	"net"
	"reflect"
	"strings"
	"testing"
	"time"
)

var testService = NewService("LANShare on DESK.PC", "DESK.example.com", 8080,
	[]net.IP{net.ParseIP("192.168.1.10"), net.ParseIP("fd00::10")})

func query(t uint16, labels ...string) *Message {
	return &Message{ID: 7, Questions: []Question{{Name: labels, Type: t, Class: ClassIN}}}
}

func types(records []Record) []uint16 {
	var out []uint16
	for _, r := range records {
		out = append(out, r.Type)
	}
	return out
}

func TestEncodesAQuestion(t *testing.T) {
	got := Build(&Message{Questions: []Question{{Name: Name{"_http", "_tcp", "local"}, Type: TypePTR, Class: ClassIN, Unicast: true}}})
	want := []byte("\x00\x00\x00\x00\x00\x01\x00\x00\x00\x00\x00\x00\x05_http\x04_tcp\x05local\x00\x00\x0c\x80\x01")
	if !bytes.Equal(got, want) {
		t.Errorf("got %q", got)
	}
}

func TestEncodesARecord(t *testing.T) {
	got := Build(&Message{Flags: 0x8400, Answers: []Record{{Name: Name{"a", "local"}, Type: TypeA, Class: ClassIN, CacheFlush: true, TTL: 120, Data: []byte{10, 0, 0, 1}}}})
	want := []byte("\x00\x00\x84\x00\x00\x00\x00\x01\x00\x00\x00\x00\x01a\x05local\x00\x00\x01\x80\x01\x00\x00\x00\x78\x00\x04\x0a\x00\x00\x01")
	if !bytes.Equal(got, want) {
		t.Errorf("got %q", got)
	}
}

func TestRoundTrip(t *testing.T) {
	m := testService.Announcement(false)
	m.Questions = []Question{{Name: serviceType, Type: TypeANY, Class: ClassIN, Unicast: true}}
	back, err := Parse(Build(m))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(back.Answers, m.Answers) || !reflect.DeepEqual(back.Questions, m.Questions) {
		t.Errorf("got %+v\nwant %+v", back, m)
	}
}

func TestParsesCompressedNames(t *testing.T) {
	// PTR question, then a PTR answer pointing back into it.
	data := []byte("\x00\x00\x84\x00\x00\x01\x00\x01\x00\x00\x00\x00\x05_http\x04_tcp\x05local\x00\x00\x0c\x00\x01" +
		"\xc0\x0c\x00\x0c\x00\x01\x00\x00\x00\x78\x00\x06\x03box\xc0\x0c")
	m, err := Parse(data)
	if err != nil {
		t.Fatal(err)
	}
	if !m.Answers[0].Name.Equal(serviceType) || !m.Answers[0].Target.Equal(Name{"box", "_http", "_tcp", "local"}) {
		t.Errorf("got %+v", m.Answers[0])
	}
}

func TestRejectsMalformedPackets(t *testing.T) {
	for _, bad := range []string{
		"", "short",
		"\x00\x00\x00\x00\x00\x01\x00\x00\x00\x00\x00\x00",                         // question missing
		"\x00\x00\x00\x00\x00\x01\x00\x00\x00\x00\x00\x00\xc0\x0c\x00\x01\x00\x01", // pointer loop
		"\x00\x00\x00\x00\x00\x01\x00\x00\x00\x00\x00\x00\x40abc\x00\x00\x01\x00\x01",
		"\x00\x00\x00\x00\x00\x00\x00\x01\x00\x00\x00\x00\x00\x00\x01\x00\x01\x00\x00\x00\x01\x00\x09", // data missing
	} {
		if _, err := Parse([]byte(bad)); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
	// Truncated and corrupted real packets must not panic.
	good := Build(testService.Announcement(false))
	for i := range good {
		Parse(good[:i])
	}
	for range 5000 {
		b := bytes.Clone(good)
		b[rand.IntN(len(b))] = byte(rand.IntN(256))
		Parse(b)
	}
}

func TestNamesFitLabels(t *testing.T) {
	s := NewService("LANShare on "+strings.Repeat("é", 60), "My PC.lan", 1, nil)
	if len(s.Instance) > 63 || !strings.HasPrefix(s.Instance, "LANShare on é") || strings.ToValidUTF8(s.Instance, "?") != s.Instance {
		t.Errorf("instance %q", s.Instance)
	}
	if s.Host != "My-PC" || NewService("x", "", 1, nil).Host != "lanshare" {
		t.Errorf("host %q", s.Host)
	}
}

func TestAnswersBrowse(t *testing.T) {
	r := testService.Answer(query(TypePTR, "_HTTP", "_tcp", "local"), false)
	if r == nil || r.Flags != 0x8400 || r.ID != 0 || len(r.Questions) != 0 {
		t.Fatalf("response %+v", r)
	}
	if len(r.Answers) != 1 || !r.Answers[0].Target.Equal(Name{"LANShare on DESK.PC", "_http", "_tcp", "local"}) || r.Answers[0].CacheFlush {
		t.Errorf("answers %+v", r.Answers)
	}
	if !reflect.DeepEqual(types(r.Additionals), []uint16{TypeSRV, TypeTXT, TypeA, TypeAAAA}) {
		t.Errorf("additionals %v", types(r.Additionals))
	}
	srv := r.Additionals[0]
	if srv.Port != 8080 || !srv.Target.Equal(Name{"DESK", "local"}) || !srv.CacheFlush {
		t.Errorf("srv %+v", srv)
	}
}

func TestAnswersInstanceHostAndEnumeration(t *testing.T) {
	instance := []string{"lanshare on desk.pc", "_http", "_tcp", "local"}
	for name, c := range map[string]struct {
		query *Message
		want  []uint16
	}{
		"srv":   {query(TypeSRV, instance...), []uint16{TypeSRV}},
		"txt":   {query(TypeTXT, instance...), []uint16{TypeTXT}},
		"any":   {query(TypeANY, instance...), []uint16{TypeSRV, TypeTXT}},
		"a":     {query(TypeA, "desk", "local"), []uint16{TypeA}},
		"aaaa":  {query(TypeAAAA, "desk", "local"), []uint16{TypeAAAA}},
		"host":  {query(TypeANY, "desk", "local"), []uint16{TypeA, TypeAAAA}},
		"types": {query(TypePTR, "_services", "_dns-sd", "_udp", "local"), []uint16{TypePTR}},
	} {
		r := testService.Answer(c.query, false)
		if r == nil || !reflect.DeepEqual(types(r.Answers), c.want) {
			t.Errorf("%s: %+v", name, r)
		}
	}
}

func TestIgnoresOtherQueriesAndResponses(t *testing.T) {
	response := query(TypePTR, "_http", "_tcp", "local")
	response.Flags = 0x8400
	for _, q := range []*Message{
		response, query(TypePTR, "_ipp", "_tcp", "local"), query(TypeA, "other", "local"),
		query(TypeSRV, "_http", "_tcp", "local"), query(TypeA, "desk"), {},
	} {
		if r := testService.Answer(q, false); r != nil {
			t.Errorf("answered %+v with %+v", q.Questions, r)
		}
	}
}

func TestLegacyUnicastReply(t *testing.T) {
	q := query(TypeA, "desk", "local")
	r := testService.Answer(q, true)
	if r.ID != 7 || !reflect.DeepEqual(r.Questions, q.Questions) || r.Answers[0].TTL != 10 || r.Answers[0].CacheFlush {
		t.Errorf("response %+v", r)
	}
}

func TestGoodbyeHasZeroTTL(t *testing.T) {
	for _, r := range testService.Announcement(true).Answers {
		if r.TTL != 0 || r.Name.Equal(enumeration) {
			t.Errorf("record %+v", r)
		}
	}
}

func TestAdvertiseRejectsBadPort(t *testing.T) {
	if _, err := Advertise("x", "y", 0, nil); err == nil {
		t.Error("no error")
	}
}

// Real sockets: skipped where multicast does not work.
func TestAdvertiseAnswersOnTheNetwork(t *testing.T) {
	stop, err := Advertise("LANShare test", "lanshare-mdns-test", 8099, nil)
	if err != nil {
		t.Skip("multicast unavailable:", err)
	}
	defer stop()
	conn, err := net.ListenUDP("udp4", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	q := query(TypeA, "lanshare-mdns-test", "local")
	if _, err := conn.WriteToUDP(Build(q), group4); err != nil {
		t.Skip("cannot send multicast:", err)
	}
	conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	buffer := make([]byte, 9000)
	n, _, err := conn.ReadFromUDP(buffer)
	if err != nil {
		t.Skip("no reply, multicast loopback not available:", err)
	}
	r, err := Parse(buffer[:n])
	if err != nil || r.ID != 7 || len(r.Answers) == 0 || r.Answers[0].Type != TypeA {
		t.Errorf("reply %+v %v", r, err)
	}
	stop()
	stop() // safe twice
}
