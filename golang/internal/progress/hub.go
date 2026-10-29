package progress

import "sync"

// Hub fans task state changes out to SSE subscribers. Subscribers get one
// coalesced signal per burst: they re-read MySQL instead of trusting a payload,
// so a slow client cannot fall behind on state.
type Hub struct {
	mu   sync.Mutex
	subs map[uint64]map[chan struct{}]struct{}
}

func NewHub() *Hub {
	return &Hub{subs: make(map[uint64]map[chan struct{}]struct{})}
}

// Subscribe registers a listener for one video. The returned cancel function
// must be called when the stream ends.
func (h *Hub) Subscribe(videoID uint64) (<-chan struct{}, func()) {
	ch := make(chan struct{}, 1)

	h.mu.Lock()
	if h.subs[videoID] == nil {
		h.subs[videoID] = make(map[chan struct{}]struct{})
	}
	h.subs[videoID][ch] = struct{}{}
	h.mu.Unlock()

	return ch, func() {
		h.mu.Lock()
		if set, ok := h.subs[videoID]; ok {
			delete(set, ch)
			if len(set) == 0 {
				delete(h.subs, videoID)
			}
		}
		h.mu.Unlock()
	}
}

// Publish is non-blocking: a full buffer already represents a pending refresh.
func (h *Hub) Publish(videoID uint64) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for ch := range h.subs[videoID] {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}
