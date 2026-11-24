package carvera

import (
	"encoding/json"
	"sync"
	"time"
)

type Event struct {
	ID   uint64          `json:"id"`
	At   time.Time       `json:"at"`
	Kind string          `json:"kind"`
	Data json.RawMessage `json:"data"`
}

// Events disconnects slow consumers instead of silently dropping messages.
// Consumers reconnect with their last ID; gaps are explicitly reported.
type Events struct {
	mu      sync.Mutex
	next    uint64
	history []Event
	subs    map[chan Event]bool
}

func NewEvents() *Events { return &Events{subs: make(map[chan Event]bool)} }
func (b *Events) Publish(kind string, data any) {
	p, err := json.Marshal(data)
	if err != nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.next++
	e := Event{b.next, time.Now().UTC(), kind, p}
	b.history = append(b.history, e)
	if len(b.history) > 256 {
		b.history = b.history[len(b.history)-256:]
	}
	for ch := range b.subs {
		select {
		case ch <- e:
		default:
			close(ch)
			delete(b.subs, ch)
		}
	}
}
func (b *Events) Subscribe(after uint64) (<-chan Event, func(), bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	ch := make(chan Event, 512)
	gap := after > 0 && (after > b.next || (len(b.history) > 0 && after+1 < b.history[0].ID))
	if after > 0 {
		for _, e := range b.history {
			if e.ID > after {
				ch <- e
			}
		}
	}
	b.subs[ch] = true
	return ch, func() {
		b.mu.Lock()
		defer b.mu.Unlock()
		if b.subs[ch] {
			delete(b.subs, ch)
			close(ch)
		}
	}, gap
}
