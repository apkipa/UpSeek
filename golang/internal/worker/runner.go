// Package worker implements UpSeek's stateless compute plane (FETCH, DEMUX, ASR,
// SPRITE, VISUAL, SUMMARY). It has zero dependencies on MySQL, Redis, ES, or
// Qdrant: all inputs arrive in queue.WorkMessage + immutable S3 keys, and outputs
// write directly to pre-allocated OutKeys (plus tmp/{task_id}/ for VISUAL) before
// reporting via queue.DoneMessage (DESIGN_v2 §2.1, §3.1, §3.4).
package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	rmq "github.com/apache/rocketmq-clients/golang/v5"
	"github.com/apache/rocketmq-clients/golang/v5/credentials"

	"upseek/internal/blob"
	"upseek/internal/extractor"
	"upseek/internal/queue"
	"upseek/internal/retry"
)

const (
	typeFetch   = "FETCH"
	typeDemux   = "DEMUX"
	typeASR     = "ASR"
	typeSprite  = "SPRITE"
	typeVisual  = "VISUAL"
	typeSummary = "SUMMARY"

	maxWorkAttempts = 5
	leaseDuration   = 2 * time.Minute
	renewalInterval = 20 * time.Second
)

var errTaskCancelled = errors.New("task cancelled")

// Runner executes stateless compute stages from either an in-process
// MemoryTransport or RocketMQ SimpleConsumers.
type Runner struct {
	blob       *blob.Client
	pub        queue.Publisher
	extractors *extractor.Registry
}

func New(bl *blob.Client, pub queue.Publisher, extractors *extractor.Registry) *Runner {
	if pub == nil {
		pub = queue.NoopPublisher{}
	}
	return &Runner{blob: bl, pub: pub, extractors: extractors}
}

func (r *Runner) emitStart(ctx context.Context, wm queue.WorkMessage) {
	attempt := wm.Attempt + 1
	_ = r.pub.PublishEvent(ctx, queue.EventMessage{
		VideoItemID: wm.VideoItemID,
		GroupID:     wm.GroupID,
		TaskID:      wm.TaskID,
		DispatchGen: wm.DispatchGen,
		TaskType:    wm.TaskType,
		Kind:        "start",
		Pct:         1,
		Phase:       fmt.Sprintf("第 %d 次执行", attempt),
		Level:       "info",
		Message:     fmt.Sprintf("任务开始（第 %d 次）", attempt),
	})
}

func (r *Runner) emitProgress(ctx context.Context, wm queue.WorkMessage, pct int, phase string) {
	_ = r.pub.PublishEvent(ctx, queue.EventMessage{
		VideoItemID: wm.VideoItemID,
		GroupID:     wm.GroupID,
		TaskID:      wm.TaskID,
		DispatchGen: wm.DispatchGen,
		TaskType:    wm.TaskType,
		Kind:        "progress",
		Pct:         pct,
		Phase:       phase,
	})
}

func (r *Runner) emitLog(ctx context.Context, wm queue.WorkMessage, level, message string) {
	_ = r.pub.PublishEvent(ctx, queue.EventMessage{
		VideoItemID: wm.VideoItemID,
		GroupID:     wm.GroupID,
		TaskID:      wm.TaskID,
		DispatchGen: wm.DispatchGen,
		TaskType:    wm.TaskType,
		Kind:        "log",
		Level:       level,
		Message:     message,
	})
}

func (r *Runner) emitRetry(ctx context.Context, wm queue.WorkMessage, nextAttempt int, delay time.Duration, err error) {
	_ = r.pub.PublishEvent(ctx, queue.EventMessage{
		VideoItemID: wm.VideoItemID,
		GroupID:     wm.GroupID,
		TaskID:      wm.TaskID,
		DispatchGen: wm.DispatchGen,
		TaskType:    wm.TaskType,
		Kind:        "retry",
		Attempt:     nextAttempt,
		Pct:         5,
		Phase:       fmt.Sprintf("等待重试（%s）", delay),
		Level:       "warn",
		Message:     fmt.Sprintf("阶段限流/暂态错误（%s），将在 %s 后进行第 %d 次重试", trimErrText(err.Error()), delay, nextAttempt),
	})
}

// isCancelled checks whether Master placed a cooperative stop/cancel tombstone
// at tmp/cancel/{task_id}/{dispatch_gen} in S3.
func (r *Runner) isCancelled(ctx context.Context, taskID uint64, dispatchGen int64) bool {
	if r.blob == nil || taskID == 0 {
		return false
	}
	hctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	_, err := r.blob.Head(hctx, blob.TmpCancelKey(taskID, dispatchGen))
	return err == nil
}

func (r *Runner) watchCancel(ctx context.Context, taskID uint64, dispatchGen int64) (context.Context, context.CancelFunc) {
	taskCtx, cancel := context.WithCancel(ctx)
	if r.blob == nil || taskID == 0 {
		return taskCtx, cancel
	}
	go func() {
		t := time.NewTicker(2 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-taskCtx.Done():
				return
			case <-t.C:
				if r.isCancelled(ctx, taskID, dispatchGen) {
					cancel()
					return
				}
			}
		}
	}()
	return taskCtx, cancel
}

func (r *Runner) dispatchStage(ctx context.Context, wm queue.WorkMessage) (queue.DoneResult, error) {
	if r.isCancelled(ctx, wm.TaskID, wm.DispatchGen) {
		return queue.DoneResult{}, errTaskCancelled
	}
	switch wm.TaskType {
	case typeFetch:
		return r.runMediaFetch(ctx, wm)
	case typeDemux:
		return r.runMediaDemux(ctx, wm)
	case typeASR:
		return r.runASR(ctx, wm)
	case typeSprite:
		return r.runSprite(ctx, wm)
	case typeVisual:
		return r.runVisual(ctx, wm)
	case typeSummary:
		return r.runSummary(ctx, wm)
	default:
		return queue.DoneResult{}, fmt.Errorf("unknown worker task_type %q", wm.TaskType)
	}
}

// Process executes one WorkMessage end-to-end and publishes a terminal
// TASK_DONE verdict. Delayed retries require a transport requeue callback
// (see RunMQ / RunMemory).
func (r *Runner) Process(ctx context.Context, wm queue.WorkMessage) error {
	return r.processWithRequeue(ctx, wm, nil)
}

func (r *Runner) processWithRequeue(ctx context.Context, wm queue.WorkMessage, requeue func(time.Duration) error) error {
	if wm.TaskID == 0 {
		slog.Error("worker discarded message without task_id")
		return nil
	}
	start := time.Now()
	if r.isCancelled(ctx, wm.TaskID, wm.DispatchGen) {
		slog.Info("worker task skipped (cancelled)", "task_id", wm.TaskID, "gen", wm.DispatchGen, "type", wm.TaskType, "trace_id", wm.TraceID)
		return nil
	}

	r.emitStart(ctx, wm)
	taskCtx, cancelTask := r.watchCancel(ctx, wm.TaskID, wm.DispatchGen)
	res, werr := r.dispatchStage(taskCtx, wm)
	cancelTask()

	// Process shutdown (SIGINT/SIGTERM): leave the broker message unacked so
	// another worker or restart picks it up instead of recording a permanent error.
	if ctx.Err() != nil {
		return ctx.Err()
	}

	durMs := time.Since(start).Milliseconds()
	if werr != nil && (errors.Is(werr, errTaskCancelled) || r.isCancelled(ctx, wm.TaskID, wm.DispatchGen)) {
		if r.blob != nil {
			_ = r.blob.DeletePrefix(ctx, blob.TmpAttemptPrefix(wm.TaskID, wm.DispatchGen, wm.Attempt))
		}
		slog.Info("worker task cancelled", "task_id", wm.TaskID, "gen", wm.DispatchGen, "type", wm.TaskType, "attempt", wm.Attempt, "dur_ms", durMs, "trace_id", wm.TraceID)
		return nil
	}

	if werr != nil {
		if r.blob != nil {
			_ = r.blob.DeletePrefix(ctx, blob.TmpAttemptPrefix(wm.TaskID, wm.DispatchGen, wm.Attempt))
		}
		if delay, ok := retry.Delay(werr); ok && wm.Attempt < maxWorkAttempts && requeue != nil {
			next := wm.Attempt + 1
			if perr := requeue(delay); perr == nil {
				r.emitRetry(ctx, wm, next, delay, werr)
				slog.Warn("worker task requeued", "task_id", wm.TaskID, "gen", wm.DispatchGen, "type", wm.TaskType, "delay_ms", delay.Milliseconds(), "attempt", next, "dur_ms", durMs, "err", werr, "trace_id", wm.TraceID)
				return nil
			} else {
				slog.Error("worker delayed requeue failed", "task_id", wm.TaskID, "gen", wm.DispatchGen, "type", wm.TaskType, "err", perr, "trace_id", wm.TraceID)
				werr = fmt.Errorf("%w (requeue failed: %v)", werr, perr)
			}
		}
		slog.Error("worker task failed", "task_id", wm.TaskID, "gen", wm.DispatchGen, "type", wm.TaskType, "attempt", wm.Attempt, "dur_ms", durMs, "err", werr, "trace_id", wm.TraceID)
		return r.pub.PublishDone(ctx, queue.DoneMessage{
			VideoItemID: wm.VideoItemID,
			TaskID:      wm.TaskID,
			DispatchGen: wm.DispatchGen,
			TaskType:    wm.TaskType,
			Error:       werr.Error(),
		})
	}

	r.emitProgress(ctx, wm, 99, "提交阶段产物")
	if err := r.pub.PublishDone(ctx, queue.DoneMessage{
		VideoItemID: wm.VideoItemID,
		TaskID:      wm.TaskID,
		DispatchGen: wm.DispatchGen,
		TaskType:    wm.TaskType,
		Result:      res,
	}); err != nil {
		return err
	}
	slog.Info("worker task done", "task_id", wm.TaskID, "gen", wm.DispatchGen, "type", wm.TaskType, "attempt", wm.Attempt, "dur_ms", durMs, "trace_id", wm.TraceID)
	return nil
}

// RunMemory starts per-stage worker goroutines reading from an in-process
// MemoryTransport.
func (r *Runner) RunMemory(ctx context.Context, mem *queue.MemoryTransport) {
	if mem == nil {
		return
	}
	stages := []struct {
		taskType string
		workers  int
	}{
		{typeFetch, 2},
		{typeDemux, 2},
		{typeASR, 1},
		{typeSprite, 2},
		{typeVisual, 1},
		{typeSummary, 2},
	}
	for _, st := range stages {
		ch := mem.WorkChan(st.taskType)
		if ch == nil {
			continue
		}
		for range st.workers {
			go func(c <-chan queue.WorkMessage) {
				for {
					select {
					case <-ctx.Done():
						return
					case wm, ok := <-c:
						if !ok {
							return
						}
						if err := r.processWithRequeue(ctx, wm, func(delay time.Duration) error {
							nextMsg := wm
							nextMsg.Attempt = wm.Attempt + 1
							return mem.RequeueWorkAfter(ctx, nextMsg, delay)
						}); err != nil {
							slog.Error("in-process worker failed to report", "task_id", wm.TaskID, "type", wm.TaskType, "err", err)
						}
					}
				}
			}(ch)
		}
	}
}

// RunMQ starts one RocketMQ SimpleConsumer per compute stage (CG_GO_FETCH,
// CG_GO_DEMUX, CG_GO_ASR, CG_GO_VISUAL, CG_GO_SUMMARY).
func (r *Runner) RunMQ(ctx context.Context, endpoint, accessKey, secretKey string) {
	rmq.EnableSsl = false
	stages := []struct {
		group  string
		filter string
	}{
		{queue.GroupFetch, queue.TagFetch},
		{queue.GroupDemux, queue.TagDemux},
		{queue.GroupASR, queue.TagASR},
		{queue.GroupSprite, queue.TagSprite},
		{queue.GroupVisual, queue.TagVisual},
		{queue.GroupSummary, queue.TagSummary},
	}
	for _, st := range stages {
		go r.runStageConsumer(ctx, endpoint, accessKey, secretKey, st.group, st.filter)
	}
}

func (r *Runner) runStageConsumer(ctx context.Context, endpoint, accessKey, secretKey, group, filter string) {
	for ctx.Err() == nil {
		r.consumeStageOnce(ctx, endpoint, accessKey, secretKey, group, filter)
		select {
		case <-ctx.Done():
			return
		case <-time.After(5 * time.Second):
		}
	}
}

func (r *Runner) consumeStageOnce(ctx context.Context, endpoint, accessKey, secretKey, group, filter string) {
	c, err := rmq.NewSimpleConsumer(&rmq.Config{
		Endpoint:      endpoint,
		ConsumerGroup: group,
		Credentials:   &credentials.SessionCredentials{AccessKey: accessKey, AccessSecret: secretKey},
	},
		rmq.WithSimpleAwaitDuration(10*time.Second),
		rmq.WithSimpleSubscriptionExpressions(map[string]*rmq.FilterExpression{
			queue.Topic: rmq.NewFilterExpression(filter),
		}),
	)
	if err != nil {
		slog.Error("mq worker consumer init", "group", group, "err", err)
		return
	}
	if err := c.Start(); err != nil {
		slog.Error("mq worker consumer start", "group", group, "err", err)
		return
	}
	defer func() { _ = c.GracefulStop() }()
	slog.Info("mq worker consumer started", "group", group, "filter", filter)

	// TODO(worker-concurrency): Each stage group currently consumes 1 message at a time.
	// Single-slot serialization is intentional for GPU-bound ASR/VISUAL stages, whereas
	// I/O-bound FETCH/SPRITE could use per-stage concurrency > 1 if bulk ingest latency
	// matters (in practice external platform rate limits and scaling extra worker replicas
	// usually make per-stage concurrency low priority).
	for ctx.Err() == nil {
		mvs, err := c.Receive(ctx, 1, leaseDuration)
		if err != nil {
			continue
		}
		for _, mv := range mvs {
			var wm queue.WorkMessage
			if err := json.Unmarshal(mv.GetBody(), &wm); err != nil {
				slog.Error("mq work message discarded", "group", group, "err", err, "body_len", len(mv.GetBody()))
				_ = c.Ack(ctx, mv)
				continue
			}
			// RocketMQ 5.x POP deliveryAttempt is 1-based; align 0-based wm.Attempt
			// so tmp/{task_id}/{gen}/{attempt}/ isolation and retry logs stay intact
			// across native ChangeInvisibleDuration backoff redeliveries.
			if da := int(mv.GetDeliveryAttempt()) - 1; da > wm.Attempt {
				wm.Attempt = da
			}
			stop := r.renewWorkLease(ctx, c, mv, group, wm)
			requeued := false
			perr := r.processWithRequeue(ctx, wm, func(delay time.Duration) error {
				// Stop and join the lease-renewal goroutine before setting backoff
				// invisible duration so no racing renewal tick can overwrite it.
				stop()
				if err := queue.RenewMessageLease(c, mv, delay); err != nil {
					return err
				}
				requeued = true
				return nil
			})
			stop()
			if requeued {
				// Leave unacked so Broker POP Revive redelivers via %RETRY% after delay.
				continue
			}
			if perr != nil {
				slog.Error("mq worker process error, left unacked", "group", group, "task_id", wm.TaskID, "err", perr)
				continue
			}
			_ = c.Ack(ctx, mv)
		}
	}
}

func (r *Runner) renewWorkLease(ctx context.Context, c rmq.SimpleConsumer, mv *rmq.MessageView, group string, wm queue.WorkMessage) func() {
	done := make(chan struct{})
	var (
		once     sync.Once
		stopOnce sync.Once
		wg       sync.WaitGroup
	)
	wg.Add(1)
	go func() {
		defer wg.Done()
		t := time.NewTicker(renewalInterval)
		defer t.Stop()
		ticks := 0
		for {
			select {
			case <-done:
				return
			case <-ctx.Done():
				return
			case <-t.C:
				ticks++
				if err := queue.RenewMessageLease(c, mv, leaseDuration); err != nil {
					slog.Warn("mq renew lease", "group", group, "task_id", wm.TaskID, "err", err)
				} else {
					once.Do(func() { slog.Info("mq lease renewed for long delivery", "group", group, "task_id", wm.TaskID) })
				}
				// Periodically emit a heartbeat event every ~1m so Master refreshes
				// video_task.updated_at for multi-hour stages without overwriting UI progress.
				if ticks%3 == 0 && wm.TaskID != 0 {
					_ = r.pub.PublishEvent(ctx, queue.EventMessage{
						VideoItemID: wm.VideoItemID,
						GroupID:     wm.GroupID,
						TaskID:      wm.TaskID,
						DispatchGen: wm.DispatchGen,
						TaskType:    wm.TaskType,
						Kind:        "heartbeat",
					})
				}
			}
		}
	}()
	return func() {
		stopOnce.Do(func() { close(done) })
		wg.Wait()
	}
}

func trimErrText(s string) string {
	if len(s) > 480 {
		return s[:480]
	}
	return s
}
