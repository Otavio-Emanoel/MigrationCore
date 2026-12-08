package orchestrator

import (
	"context"
	"sync"
	"time"
)

// Event is an immutable value published over the internal bus for SSE streaming.
type Event struct {
	Seq       int64     `json:"seq"`
	RunID     string    `json:"run_id"`
	Iteration int       `json:"iteration"`
	Type      string    `json:"event_type"`
	Level     string    `json:"level"`
	Payload   string    `json:"payload_json"`
	CreatedAt time.Time `json:"created_at"`
}

type subscriber struct {
	runID  string
	ch     chan Event
	once   sync.Once
	closed bool
}

// EventBus broadcasts run events by value to subscribed listeners without blocking producers.
type EventBus struct {
	mu     sync.RWMutex
	nextID uint64
	subs   map[uint64]*subscriber
}

// NewEventBus initializes a ready-to-use EventBus.
func NewEventBus() *EventBus {
	return &EventBus{
		subs: make(map[uint64]*subscriber),
	}
}

// Subscribe registers a listener for runID (or all runs when runID == "").
// The returned channel closes automatically when ctx is cancelled or unsubscribe is called.
func (b *EventBus) Subscribe(ctx context.Context, runID string) (<-chan Event, func()) {
	ch := make(chan Event, 64)
	sub := &subscriber{
		runID: runID,
		ch:    ch,
	}

	b.mu.Lock()
	if b.subs == nil {
		b.subs = make(map[uint64]*subscriber)
	}
	b.nextID++
	id := b.nextID
	b.subs[id] = sub
	b.mu.Unlock()

	unsub := func() {
		sub.once.Do(func() {
			b.mu.Lock()
			sub.closed = true
			delete(b.subs, id)
			close(sub.ch)
			b.mu.Unlock()
		})
	}

	stopAfter := context.AfterFunc(ctx, unsub)
	return ch, func() {
		stopAfter()
		unsub()
	}
}

// Publish sends an Event copy to all matching subscribers without blocking if a consumer lags.
func (b *EventBus) Publish(ev Event) {
	if b == nil {
		return
	}
	b.mu.RLock()
	defer b.mu.RUnlock()

	for _, sub := range b.subs {
		if sub.closed {
			continue
		}
		if sub.runID != "" && sub.runID != ev.RunID {
			continue
		}
		select {
		case sub.ch <- ev:
		default:
			// Slow SSE subscribers recover missed events from SQLite via Last-Event-ID replay.
		}
	}
}
