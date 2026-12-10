package progress

import (
	"context"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/redis/go-redis/v9"

	"upseek/internal/metrics"
)

// VideoEventsChannel is the shared redis-core Pub/Sub channel used by both Java
// and Go control-plane instances to broadcast lightweight video state wake-ups.
const VideoEventsChannel = "upseek:events:video"

const pubSubHealthCheckInterval = 10 * time.Second

// Hub fans task state changes out to SSE subscribers. Subscribers get one
// coalesced signal per burst: they re-read MySQL instead of trusting a payload,
// so a slow client cannot fall behind on state.
//
// When attached to redis-core via WithRedis, Publish broadcasts across all
// instances and reconnects self-heal by waking every local subscriber to pull
// a fresh authoritative snapshot.
type Hub struct {
	mu   sync.Mutex
	subs map[uint64]map[chan struct{}]struct{}

	core      *redis.Client
	subReady  atomic.Bool
	done      chan struct{}
	closeOnce sync.Once
}

func NewHub() *Hub {
	return &Hub{
		subs: make(map[uint64]map[chan struct{}]struct{}),
		done: make(chan struct{}),
	}
}

// Close signals all SSE handlers waiting on Done() to exit promptly during
// graceful HTTP server shutdown without cancelling in-flight write requests.
func (h *Hub) Close() {
	if h == nil {
		return
	}
	h.closeOnce.Do(func() {
		close(h.done)
	})
}

// Done returns a channel closed when the server begins shutting down.
func (h *Hub) Done() <-chan struct{} {
	if h == nil {
		return nil
	}
	return h.done
}

// WithRedis enables cross-instance SSE broadcasting over redis-core Pub/Sub.
// The background subscriber shuts down cleanly when ctx is cancelled.
func (h *Hub) WithRedis(ctx context.Context, core *redis.Client) *Hub {
	if h == nil || core == nil {
		return h
	}
	h.core = core
	ps := core.Subscribe(ctx, VideoEventsChannel)
	ch := ps.ChannelWithSubscriptions(redis.WithChannelHealthCheckInterval(pubSubHealthCheckInterval))

	go func() {
		<-ctx.Done()
		h.Close()
		_ = ps.Close()
	}()
	go func() {
		defer func() {
			h.subReady.Store(false)
			_ = ps.Close()
		}()
		subscribedOnce := false
		for msg := range ch {
			switch v := msg.(type) {
			case *redis.Subscription:
				if v.Kind == "subscribe" {
					h.subReady.Store(true)
					if subscribedOnce {
						metrics.IncPubSubReconnect(VideoEventsChannel)
						slog.Info("sse pubsub reconnected, waking all local subscribers", "channel", VideoEventsChannel)
						h.WakeAllLocal()
					}
					subscribedOnce = true
				}
			case *redis.Message:
				h.handlePayload(v.Payload)
			}
		}
	}()
	return h
}

// Subscribe registers a listener for one video, or for every video when
// videoID == 0 (used by the Task Center SSE stream). The returned cancel
// function must be called when the stream ends.
func (h *Hub) Subscribe(videoID uint64) (<-chan struct{}, func()) {
	ch := make(chan struct{}, 1)
	if h == nil {
		return ch, func() {}
	}

	h.mu.Lock()
	if h.subs[videoID] == nil {
		h.subs[videoID] = make(map[chan struct{}]struct{})
	}
	h.subs[videoID][ch] = struct{}{}
	h.mu.Unlock()
	metrics.IncSSEActive()

	var cancelOnce sync.Once
	return ch, func() {
		cancelOnce.Do(func() {
			metrics.DecSSEActive()
			h.mu.Lock()
			if set, ok := h.subs[videoID]; ok {
				delete(set, ch)
				if len(set) == 0 {
					delete(h.subs, videoID)
				}
			}
			h.mu.Unlock()
		})
	}
}

// Publish is non-blocking: a full buffer already represents a pending refresh.
// When Redis Pub/Sub is attached, videoID is published to redis-core so every
// control-plane instance wakes its local SSE clients; if Redis is unavailable
// or still establishing its initial subscription, local fan-out runs directly.
func (h *Hub) Publish(videoID uint64) {
	if h == nil {
		return
	}
	if h.core != nil {
		pubCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		err := h.core.Publish(pubCtx, VideoEventsChannel, strconv.FormatUint(videoID, 10)).Err()
		cancel()
		if err == nil && h.subReady.Load() {
			return
		}
		if err != nil {
			slog.Debug("sse pubsub publish failed, falling back to local fan-out", "video_id", videoID, "err", err)
		}
	}
	h.fanOutLocal(videoID)
}

func (h *Hub) handlePayload(payload string) {
	videoID, err := strconv.ParseUint(strings.TrimSpace(payload), 10, 64)
	if err != nil {
		return
	}
	h.fanOutLocal(videoID)
}

func (h *Hub) fanOutLocal(videoID uint64) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if videoID != 0 {
		for ch := range h.subs[videoID] {
			select {
			case ch <- struct{}{}:
			default:
			}
		}
	}
	for ch := range h.subs[0] {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

// WakeAllLocal signals every currently registered local SSE subscriber (both
// per-video and global Task Center streams) to re-read authoritative MySQL state.
// Called automatically after a Redis Pub/Sub reconnection to recover from any
// events missed during the disconnect window.
func (h *Hub) WakeAllLocal() {
	if h == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, set := range h.subs {
		for ch := range set {
			select {
			case ch <- struct{}{}:
			default:
			}
		}
	}
}
