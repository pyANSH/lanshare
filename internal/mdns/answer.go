// SPDX-License-Identifier: MIT

package mdns

import (
	"net"
	"strings"
	"unicode/utf8"
)

// Time to live of the records, in seconds (RFC 6762 section 10).
const (
	hostTTL    = 120
	serviceTTL = 4500
	// legacyTTL caps records sent to ordinary DNS resolvers.
	legacyTTL = 10
)

var (
	serviceType = Name{"_http", "_tcp", "local"}
	enumeration = Name{"_services", "_dns-sd", "_udp", "local"}
)

// Service is what gets advertised.
type Service struct {
	Instance string // e.g. "LANShare on DESK"
	Host     string // without ".local"
	Port     int
	IPs      []net.IP
}

// NewService makes instance and host fit DNS labels.
func NewService(instance, host string, port int, ips []net.IP) Service {
	host, _, _ = strings.Cut(host, ".")
	host = label(strings.ReplaceAll(host, " ", "-"))
	if host == "" {
		host = "lanshare"
	}
	return Service{Instance: label(instance), Host: host, Port: port, IPs: ips}
}

// label cuts s to at most 63 bytes on a character boundary.
func label(s string) string {
	for len(s) > 63 {
		_, size := utf8.DecodeLastRuneInString(s)
		s = s[:len(s)-size]
	}
	return s
}

func (s Service) instanceName() Name { return append(Name{s.Instance}, serviceType...) }
func (s Service) hostName() Name     { return Name{s.Host, "local"} }

func (s Service) ptr() Record {
	return Record{Name: serviceType, Type: TypePTR, Class: ClassIN, TTL: serviceTTL, Target: s.instanceName()}
}

func (s Service) enumerationPTR() Record {
	return Record{Name: enumeration, Type: TypePTR, Class: ClassIN, TTL: serviceTTL, Target: serviceType}
}

func (s Service) srv() Record {
	return Record{Name: s.instanceName(), Type: TypeSRV, Class: ClassIN, CacheFlush: true, TTL: hostTTL, Target: s.hostName(), Port: uint16(s.Port)}
}

func (s Service) txt() Record {
	return Record{Name: s.instanceName(), Type: TypeTXT, Class: ClassIN, CacheFlush: true, TTL: serviceTTL, Text: []string{"path=/"}}
}

func (s Service) addresses() []Record {
	var records []Record
	for _, ip := range s.IPs {
		r := Record{Name: s.hostName(), Type: TypeA, Class: ClassIN, CacheFlush: true, TTL: hostTTL}
		if v4 := ip.To4(); v4 != nil {
			r.Data = v4
		} else if len(ip) == net.IPv6len {
			r.Type, r.Data = TypeAAAA, ip
		} else {
			continue
		}
		records = append(records, r)
	}
	return records
}

// Answer returns the response to a query, or nil when there is nothing to say.
// legacy is a query from an ordinary DNS resolver (source port not 5353).
func (s Service) Answer(query *Message, legacy bool) *Message {
	if query.IsResponse() || query.Flags&0x7800 != 0 { // only standard queries
		return nil
	}
	response := &Message{Flags: flagResponse | flagAuthoritative}
	sent := map[string]bool{}
	add := func(list *[]Record, records ...Record) {
		for _, r := range records {
			key := string(Build(&Message{Answers: []Record{r}}))
			if !sent[key] {
				sent[key] = true
				*list = append(*list, r)
			}
		}
	}
	var additionals []Record
	for _, q := range query.Questions {
		if q.Class != ClassIN && q.Class != ClassANY {
			continue
		}
		is := func(t uint16) bool { return q.Type == t || q.Type == TypeANY }
		switch {
		case q.Name.Equal(enumeration) && is(TypePTR):
			add(&response.Answers, s.enumerationPTR())
		case q.Name.Equal(serviceType) && is(TypePTR):
			add(&response.Answers, s.ptr())
			additionals = append(additionals, s.srv(), s.txt())
			additionals = append(additionals, s.addresses()...)
		case q.Name.Equal(s.instanceName()):
			if is(TypeSRV) {
				add(&response.Answers, s.srv())
				additionals = append(additionals, s.addresses()...)
			}
			if is(TypeTXT) {
				add(&response.Answers, s.txt())
			}
		case q.Name.Equal(s.hostName()):
			for _, r := range s.addresses() {
				if is(r.Type) {
					add(&response.Answers, r)
				}
			}
		}
	}
	if len(response.Answers) == 0 {
		return nil
	}
	add(&response.Additionals, additionals...)
	if legacy {
		response.ID, response.Questions = query.ID, query.Questions
		for _, list := range [][]Record{response.Answers, response.Additionals} {
			for i := range list {
				list[i].CacheFlush = false
				list[i].TTL = min(list[i].TTL, legacyTTL)
			}
		}
	}
	return response
}

// Announcement is the unsolicited response sent on start; with goodbye the TTLs
// are 0, which withdraws the records.
func (s Service) Announcement(goodbye bool) *Message {
	m := &Message{Flags: flagResponse | flagAuthoritative,
		Answers: append([]Record{s.enumerationPTR(), s.ptr(), s.srv(), s.txt()}, s.addresses()...)}
	if goodbye {
		for i := range m.Answers {
			m.Answers[i].TTL = 0
		}
		// Other services of the type may remain.
		m.Answers = m.Answers[1:]
	}
	return m
}
