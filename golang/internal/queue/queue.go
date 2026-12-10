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
// a DeliveryTimestamp, so rate-limited work is requeued here (DESIGN_v2 §1.3).
const RetryTopic = "UPSEEK_RETRY_TASK"

// Stage names double as RocketMQ tags (DESIGN_v2 §3.4, §6.3).
const (
	TagFetch   = "FETCH_MEDIA"
	TagDemux   = "DEMUX_MEDIA"
	TagASR     = "TRANSCRIBE_AUDIO"
	TagSprite  = "GENERATE_SPRITE"
	TagVisual  = "EMBED_VISUAL"
	TagSummary = "GENERATE_SUMMARY"
	TagDone    = "TASK_DONE"
	TagEvent   = "TASK_EVENT"
)

// Consumer groups pre-provisioned in deploy/rocketmq/groups.json.
const (
	GroupFetch   = "CG_GO_FETCH"
	GroupDemux   = "CG_GO_DEMUX"
	GroupASR     = "CG_GO_ASR"
	GroupSprite  = "CG_GO_SPRITE"
	GroupVisual  = "CG_GO_VISUAL"
	GroupSummary = "CG_GO_SUMMARY"
	GroupOrch    = "CG_GO_ORCH"
	GroupDLQ     = "CG_GO_DLQ"
)

// TagForType maps one of the 6 compute task types to its RocketMQ tag.
func TagForType(taskType string) string {
	switch taskType {
	case "FETCH":
		return TagFetch
	case "DEMUX":
		return TagDemux
	case "ASR":
		return TagASR
	case "SPRITE":
		return TagSprite
	case "VISUAL":
		return TagVisual
	case "SUMMARY":
		return TagSummary
	}
	return ""
}

// GroupForType maps a compute task type to its RocketMQ consumer group.
func GroupForType(taskType string) string {
	switch taskType {
	case "FETCH":
		return GroupFetch
	case "DEMUX":
		return GroupDemux
	case "ASR":
		return GroupASR
	case "SPRITE":
		return GroupSprite
	case "VISUAL":
		return GroupVisual
	case "SUMMARY":
		return GroupSummary
	}
	return ""
}

// DLQTopics returns all seven dead-letter topics monitored by Master's CG_GO_DLQ.
func DLQTopics() []string {
	return []string{
		"%DLQ%" + GroupFetch,
		"%DLQ%" + GroupDemux,
		"%DLQ%" + GroupASR,
		"%DLQ%" + GroupSprite,
		"%DLQ%" + GroupVisual,
		"%DLQ%" + GroupSummary,
		"%DLQ%" + GroupOrch,
	}
}

// ModelSpec carries the resolved runtime AI provider snapshot injected by
// Master at dispatch time so stateless Workers never read sys_config.
type ModelSpec struct {
	Space      string `json:"space,omitempty"`
	Driver     string `json:"driver"`
	Endpoint   string `json:"endpoint,omitempty"`
	Credential string `json:"credential,omitempty"`
	Model      string `json:"model,omitempty"`
	Dim        int    `json:"dim,omitempty"`
	BatchSize  int    `json:"batch_size,omitempty"`
	Vision     bool   `json:"vision,omitempty"`
}

// VisualFramesSpec carries the resolved visual.frames snapshot injected by Master.
type VisualFramesSpec struct {
	MADThreshold float64 `json:"mad_threshold"`
	MaxGapSec    int     `json:"max_gap_sec"`
	ClusterTau   float64 `json:"cluster_tau"`
}

// SpriteMasterSpec carries the resolved sprite.master snapshot injected by Master.
type SpriteMasterSpec struct {
	MinIntervalSec int `json:"min_interval_sec"`
	MaxSheets      int `json:"max_sheets"`
}

// SummarySpriteSpec carries the resolved summary.sprite snapshot injected by Master.
type SummarySpriteSpec struct {
	MinIntervalSec int `json:"min_interval_sec"`
	Cols           int `json:"cols"`
	Rows           int `json:"rows"`
	MaxSheets      int `json:"max_sheets"`
}

// OutKeys holds the immutable S3 destination paths pre-allocated and staged in
// obj_gc_queue by Master before dispatching a WorkMessage (DESIGN_v2 §3.1).
type OutKeys struct {
	Video   string `json:"video,omitempty"`
	Audio   string `json:"audio,omitempty"`
	Cover   string `json:"cover,omitempty"`
	Avatar  string `json:"avatar,omitempty"`
	CC      string `json:"cc,omitempty"`
	ASR     string `json:"asr,omitempty"`
	Sprite  string `json:"sprite,omitempty"`
	Summary string `json:"summary,omitempty"`
}

// All returns every non-empty key in o.
func (o OutKeys) All() []string {
	raw := []string{o.Video, o.Audio, o.Cover, o.Avatar, o.CC, o.ASR, o.Sprite, o.Summary}
	out := make([]string, 0, len(raw))
	for _, k := range raw {
		if k != "" {
			out = append(out, k)
		}
	}
	return out
}

// Contains reports whether key is one of the pre-allocated output keys in o.
func (o OutKeys) Contains(key string) bool {
	if key == "" {
		return false
	}
	return key == o.Video || key == o.Audio || key == o.Cover || key == o.Avatar ||
		key == o.CC || key == o.ASR || key == o.Sprite || key == o.Summary
}

// WorkMessage is a self-contained compute assignment dispatched by Master to a
// stateless Worker (DESIGN_v2 §2.1, §6.3).
type WorkMessage struct {
	TraceID     string `json:"trace_id"`
	VideoItemID uint64 `json:"video_item_id"`
	GroupID     uint64 `json:"group_id"`
	TaskType    string `json:"task_type"`
	TaskID      uint64 `json:"task_id"`
	DispatchGen int64  `json:"dispatch_gen,omitempty"`
	CreatorID   uint64 `json:"creator_id"`
	Stage       string `json:"stage"`
	Attempt     int    `json:"attempt"`

	// FETCH stage inputs
	SourceURL    string         `json:"source_url,omitempty"`
	Platform     string         `json:"platform,omitempty"`
	FetchParams  map[string]any `json:"fetch_params,omitempty"`
	BiliSessdata string         `json:"bili_sessdata,omitempty"`

	// Immutable S3 asset keys resolved from video_item at dispatch time
	VideoKey  string `json:"video_key,omitempty"`
	AudioKey  string `json:"audio_key,omitempty"`
	CoverKey  string `json:"cover_key,omitempty"`
	CCKey     string `json:"cc_key,omitempty"`
	ASRKey    string `json:"asr_key,omitempty"`
	SpriteKey string `json:"sprite_key,omitempty"`

	// Pre-allocated destination keys for zero-CopyObject direct writes
	Out OutKeys `json:"out,omitempty"`

	// Item metadata needed by ASR hotwords, VISUAL clustering, or SUMMARY prompt
	CreatorName string   `json:"creator_name,omitempty"`
	Title       string   `json:"title,omitempty"`
	PartTitle   string   `json:"part_title,omitempty"`
	Description string   `json:"description,omitempty"`
	DurationSec int      `json:"duration_sec,omitempty"`
	PubTS       int64    `json:"pub_ts,omitempty"`
	Hotwords    []string `json:"hotwords,omitempty"`

	ModelSpec     *ModelSpec         `json:"model_spec,omitempty"`
	VisualFrames  *VisualFramesSpec  `json:"visual_frames,omitempty"`
	SpriteSpec    *SpriteMasterSpec  `json:"sprite_spec,omitempty"`
	SummarySprite *SummarySpriteSpec `json:"summary_sprite,omitempty"`
}

// NewTraceID correlates the dispatch chain of one record (§6.3).
func NewTraceID() string {
	var b [12]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// EventMessage carries start/progress/log/retry notifications from stateless
// Workers back to Master's CG_GO_ORCH consumer.
type EventMessage struct {
	VideoItemID uint64 `json:"video_item_id"`
	GroupID     uint64 `json:"group_id"`
	TaskID      uint64 `json:"task_id"`
	DispatchGen int64  `json:"dispatch_gen,omitempty"`
	TaskType    string `json:"task_type"`
	Kind        string `json:"kind"` // "start" | "progress" | "log" | "retry" | "heartbeat"
	Attempt     int    `json:"attempt,omitempty"`
	Pct         int    `json:"pct,omitempty"`
	Phase       string `json:"phase,omitempty"`
	Level       string `json:"level,omitempty"`
	Message     string `json:"message,omitempty"`
}

// VisualInterval is one [start_sec, end_sec] span inside a clustered visual point.
type VisualInterval struct {
	StartSec float64 `json:"start_sec"`
	EndSec   float64 `json:"end_sec"`
}

// VisualClusterPoint is serialized into tmp/{task_id}/{attempt}/visual.bin in
// UVIS v1 binary format by the VISUAL Worker and committed to Qdrant by Master.
type VisualClusterPoint struct {
	ID         string           `json:"id,omitempty"`
	Vector     []float32        `json:"vector"`
	FrameCount int              `json:"frame_count"`
	RepSec     float64          `json:"rep_sec"`
	Intervals  []VisualInterval `json:"intervals"`
}

// DoneResult carries direct-written immutable S3 keys and metadata reported by
// a stateless Worker (zero SHA-256 digests, zero CopyObject staging).
type DoneResult struct {
	DurationSec *float64 `json:"duration_sec,omitempty"`
	OwnerSpace  string   `json:"owner_space,omitempty"`
	CCState     string   `json:"cc_state,omitempty"` // "found" | "absent" | "unknown"

	VideoKey   string `json:"video_key,omitempty"`
	AudioKey   string `json:"audio_key,omitempty"`
	CoverKey   string `json:"cover_key,omitempty"`
	AvatarKey  string `json:"avatar_key,omitempty"`
	CCKey      string `json:"cc_key,omitempty"`
	ASRKey     string `json:"asr_key,omitempty"`
	SpriteKey  string `json:"sprite_key,omitempty"`
	SummaryKey string `json:"summary_key,omitempty"`

	VisualSpace  string `json:"visual_space,omitempty"`
	VisualDim    int    `json:"visual_dim,omitempty"`
	VisualTmpKey string `json:"visual_tmp_key,omitempty"`
	VisualCount  int    `json:"visual_count,omitempty"`
}

// WrittenKeys returns every non-empty persisted asset key reported in r.
func (r DoneResult) WrittenKeys() []string {
	raw := []string{r.VideoKey, r.AudioKey, r.CoverKey, r.AvatarKey, r.CCKey, r.ASRKey, r.SpriteKey, r.SummaryKey}
	out := make([]string, 0, len(raw))
	for _, k := range raw {
		if k != "" {
			out = append(out, k)
		}
	}
	return out
}

type DoneMessage struct {
	VideoItemID uint64     `json:"video_item_id"`
	TaskID      uint64     `json:"task_id"`
	DispatchGen int64      `json:"dispatch_gen,omitempty"`
	TaskType    string     `json:"task_type"`
	Error       string     `json:"error,omitempty"`
	Result      DoneResult `json:"result,omitempty"`
}

// Publisher is the transport seam shared by Master and stateless Workers.
type Publisher interface {
	PublishWork(ctx context.Context, msg WorkMessage) error
	PublishWorkDelayed(ctx context.Context, msg WorkMessage, delay time.Duration) error
	PublishEvent(ctx context.Context, msg EventMessage) error
	PublishDone(ctx context.Context, msg DoneMessage) error
}

type NoopPublisher struct{}

func (NoopPublisher) PublishWork(context.Context, WorkMessage) error { return nil }
func (NoopPublisher) PublishWorkDelayed(context.Context, WorkMessage, time.Duration) error {
	return nil
}
func (NoopPublisher) PublishEvent(context.Context, EventMessage) error { return nil }
func (NoopPublisher) PublishDone(context.Context, DoneMessage) error   { return nil }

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
	tag := TagForType(msg.TaskType)
	if tag == "" {
		return fmt.Errorf("unknown task_type %q", msg.TaskType)
	}
	return p.send(ctx, Topic, tag, msg, fmt.Sprintf("%d:%s", msg.VideoItemID, tag), 0)
}

func (p *RocketPublisher) PublishWorkDelayed(ctx context.Context, msg WorkMessage, delay time.Duration) error {
	tag := TagForType(msg.TaskType)
	if tag == "" {
		return fmt.Errorf("unknown task_type %q", msg.TaskType)
	}
	return p.send(ctx, RetryTopic, tag, msg, fmt.Sprintf("%d:%s", msg.VideoItemID, tag), delay)
}

func (p *RocketPublisher) PublishEvent(ctx context.Context, msg EventMessage) error {
	return p.send(ctx, Topic, TagEvent, msg, fmt.Sprintf("%d:%s", msg.VideoItemID, msg.TaskType), 0)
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

// RenewMessageLease extends mv's invisible duration while preserving the
// previous receipt handle if the RPC fails or returns an empty handle
// (rocketmq-clients/golang/v5 overwrites mv.ReceiptHandle = "" when resp != nil && err != nil).
func RenewMessageLease(c rmq.SimpleConsumer, mv *rmq.MessageView, d time.Duration) error {
	if mv == nil {
		return fmt.Errorf("renew lease: nil message view")
	}
	prev := mv.GetReceiptHandle()
	err := c.ChangeInvisibleDuration(mv, d)
	if err != nil || mv.GetReceiptHandle() == "" {
		mv.ReceiptHandle = prev
		return err
	}
	return nil
}
