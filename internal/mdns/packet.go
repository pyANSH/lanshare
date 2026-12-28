// SPDX-License-Identifier: MIT

// Package mdns is a small multicast DNS responder (RFC 6762, 6763) that
// advertises one _http._tcp service and its host name.
package mdns

import (
	"encoding/binary"
	"errors"
	"slices"
	"strings"
)

// Record types and classes.
const (
	TypeA    uint16 = 1
	TypePTR  uint16 = 12
	TypeTXT  uint16 = 16
	TypeAAAA uint16 = 28
	TypeSRV  uint16 = 33
	TypeANY  uint16 = 255

	ClassIN  uint16 = 1
	ClassANY uint16 = 255
	// classTopBit asks for a unicast reply in a question and flushes caches in
	// a record.
	classTopBit uint16 = 0x8000

	flagResponse      uint16 = 0x8000
	flagAuthoritative uint16 = 0x0400
)

// Name is a domain name as its labels. Labels may contain dots and spaces.
type Name []string

// Equal compares names without regard to ASCII case.
func (n Name) Equal(other Name) bool { return slices.EqualFunc(n, other, strings.EqualFold) }

func (n Name) String() string { return strings.Join(n, ".") }

// Question is one query.
type Question struct {
	Name    Name
	Type    uint16
	Class   uint16
	Unicast bool // the "QU" bit
}

// Record is one resource record. Which data fields are used depends on Type.
type Record struct {
	Name       Name
	Type       uint16
	Class      uint16
	CacheFlush bool
	TTL        uint32

	Target Name     // PTR, SRV
	Port   uint16   // SRV
	Text   []string // TXT
	Data   []byte   // A, AAAA and unknown types
}

// Message is a DNS message.
type Message struct {
	ID          uint16
	Flags       uint16
	Questions   []Question
	Answers     []Record
	Authorities []Record
	Additionals []Record
}

// IsResponse reports the QR bit.
func (m *Message) IsResponse() bool { return m.Flags&flagResponse != 0 }

// Build encodes a message, without name compression.
func Build(m *Message) []byte {
	out := make([]byte, 0, 512)
	for _, v := range []uint16{m.ID, m.Flags, uint16(len(m.Questions)), uint16(len(m.Answers)), uint16(len(m.Authorities)), uint16(len(m.Additionals))} {
		out = binary.BigEndian.AppendUint16(out, v)
	}
	for _, q := range m.Questions {
		out = appendName(out, q.Name)
		out = binary.BigEndian.AppendUint16(out, q.Type)
		class := q.Class
		if q.Unicast {
			class |= classTopBit
		}
		out = binary.BigEndian.AppendUint16(out, class)
	}
	for _, list := range [][]Record{m.Answers, m.Authorities, m.Additionals} {
		for _, r := range list {
			out = appendRecord(out, r)
		}
	}
	return out
}

func appendName(out []byte, name Name) []byte {
	for _, label := range name {
		if label == "" {
			continue
		}
		label = label[:min(len(label), 63)]
		out = append(append(out, byte(len(label))), label...)
	}
	return append(out, 0)
}

func appendRecord(out []byte, r Record) []byte {
	out = appendName(out, r.Name)
	out = binary.BigEndian.AppendUint16(out, r.Type)
	class := r.Class
	if r.CacheFlush {
		class |= classTopBit
	}
	out = binary.BigEndian.AppendUint16(out, class)
	out = binary.BigEndian.AppendUint32(out, r.TTL)
	var data []byte
	switch r.Type {
	case TypePTR:
		data = appendName(nil, r.Target)
	case TypeSRV:
		data = []byte{0, 0, 0, 0} // priority, weight
		data = binary.BigEndian.AppendUint16(data, r.Port)
		data = appendName(data, r.Target)
	case TypeTXT:
		for _, s := range r.Text {
			s = s[:min(len(s), 255)]
			data = append(append(data, byte(len(s))), s...)
		}
		if len(data) == 0 {
			data = []byte{0}
		}
	default:
		data = r.Data
	}
	out = binary.BigEndian.AppendUint16(out, uint16(len(data)))
	return append(out, data...)
}

var errMalformed = errors.New("malformed DNS message")

// Parse decodes a message. It never panics on bad input.
func Parse(data []byte) (*Message, error) {
	if len(data) < 12 {
		return nil, errMalformed
	}
	u16 := binary.BigEndian.Uint16
	m := &Message{ID: u16(data), Flags: u16(data[2:])}
	offset := 12
	for range int(u16(data[4:])) {
		name, next, err := parseName(data, offset)
		if err != nil || next+4 > len(data) {
			return nil, errMalformed
		}
		class := u16(data[next+2:])
		m.Questions = append(m.Questions, Question{Name: name, Type: u16(data[next:]), Class: class &^ classTopBit, Unicast: class&classTopBit != 0})
		offset = next + 4
	}
	for i, list := range []*[]Record{&m.Answers, &m.Authorities, &m.Additionals} {
		for range int(u16(data[6+2*i:])) {
			r, next, err := parseRecord(data, offset)
			if err != nil {
				return nil, err
			}
			*list = append(*list, r)
			offset = next
		}
	}
	return m, nil
}

func parseName(data []byte, offset int) (Name, int, error) {
	var name Name
	end, total := 0, 0
	for jumps := 0; ; {
		if offset >= len(data) {
			return nil, 0, errMalformed
		}
		n := int(data[offset])
		switch {
		case n == 0:
			if end == 0 {
				end = offset + 1
			}
			return name, end, nil
		case n&0xC0 == 0xC0: // compression pointer
			if offset+1 >= len(data) || jumps > 16 {
				return nil, 0, errMalformed
			}
			if end == 0 {
				end = offset + 2
			}
			jumps++
			offset = (n&0x3F)<<8 | int(data[offset+1])
		case n > 63 || offset+1+n > len(data):
			return nil, 0, errMalformed
		default:
			if total += n + 1; total > 255 {
				return nil, 0, errMalformed
			}
			name = append(name, string(data[offset+1:offset+1+n]))
			offset += 1 + n
		}
	}
}

func parseRecord(data []byte, offset int) (Record, int, error) {
	name, offset, err := parseName(data, offset)
	if err != nil || offset+10 > len(data) {
		return Record{}, 0, errMalformed
	}
	u16 := binary.BigEndian.Uint16
	class := u16(data[offset+2:])
	r := Record{Name: name, Type: u16(data[offset:]), Class: class &^ classTopBit, CacheFlush: class&classTopBit != 0,
		TTL: binary.BigEndian.Uint32(data[offset+4:])}
	start := offset + 10
	end := start + int(u16(data[offset+8:]))
	if end > len(data) {
		return Record{}, 0, errMalformed
	}
	switch r.Type {
	case TypePTR:
		r.Target, _, err = parseName(data[:end], start)
	case TypeSRV:
		if end-start < 7 {
			return Record{}, 0, errMalformed
		}
		r.Port = u16(data[start+4:])
		r.Target, _, err = parseName(data[:end], start+6)
	case TypeTXT:
		for i := start; i < end; {
			n := int(data[i])
			if i+1+n > end {
				return Record{}, 0, errMalformed
			}
			if n > 0 {
				r.Text = append(r.Text, string(data[i+1:i+1+n]))
			}
			i += 1 + n
		}
	default:
		r.Data = slices.Clone(data[start:end])
	}
	return r, end, err
}
