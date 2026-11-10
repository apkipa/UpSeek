package queue

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"time"

	rmq "github.com/apache/rocketmq-clients/golang/v5"
	"github.com/apache/rocketmq-clients/golang/v5/credentials"
)

const Topic = "UPSEEK_INGEST_TASK"

// RetryTopic is a DELAY-type topic: only this topic accepts messages carrying
// a DeliveryTimestamp, so rate-limited work is requeued here (§1.3).
const RetryTopic = "UPSEEK_RETRY_TASK"

// Stage names double as RocketMQ tags.
const (
	TagMedia   = "FETCH_MEDIA"
	TagFrames  = "EXTRACT_FRAMES"
	TagASR     = "TRANSCRIBE_AUDIO"
	TagIndex   = "BUILD_INDEX"
	TagVisual  = "EMBED_VISUAL"
	TagSummary = "GENERATE_SUMMARY"
	TagDone    = "TASK_DONE"
)

// TagForType maps a task_type to its stage tag.
func TagForType(taskType string) string {
	switch taskType {
	case "MEDIA":
		return TagMedia
	case "FRAMES":
		return TagFrames
	case "ASR":
		return TagASR
	case "INDEX":
		return TagIndex
	case "VISUAL":
		return TagVisual
	case "SUMMARY":
		return TagSummary
	}
	return ""
}

// WorkMessage is one dispatch notification. The row stays authoritative; this
// only tells a consumer which row to try to claim.
type WorkMessage struct {
	TraceID     string `json:"trace_id"`
	VideoItemID uint64 `json:"video_item_id"`
	TaskType    string `json:"task_type"`
	TaskID      uint64 `json:"task_id"`
	CreatorID   uint64 `json:"creator_id"`
	ExternalID  string `json:"external_id"`
	PartID      string `json:"part_id"`
	Stage       string `json:"stage"`
	Attempt     int    `json:"attempt"`
}

// NewTraceID correlates the dispatch chain of one record (§6.3).
func NewTraceID() string {
	var b [12]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// DoneResult carries worker output that cannot be derived from S3 keys.
type DoneResult struct {
	DurationSec *float64 `json:"duration_sec,omitempty"`
}

type DoneMessage struct {
	VideoItemID uint64     `json:"video_item_id"`
	TaskID      uint64     `json:"task_id"`
	TaskType    string     `json:"task_type"`
	Error       string     `json:"error,omitempty"`
	Result      DoneResult `json:"result,omitempty"`
}

// Publisher is the transport seam; the in-process dispatcher uses the no-op
// implementation.
type Publisher interface {
	PublishWork(ctx context.Context, msg WorkMessage) error
	// PublishWorkDelayed schedules the same work after a broker-side delay; the
	// outbound limiter uses it for 429/-352 backoff (§1.3).
	PublishWorkDelayed(ctx context.Context, msg WorkMessage, delay time.Duration) error
	PublishDone(ctx context.Context, msg DoneMessage) error
}

type NoopPublisher struct{}

func (NoopPublisher) PublishWork(context.Context, WorkMessage) error { return nil }
func (NoopPublisher) PublishWorkDelayed(context.Context, WorkMessage, time.Duration) error {
	return nil
}
func (NoopPublisher) PublishDone(context.Context, DoneMessage) error { return nil }

// RocketPublisher is the RocketMQ 5.x gRPC producer.
type RocketPublisher struct {
	producer rmq.Producer
}

func NewRocketPublisher(endpoint, accessKey, secretKey string) (*RocketPublisher, error) {
	rmq.EnableSsl = false
	p, err := rmq.NewProducer(&rmq.Config{
		Endpoint:    endpoint,
		Credentials: &credentials.SessionCredentials{AccessKey: accessKey, AccessSecret: secretKey},
	}, rmq.WithTopics(Topic, RetryTopic))
	if err != nil {
		return nil, err
	}
	if err := p.Start(); err != nil {
		return nil, err
	}
	return &RocketPublisher{producer: p}, nil
}

func (p *RocketPublisher) PublishWork(ctx context.Context, msg WorkMessage) error {
	return p.send(ctx, Topic, TagForType(msg.TaskType), msg, fmt.Sprintf("%d:%s", msg.VideoItemID, msg.Stage), 0)
}

func (p *RocketPublisher) PublishWorkDelayed(ctx context.Context, msg WorkMessage, delay time.Duration) error {
	return p.send(ctx, RetryTopic, TagForType(msg.TaskType), msg, fmt.Sprintf("%d:%s", msg.VideoItemID, msg.Stage), delay)
}

func (p *RocketPublisher) PublishDone(ctx context.Context, msg DoneMessage) error {
	return p.send(ctx, Topic, TagDone, msg, fmt.Sprintf("%d:%s", msg.VideoItemID, msg.TaskType), 0)
}

func (p *RocketPublisher) send(ctx context.Context, topic, tag string, body any, key string, delay time.Duration) error {
	raw, err := json.Marshal(body)
	if err != nil {
		return fmt.Errorf("send: %w", err)
	}
	m := &rmq.Message{Topic: topic, Body: raw, Tag: &tag}
	if key != "" {
		m.SetKeys(key)
	}
	if delay > 0 {
		m.SetDelayTimestamp(time.Now().Add(delay))
	}
	if _, err := p.producer.Send(ctx, m); err != nil {
		return fmt.Errorf("rocketmq send %s: %w", tag, err)
	}
	return nil
}

func (p *RocketPublisher) Close() error { return p.producer.GracefulStop() }
