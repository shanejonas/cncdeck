package carvera

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"cncdeck/protocol"
)

var ErrDisconnected = errors.New("connection lost; transmitted operations may have an unknown outcome")
var ErrForbidden = errors.New("operation is disabled by the stationary hardware capability")
var ErrBusy = errors.New("Machine is busy with another operation; wait for it to return to Idle.")
var ErrHalted = errors.New("halt interrupted sequence; outcome requires observation")

type Snapshot struct {
	JogHandoff     bool             `json:"released_for_jog,omitempty"`
	Connected      bool             `json:"connected"`
	Generation     uint64           `json:"generation"`
	LastObservedAt *time.Time       `json:"last_observed_at"`
	Stale          bool             `json:"stale"`
	Report         *protocol.Report `json:"report"`
}
type reply struct {
	frame protocol.Frame
	err   error
}

type session struct {
	address             string
	legacy              bool
	nextProtocol        string
	redact              atomic.Bool
	allowTextCommands   bool
	legacyTransfer      bool
	onDrop              func(error)
	timeout, staleAfter time.Duration
	events              *Events
	mu                  sync.Mutex
	jogHandoff          bool
	conn                net.Conn
	generation          uint64
	last                time.Time
	report              *protocol.Report
	active              chan reply
	gate                chan struct{}
	writeGate           chan struct{}
	connectedNotify     chan struct{}
	wg                  sync.WaitGroup
	sessionCtx          context.Context
	cancel              context.CancelFunc
}

func newSession(address string, timeout, stale time.Duration, events *Events) *session {
	return &session{
		address:         address,
		timeout:         timeout,
		staleAfter:      stale,
		events:          events,
		gate:            make(chan struct{}, 1),
		writeGate:       make(chan struct{}, 1),
		connectedNotify: make(chan struct{}, 1),
	}
}
func (s *session) start(ctx context.Context) error {
	return s.startWithOptions(ctx, false)
}
func (s *session) startWithOptions(ctx context.Context, allowOffline bool) error {
	ctx, s.cancel = context.WithCancel(ctx)
	s.sessionCtx = ctx
	dialTimeout := s.timeout
	if allowOffline && dialTimeout > 1500*time.Millisecond {
		dialTimeout = 1500 * time.Millisecond
	}
	c, err := (&net.Dialer{Timeout: dialTimeout}).DialContext(ctx, "tcp", s.address)
	if err != nil {
		if !allowOffline {
			s.cancel()
			return err
		}
		s.wg.Add(1)
		go s.run(ctx, nil)
		return nil
	}
	s.install(c)
	s.wg.Add(1)
	go s.run(ctx, c)
	return nil
}
func (s *session) install(c net.Conn) bool {
	s.mu.Lock()
	if s.jogHandoff {
		s.mu.Unlock()
		c.Close()
		return false
	}
	s.conn = c
	if s.nextProtocol != "" {
		s.legacy = s.nextProtocol == "legacy"
		s.nextProtocol = ""
	}
	s.redact.Store(false)
	s.generation++
	s.last = time.Time{}
	s.report = nil
	g := s.generation
	s.mu.Unlock()
	s.events.Publish("connected", map[string]any{"generation": g})
	return true
}
func (s *session) drop(c net.Conn, err error) {
	s.mu.Lock()
	if s.conn != c {
		s.mu.Unlock()
		return
	}
	s.conn = nil
	if s.active != nil {
		select {
		case s.active <- reply{err: errors.Join(ErrDisconnected, err)}:
		default:
		}
	}
	s.mu.Unlock()
	c.Close()
	s.events.Publish("disconnected", map[string]string{"error": err.Error()})
	if s.onDrop != nil {
		s.onDrop(err)
	}
}
func (s *session) run(ctx context.Context, c net.Conn) {
	defer s.wg.Done()
	for {
		if c != nil {
			s.read(c)
			s.drop(c, ErrDisconnected)
			c = nil
		}
		attempts := 0
		for {
			wait := 250 * time.Millisecond
			if attempts >= 4 {
				wait = 1500 * time.Millisecond
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(wait):
			}
			attempts++
			s.mu.Lock()
			paused := s.jogHandoff
			s.mu.Unlock()
			if paused {
				continue
			}
			dialTimeout := s.timeout
			if attempts >= 4 && dialTimeout > 2*time.Second {
				dialTimeout = 2 * time.Second
			}
			next, err := (&net.Dialer{Timeout: dialTimeout}).DialContext(ctx, "tcp", s.address)
			if err != nil {
				continue
			}
			if ctx.Err() != nil {
				next.Close()
				return
			}
			if !s.install(next) {
				continue
			}
			select {
			case s.connectedNotify <- struct{}{}:
			default:
			}
			c = next
			break
		}
	}
}
func (s *session) read(c net.Conn) {
	var d protocol.Decoder
	var text protocol.TextDecoder
	buf := make([]byte, 16384)
	for {
		n, err := c.Read(buf)
		if n > 0 {
			s.wireEvent("transport_rx", 0, buf[:n], 0)
		}
		var frames []protocol.Frame
		if s.isLegacy() {
			s.mu.Lock()
			transfer := s.legacyTransfer
			s.mu.Unlock()
			if transfer {
				frames = []protocol.Frame{{Type: 0xff, Data: append([]byte(nil), buf[:n]...)}}
			} else {
				var parseErr error
				frames, parseErr = text.Feed(buf[:n])
				if parseErr != nil {
					s.drop(c, parseErr)
					return
				}
			}
		} else {
			frames = d.Feed(buf[:n])
		}
		for _, f := range frames {
			s.wireEvent("wire_rx", f.Type, f.Data, 0)
			if f.Type == protocol.Status {
				r, e := protocol.ParseReport(string(f.Data))
				if e != nil {
					s.events.Publish("protocol_error", e.Error())
					continue
				}
				now := time.Now().UTC()
				s.mu.Lock()
				if s.conn == c {
					s.last = now
					s.report = &r
				}
				s.mu.Unlock()
				s.events.Publish("status", s.snapshot())
			}
			s.mu.Lock()
			overflow := false
			if s.conn == c && s.active != nil {
				if f.Type == protocol.Status && len(s.active) >= 768 {
					// s.report was already updated above; avoid overflowing the reply
					// queue and dropping TCP with unsolicited status frames.
				} else {
					select {
					case s.active <- reply{frame: f}:
					default:
						overflow = true
					}
				}
			}
			s.mu.Unlock()
			if overflow {
				s.drop(c, errors.New("reply queue overflow; outcome unknown"))
				return
			}
		}
		if err != nil {
			return
		}
	}
}
func (s *session) snapshot() Snapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	o := Snapshot{JogHandoff: s.jogHandoff, Connected: s.conn != nil, Generation: s.generation, Stale: true}
	if !s.last.IsZero() {
		t := s.last
		o.LastObservedAt = &t
		o.Stale = s.conn == nil || time.Since(s.last) > s.staleAfter
	}
	if s.report != nil {
		r := *s.report
		r.Fields = make(map[string]string)
		for k, v := range s.report.Fields {
			r.Fields[k] = v
		}
		r.Machine = append([]float64(nil), r.Machine...)
		r.Work = append([]float64(nil), r.Work...)
		r.Feed = append([]float64(nil), r.Feed...)
		r.Spindle = append([]float64(nil), r.Spindle...)
		r.Tool = append([]float64(nil), r.Tool...)
		r.Progress = append([]float64(nil), r.Progress...)
		o.Report = &r
	}
	return o
}
func (s *session) close() {
	s.cancel()
	s.mu.Lock()
	c := s.conn
	s.mu.Unlock()
	if c != nil {
		s.drop(c, ErrDisconnected)
	}
	s.wg.Wait()
}

// write is private: only the central dispatcher and its transfer state machine
// may reach the wire. The mutex covers a COMPLETE frame, including partial writes.
func (s *session) write(ctx context.Context, g uint64, f protocol.Frame) error {
	return s.writeTracked(ctx, g, f, nil, nil)
}

func (s *session) writeTracked(ctx context.Context, g uint64, f protocol.Frame, wroteBytes, nonStatusWrite *atomic.Bool) error {
	p, err := protocol.Encode(f)
	if s.isLegacy() {
		if s.allowTextCommands {
			p, err = protocol.EncodeText(f)
		} else {
			p, err = protocol.EncodeInspection(f)
		}
	}
	if err != nil {
		return err
	}
	isStatusQuery := f.Type == protocol.Realtime && len(f.Data) == 1 && f.Data[0] == '?'
	var nonStatus *atomic.Bool
	if !isStatusQuery {
		nonStatus = nonStatusWrite
	}
	err = s.writeBytesTracked(ctx, g, p, wroteBytes, nonStatus)
	if err == nil {
		s.wireEvent("wire_tx", f.Type, f.Data, g)
	}
	return err
}

func (s *session) writeBytes(ctx context.Context, g uint64, p []byte) error {
	return s.writeBytesTracked(ctx, g, p, nil, nil)
}

func (s *session) writeBytesTracked(ctx context.Context, g uint64, p []byte, wroteBytes, nonStatusWrite *atomic.Bool) error {
	original := append([]byte(nil), p...)
	select {
	case s.writeGate <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	defer func() { <-s.writeGate }()
	s.mu.Lock()
	c := s.conn
	current := s.generation
	s.mu.Unlock()
	if c == nil || current != g {
		return ErrDisconnected
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	deadline := time.Now().Add(s.timeout)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	if err := c.SetWriteDeadline(deadline); err != nil {
		s.drop(c, err)
		return err
	}
	for len(p) > 0 {
		if wroteBytes != nil {
			wroteBytes.Store(true)
		}
		if nonStatusWrite != nil {
			nonStatusWrite.Store(true)
		}
		n, e := c.Write(p)
		if e != nil {
			s.drop(c, e)
			return fmt.Errorf("write: %w", ErrDisconnected)
		}
		if n == 0 {
			s.drop(c, io.ErrShortWrite)
			return io.ErrShortWrite
		}
		p = p[n:]
	}
	s.wireEvent("transport_tx", 0, original, g)
	return nil
}

type transaction struct {
	s                *session
	generation       uint64
	replies          chan reply
	ctx              context.Context
	callerCtx        context.Context
	stop             <-chan struct{}
	checkHalt        bool
	haltEpoch        uint64
	pollWhileWaiting func() error
	wroteBytes       *atomic.Bool
	nonStatusWrite   *atomic.Bool
}

func (t *transaction) withContext(ctx context.Context) *transaction {
	return &transaction{
		s:                t.s,
		generation:       t.generation,
		replies:          t.replies,
		ctx:              ctx,
		callerCtx:        t.callerCtx,
		stop:             t.stop,
		checkHalt:        t.checkHalt,
		haltEpoch:        t.haltEpoch,
		pollWhileWaiting: t.pollWhileWaiting,
		wroteBytes:       t.wroteBytes,
		nonStatusWrite:   t.nonStatusWrite,
	}
}

func (s *session) transaction(ctx context.Context, fn func(*transaction) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	select {
	case s.gate <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	defer func() { <-s.gate }()
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	if s.conn == nil {
		s.mu.Unlock()
		return ErrDisconnected
	}
	q := make(chan reply, 1024)
	s.active = q
	g := s.generation
	c := s.conn
	s.mu.Unlock()

	// Decouple HTTP request cancellation from active wire I/O so refreshing a
	// browser tab cannot sever the live machine TCP connection mid-transaction.
	// Preserve any explicit deadline from ctx and always cancel on session close.
	wireBase := context.WithoutCancel(ctx)
	var wireCtx context.Context
	var wireCancel context.CancelFunc
	if d, ok := ctx.Deadline(); ok {
		wireCtx, wireCancel = context.WithDeadline(wireBase, d)
	} else {
		wireCtx, wireCancel = context.WithCancel(wireBase)
	}
	defer wireCancel()
	if s.sessionCtx != nil {
		stopSessionWatch := context.AfterFunc(s.sessionCtx, wireCancel)
		defer stopSessionWatch()
	}

	wroteBytes := &atomic.Bool{}
	nonStatusWrite := &atomic.Bool{}
	tx := &transaction{
		s:              s,
		generation:     g,
		replies:        q,
		ctx:            wireCtx,
		callerCtx:      ctx,
		wroteBytes:     wroteBytes,
		nonStatusWrite: nonStatusWrite,
	}
	err := fn(tx)
	s.mu.Lock()
	s.active = nil
	s.mu.Unlock()
	if err != nil {
		wrote := wroteBytes.Load()
		nonStatus := nonStatusWrite.Load()
		switch {
		case errors.Is(err, ErrDisconnected):
			s.drop(c, err)
		case errors.Is(err, context.Canceled):
			// Pre-write cancellations and status-only '?' queries leave no
			// uncorrelated command reply on the wire; never tear down TCP for them.
			if wrote && nonStatus {
				s.drop(c, err)
			}
		case errors.Is(err, context.DeadlineExceeded):
			if wrote && nonStatus {
				// Uncorrelated late command replies cannot be assigned to the next transaction.
				s.drop(c, err)
			} else if wrote && !nonStatus {
				snap := s.snapshot()
				busyState := snap.Report != nil && (snap.Report.State == "Run" || snap.Report.State == "Tool")
				if !busyState {
					s.drop(c, err)
				}
			}
		}
	}
	return err
}
func (t *transaction) send(f protocol.Frame) error {
	if t.callerCtx != nil && (t.wroteBytes == nil || !t.wroteBytes.Load()) {
		if err := t.callerCtx.Err(); err != nil {
			return err
		}
	}
	return t.s.writeTracked(t.ctx, t.generation, f, t.wroteBytes, t.nonStatusWrite)
}
func (t *transaction) writeRawBytes(p []byte) error {
	if t.callerCtx != nil && (t.wroteBytes == nil || !t.wroteBytes.Load()) {
		if err := t.callerCtx.Err(); err != nil {
			return err
		}
	}
	return t.s.writeBytesTracked(t.ctx, t.generation, p, t.wroteBytes, t.nonStatusWrite)
}
func (t *transaction) next() (protocol.Frame, error) {
	select {
	case <-t.stop:
		return protocol.Frame{}, ErrHalted
	case <-t.ctx.Done():
		return protocol.Frame{}, t.ctx.Err()
	case r := <-t.replies:
		return r.frame, r.err
	}
}

func (s *session) isLegacy() bool { s.mu.Lock(); defer s.mu.Unlock(); return s.legacy }
func (s *session) wireEvent(kind string, typ byte, data []byte, generation uint64) {
	v := map[string]any{"type": typ, "generation": generation}
	if s.redact.Load() {
		v["redacted"] = true
		v["bytes"] = len(data)
	} else {
		v["data"] = append([]byte(nil), data...)
	}
	s.events.Publish(kind, v)
}
