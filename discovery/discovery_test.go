package discovery

import (
	"context"
	"net"
	"net/netip"
	"testing"
	"time"
)

func TestParseAdvertisement(t *testing.T) {
	source := netip.MustParseAddrPort("192.168.1.44:4444")
	m, e := Parse([]byte("CARVERA AIR,192.168.1.44,2222,0"), source)
	if e != nil || m.Target != "192.168.1.44:2222" || m.ControllerConnected || !m.SourceMatchesAddress {
		t.Fatal(m, e)
	}
	m, e = Parse([]byte("CARVERA,192.168.4.1,2222,1\r\n"), source)
	if e != nil || m.SourceMatchesAddress || !m.ControllerConnected {
		t.Fatal(m, e)
	}
	for _, s := range []string{"", "random", "CARVERA,0.0.0.0,2222,0", "CARVERA,192.168.1.44,0,0", "CARVERA,192.168.1.44,65536,0", "CARVERA,192.168.1.44,2222,yes", "CARVERA\nM3,192.168.1.44,2222,0", "CARVERA,192.168.1.44,2222,0,extra"} {
		if _, e := Parse([]byte(s), source); e == nil {
			t.Fatal("accepted malformed advertisement", s)
		}
	}
}
func TestPassiveCollectionDeduplicatesAndNeverReplies(t *testing.T) {
	listener, e := net.ListenPacket("udp4", "127.0.0.1:0")
	if e != nil {
		t.Fatal(e)
	}
	defer listener.Close()
	sender, e := net.Dial("udp4", listener.LocalAddr().String())
	if e != nil {
		t.Fatal(e)
	}
	defer sender.Close()
	result := make(chan []Machine, 1)
	errs := make(chan error, 1)
	go func() { m, e := collect(context.Background(), listener, 150*time.Millisecond); result <- m; errs <- e }()
	for _, s := range []string{"garbage", "CARVERA,127.0.0.1,2222,0", "CARVERA,127.0.0.1,2222,1"} {
		if _, e = sender.Write([]byte(s)); e != nil {
			t.Fatal(e)
		}
	}
	m := <-result
	if e = <-errs; e != nil || len(m) != 1 || m[0].Announcements != 2 || !m[0].ControllerConnected {
		t.Fatal(m, e)
	}
	sender.SetReadDeadline(time.Now().Add(20 * time.Millisecond))
	if _, e = sender.Read(make([]byte, 10)); e == nil {
		t.Fatal("passive listener transmitted a reply")
	}
}
func TestCancellationAndInvalidDuration(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, e := Listen(ctx, "127.0.0.1:0", time.Second); e != context.Canceled {
		t.Fatal(e)
	}
	if _, e := Listen(context.Background(), "127.0.0.1:0", 0); e == nil {
		t.Fatal("invalid discovery duration allowed")
	}
}
