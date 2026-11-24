// Package discovery listens for Makera's periodic UDP advertisements. It never
// sends a datagram, probes TCP ports, or connects to an advertised target.
package discovery

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

type Machine struct {
	Name                 string    `json:"name"`
	Address              string    `json:"address"`
	Port                 uint16    `json:"port"`
	Target               string    `json:"target"`
	ControllerConnected  bool      `json:"controller_connected"`
	Source               string    `json:"source"`
	SourceMatchesAddress bool      `json:"source_matches_address"`
	Announcements        int       `json:"announcements"`
	FirstSeen            time.Time `json:"first_seen"`
	LastSeen             time.Time `json:"last_seen"`
}

// Parse parses a discovery claim, not authenticated machine identity.
func Parse(data []byte, source netip.AddrPort) (Machine, error) {
	if len(data) == 0 || len(data) > 256 || !utf8.Valid(data) {
		return Machine{}, errors.New("invalid discovery payload size or encoding")
	}
	fields := strings.Split(strings.TrimRight(string(data), "\x00\r\n"), ",")
	if len(fields) != 4 {
		return Machine{}, errors.New("expected name,address,port,connected")
	}
	name := fields[0]
	if len(name) == 0 || len(name) > 64 {
		return Machine{}, errors.New("invalid machine name")
	}
	for _, r := range name {
		if unicode.IsControl(r) {
			return Machine{}, errors.New("control character in machine name")
		}
	}
	ip, e := netip.ParseAddr(fields[1])
	if e != nil || !ip.Is4() || ip.IsUnspecified() || ip.IsMulticast() || ip == netip.MustParseAddr("255.255.255.255") {
		return Machine{}, errors.New("invalid advertised IPv4 address")
	}
	port, e := strconv.ParseUint(fields[2], 10, 16)
	if e != nil || port == 0 {
		return Machine{}, errors.New("invalid advertised port")
	}
	if fields[3] != "0" && fields[3] != "1" {
		return Machine{}, errors.New("invalid controller connection flag")
	}
	return Machine{Name: name, Address: ip.String(), Port: uint16(port), Target: net.JoinHostPort(ip.String(), fields[2]), ControllerConnected: fields[3] == "1", Source: source.String(), SourceMatchesAddress: source.Addr().Unmap() == ip}, nil
}

// Listen receives broadcasts on UDP port 3333 for up to one minute. Bind can
// select a local address/port for tests or non-default firmware configurations.
func Listen(ctx context.Context, bind string, duration time.Duration) ([]Machine, error) {
	if duration <= 0 || duration > time.Minute {
		return nil, errors.New("discovery duration must be greater than zero and at most one minute")
	}
	if bind == "" {
		bind = "0.0.0.0:3333"
	}
	c, err := net.ListenPacket("udp4", bind)
	if err != nil {
		return nil, fmt.Errorf("listen for discovery on %s: %w", bind, err)
	}
	defer c.Close()
	return collect(ctx, c, duration)
}
func collect(ctx context.Context, c net.PacketConn, duration time.Duration) ([]Machine, error) {
	deadline := time.Now().Add(duration)
	machines := map[string]Machine{}
	buf := make([]byte, 257)
	result := func() []Machine {
		out := make([]Machine, 0, len(machines))
		for _, m := range machines {
			out = append(out, m)
		}
		sort.Slice(out, func(i, j int) bool { return out[i].Target < out[j].Target })
		return out
	}
	for {
		if err := ctx.Err(); err != nil {
			return result(), err
		}
		if !time.Now().Before(deadline) {
			return result(), nil
		}
		readDeadline := minTime(deadline, time.Now().Add(100*time.Millisecond))
		if err := c.SetReadDeadline(readDeadline); err != nil {
			return result(), err
		}
		n, from, err := c.ReadFrom(buf)
		if err != nil {
			if e, ok := err.(net.Error); ok && e.Timeout() {
				continue
			}
			return result(), err
		}
		source, err := netip.ParseAddrPort(from.String())
		if err != nil {
			continue
		}
		m, err := Parse(buf[:n], source)
		if err != nil {
			continue
		}
		key := m.Target + "/" + source.Addr().String()
		previous, exists := machines[key]
		if !exists && len(machines) >= 128 {
			continue
		}
		now := time.Now().UTC()
		m.FirstSeen = previous.FirstSeen
		if !exists {
			m.FirstSeen = now
		}
		m.LastSeen = now
		m.Announcements = previous.Announcements + 1
		machines[key] = m
	}
}
func minTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}
