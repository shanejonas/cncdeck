package carvera

import (
	"context"
	"errors"
	"net"
	"sync"
	"testing"
	"time"

	"cncdeck/protocol"
	"cncdeck/simulator"
)

type partialConn struct{ net.Conn }

func (p partialConn) Write(b []byte) (int, error) { return p.Conn.Write(b[:min(len(b), 3)]) }
func TestPartialAndConcurrentFrameWrites(t *testing.T) {
	client, server := net.Pipe()
	defer client.Close()
	defer server.Close()
	s := newSession("unused", time.Second, time.Second, NewEvents())
	s.conn = partialConn{client}
	s.generation = 1
	decoded := make(chan []protocol.Frame, 1)
	go func() {
		var d protocol.Decoder
		var got []protocol.Frame
		buf := make([]byte, 31)
		for len(got) < 20 {
			n, e := server.Read(buf)
			if e != nil {
				break
			}
			got = append(got, d.Feed(buf[:n])...)
		}
		decoded <- got
	}()
	var wg sync.WaitGroup
	errs := make(chan error, 20)
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			errs <- s.write(context.Background(), 1, protocol.Frame{Type: protocol.Command, Data: []byte{byte(i), 1, 2, 3, 4, 5, 6, 7, 8}})
		}(i)
	}
	wg.Wait()
	close(errs)
	for e := range errs {
		if e != nil {
			t.Fatal(e)
		}
	}
	got := <-decoded
	if len(got) != 20 {
		t.Fatal("interleaved or incomplete frames", len(got))
	}
}
func TestLateReplyIsQuarantined(t *testing.T) {
	c := machine(t, simulator.Faults{ReplyDelay: 150 * time.Millisecond})
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	if _, e := c.Identity(ctx); !errors.Is(e, context.DeadlineExceeded) {
		t.Fatal(e)
	}
	time.Sleep(300 * time.Millisecond)
	c.sim.SetFaults(simulator.Faults{})
	id, e := c.Identity(context.Background())
	if e != nil || id["version"] != "SIMULATOR-2.2.0c" {
		t.Fatal(id, e)
	}
}
func TestHaltDuringTransferDoesNotWaitForTransaction(t *testing.T) {
	c := machine(t, simulator.Faults{ReplyDelay: 5 * time.Millisecond})
	done := make(chan error, 1)
	go func() { _, e := c.Upload(context.Background(), "test.txt", make([]byte, 100000)); done <- e }()
	deadline := time.Now().Add(time.Second)
	for {
		c.transferMu.Lock()
		active := c.transfer
		c.transferMu.Unlock()
		if active {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("transfer never started")
		}
		time.Sleep(time.Millisecond)
	}
	start := time.Now()
	if _, e := c.Control(context.Background(), "halt"); e != nil {
		t.Fatal(e)
	}
	if time.Since(start) > 200*time.Millisecond {
		t.Fatal("halt waited on transaction")
	}
	select {
	case e := <-done:
		if e == nil {
			t.Fatal("interrupted transfer succeeded")
		}
	case <-time.After(time.Second):
		t.Fatal("transfer did not terminate after alarm")
	}
}
func TestSecondControllerTargetLock(t *testing.T) {
	s, e := simulator.Start(simulator.Faults{})
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()
	a, e := Open(context.Background(), Config{Target: s.Address(), PollInterval: time.Hour})
	if e != nil {
		t.Fatal(e)
	}
	defer a.Close()
	b, e := Open(context.Background(), Config{Target: s.Address(), PollInterval: time.Hour})
	if e == nil {
		b.Close()
		t.Fatal("two controllers acquired one target")
	}
}

func TestHaltInvalidatesPendingSequenceCommands(t *testing.T) {
	c := machine(t, simulator.Faults{})
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	err := c.session.transaction(ctx, func(tx *transaction) error {
		c.trackHalt(tx)
		if err := c.fresh(tx); err != nil {
			return err
		}
		if _, err := c.Control(ctx, "halt"); err != nil {
			return err
		}
		return c.dispatch(ctx, tx, playJob, c.cfg.Directory+"/never.nc")
	})
	if !errors.Is(err, ErrHalted) {
		t.Fatal("sequence command survived halt", err)
	}
	for _, cmd := range c.sim.Commands() {
		if cmd == "play "+c.cfg.Directory+"/never.nc" {
			t.Fatal("post-halt start reached wire")
		}
	}
}
