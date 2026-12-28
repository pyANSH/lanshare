// SPDX-License-Identifier: MIT

package mdns

import (
	"errors"
	"net"
	"slices"
	"sync"
	"time"
)

var (
	group4 = &net.UDPAddr{IP: net.IPv4(224, 0, 0, 251), Port: 5353}
	group6 = &net.UDPAddr{IP: net.ParseIP("ff02::fb"), Port: 5353}
)

const rescanEvery = 15 * time.Second

// socket is one multicast membership: one interface, one address family.
type socket struct {
	conn  *net.UDPConn
	ifi   net.Interface
	group *net.UDPAddr
}

type responder struct {
	instance, host string
	port           int
	ips            func() []net.IP

	mu      sync.Mutex
	sockets map[string]*socket
	stopped bool
	done    chan struct{}
	wg      sync.WaitGroup
}

// Advertise answers for instance._http._tcp.local and host.local on every
// multicast interface until stop is called. ips lists the addresses to give
// out (nil: all non-loopback addresses); interfaces that appear later are
// joined too.
func Advertise(instance, host string, port int, ips func() []net.IP) (stop func(), err error) {
	if port <= 0 || port > 65535 {
		return nil, errors.New("mdns: bad port")
	}
	if ips == nil {
		ips = localIPs
	}
	r := &responder{instance: instance, host: host, port: port, ips: ips, sockets: map[string]*socket{}, done: make(chan struct{})}
	if err := r.scan(); len(r.sockets) == 0 {
		if err == nil {
			err = errors.New("mdns: no multicast interface")
		}
		return nil, err
	}
	r.wg.Add(1)
	go r.maintain()
	var once sync.Once
	return func() { once.Do(r.stop) }, nil
}

func localIPs() []net.IP {
	addrs, _ := net.InterfaceAddrs()
	var out []net.IP
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok && !n.IP.IsLoopback() && !n.IP.IsLinkLocalUnicast() {
			out = append(out, n.IP)
		}
	}
	return out
}

// scan joins the multicast groups on interfaces not joined yet.
func (r *responder) scan() error {
	interfaces, err := net.Interfaces()
	if err != nil {
		return err
	}
	for _, ifi := range interfaces {
		if ifi.Flags&net.FlagUp == 0 || ifi.Flags&net.FlagMulticast == 0 || ifi.Flags&net.FlagLoopback != 0 {
			continue
		}
		for network, group := range map[string]*net.UDPAddr{"udp4": group4, "udp6": group6} {
			key := network + "/" + ifi.Name
			r.mu.Lock()
			_, joined := r.sockets[key]
			r.mu.Unlock()
			if joined || !hasFamily(ifi, network == "udp4") {
				continue
			}
			// Also sends on this interface, and shares port 5353 with the
			// system's own responder.
			conn, e := net.ListenMulticastUDP(network, &ifi, group)
			if e != nil {
				err = e
				continue
			}
			s := &socket{conn: conn, ifi: ifi, group: group}
			r.mu.Lock()
			if r.stopped {
				r.mu.Unlock()
				conn.Close()
				return nil
			}
			r.sockets[key] = s
			r.wg.Add(2)
			r.mu.Unlock()
			go r.receive(key, s)
			go r.announce(s)
		}
	}
	return err
}

func hasFamily(ifi net.Interface, v4 bool) bool {
	addrs, _ := ifi.Addrs()
	return slices.ContainsFunc(addrs, func(a net.Addr) bool {
		n, ok := a.(*net.IPNet)
		return ok && (n.IP.To4() != nil) == v4
	})
}

// service lists the addresses reachable through ifi, or all of them when none
// of ours is on it.
func (r *responder) service(ifi net.Interface) Service {
	all := r.ips()
	addrs, _ := ifi.Addrs()
	var here []net.IP
	for _, ip := range all {
		if slices.ContainsFunc(addrs, func(a net.Addr) bool { n, ok := a.(*net.IPNet); return ok && n.IP.Equal(ip) }) {
			here = append(here, ip)
		}
	}
	if len(here) == 0 {
		here = all
	}
	return NewService(r.instance, r.host, r.port, here)
}

func (r *responder) receive(key string, s *socket) {
	defer r.wg.Done()
	buffer := make([]byte, 9000)
	for {
		n, from, err := s.conn.ReadFromUDP(buffer)
		if err != nil {
			// Closed by stop, or the interface went away: rescan rejoins it.
			r.mu.Lock()
			if r.sockets[key] == s {
				delete(r.sockets, key)
			}
			r.mu.Unlock()
			s.conn.Close()
			return
		}
		query, err := Parse(buffer[:n])
		if err != nil {
			continue
		}
		legacy := from.Port != 5353
		response := r.service(s.ifi).Answer(query, legacy)
		if response == nil {
			continue
		}
		to := s.group
		if legacy || allUnicast(query) {
			to = from
		}
		s.conn.WriteToUDP(Build(response), to)
	}
}

func allUnicast(m *Message) bool {
	return !slices.ContainsFunc(m.Questions, func(q Question) bool { return !q.Unicast })
}

// announce tells the network twice, a second apart (RFC 6762 section 8.3).
func (r *responder) announce(s *socket) {
	defer r.wg.Done()
	for i := range 2 {
		if i > 0 {
			select {
			case <-r.done:
				return
			case <-time.After(time.Second):
			}
		}
		s.conn.WriteToUDP(Build(r.service(s.ifi).Announcement(false)), s.group)
	}
}

func (r *responder) maintain() {
	defer r.wg.Done()
	ticker := time.NewTicker(rescanEvery)
	defer ticker.Stop()
	for {
		select {
		case <-r.done:
			return
		case <-ticker.C:
			r.scan()
		}
	}
}

func (r *responder) stop() {
	r.mu.Lock()
	r.stopped = true
	close(r.done)
	sockets := make([]*socket, 0, len(r.sockets))
	for _, s := range r.sockets {
		sockets = append(sockets, s)
	}
	r.mu.Unlock()
	for _, s := range sockets {
		s.conn.SetWriteDeadline(time.Now().Add(time.Second))
		s.conn.WriteToUDP(Build(r.service(s.ifi).Announcement(true)), s.group)
		s.conn.Close()
	}
	r.wg.Wait()
}
