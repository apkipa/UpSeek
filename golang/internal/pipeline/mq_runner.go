package pipeline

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

	"upseek/internal/orchestrator"
	"upseek/internal/queue"
	"upseek/internal/retry"
	"upseek/internal/tasks"
)

// RunMQ starts one SimpleConsumer per stage group plus the orchestration
// consumer. Claiming stays CAS on the task row, so duplicate deliveries are
// harmless; ACK happens only after TASK_DONE is published.
func (d *Dispatcher) RunMQ(ctx context.Context, endpoint, accessKey, secretKey string) {
	rmq.EnableSsl = false

	stages := []struct{ group, filter string }{
		{"CG_GO_MEDIA", queue.TagMedia + "||" + queue.TagFrames},
		{"CG_GO_ASR", queue.TagASR},
		{"CG_GO_INDEX", queue.TagIndex},
		{"CG_GO_VISUAL", queue.TagVisual},
		{"CG_GO_SUMMARY", queue.TagSummary},
	}
	for _, s := range stages {
		go d.consume(ctx, endpoint, accessKey, secretKey, s.group, s.filter, d.handleWork)
	}
	go d.consume(ctx, endpoint, accessKey, secretKey, "CG_GO_ORCH", queue.TagDone, d.handleDone)
	go d.runDLQ(ctx, endpoint, accessKey, secretKey)
}

// runDLQ retries the DLQ consumer: %DLQ% topics only exist after the first
// exhausted message, and a subscription group may be provisioned later.
func (d *Dispatcher) runDLQ(ctx context.Context, endpoint, accessKey, secretKey string) {
	for ctx.Err() == nil {
		d.consumeDLQ(ctx, endpoint, accessKey, secretKey)
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Minute):
		}
	}
}

// deadLetterGroups are the consumer groups whose DLQ topics get drained. The
// orchestration group is included too: a TASK_DONE event that exhausts its
// redeliveries leaves the row RUNNING, so it needs the same verdict (§3.1.4③).
var deadLetterGroups = []string{
	"CG_GO_MEDIA", "CG_GO_ASR", "CG_GO_INDEX", "CG_GO_VISUAL", "CG_GO_SUMMARY", "CG_GO_ORCH",
}

// consumeDLQ turns redelivery exhaustion into a task verdict. A message in
// %DLQ%<group> has already been retried past maxReceiveCount, so leaving the row
// PENDING/RUNNING would block the record forever (§3.1.4③).
func (d *Dispatcher) consumeDLQ(ctx context.Context, endpoint, accessKey, secretKey string) {
	topics := make(map[string]*rmq.FilterExpression, len(deadLetterGroups))
	for _, group := range deadLetterGroups {
		topics["%DLQ%"+group] = rmq.NewFilterExpression("*")
	}
	c, err := rmq.NewSimpleConsumer(&rmq.Config{
		Endpoint:      endpoint,
		ConsumerGroup: "CG_GO_DLQ",
		Credentials:   &credentials.SessionCredentials{AccessKey: accessKey, AccessSecret: secretKey},
	},
		rmq.WithSimpleAwaitDuration(10*time.Second),
		rmq.WithSimpleSubscriptionExpressions(topics),
	)
	if err != nil {
		slog.Error("mq dlq consumer init", "err", err)
		return
	}
	if err := c.Start(); err != nil {
		slog.Error("mq dlq consumer start", "err", err)
		return
	}
	defer func() { _ = c.GracefulStop() }()
	slog.Info("mq dlq consumer started", "topics", len(topics))

	for ctx.Err() == nil {
		mvs, err := c.Receive(ctx, 1, 2*time.Minute)
		if err != nil {
			continue
		}
		for _, mv := range mvs {
			if err := d.handleDeadLetter(ctx, mv.GetBody()); err != nil {
				slog.Error("mq dlq handler", "err", err)
				continue
			}
			_ = c.Ack(ctx, mv)
		}
	}
}

// handleDeadLetter accepts either message shape: work messages and completion
// messages both carry the task id.
func (d *Dispatcher) handleDeadLetter(ctx context.Context, body []byte) error {
	var envelope struct {
		TaskID uint64 `json:"task_id"`
	}
	if err := json.Unmarshal(body, &envelope); err != nil {
		slog.Error("mq dead letter discarded", "err", err, "body_len", len(body))
		return nil
	}
	if envelope.TaskID == 0 {
		slog.Error("mq dead letter discarded", "reason", "no task_id", "body_len", len(body))
		return nil
	}
	if err := d.orch.FailTask(ctx, envelope.TaskID, "dead_letter"); err != nil {
		return fmt.Errorf("handleDeadLetter: %w", err)
	}
	d.publish(d.taskVideo(ctx, envelope.TaskID))
	return nil
}

// taskVideo resolves the owner of a task for the SSE progress ping.
func (d *Dispatcher) taskVideo(ctx context.Context, taskID uint64) uint64 {
	var videoID uint64
	_ = d.db.QueryRowContext(ctx, "SELECT video_item_id FROM video_task WHERE id = ?", taskID).Scan(&videoID)
	return videoID
}

func (d *Dispatcher) consume(ctx context.Context, endpoint, accessKey, secretKey, group, filter string,
	handler func(context.Context, []byte) error) {

	c, err := rmq.NewSimpleConsumer(&rmq.Config{
		Endpoint:      endpoint,
		ConsumerGroup: group,
		Credentials:   &credentials.SessionCredentials{AccessKey: accessKey, AccessSecret: secretKey},
	},
		rmq.WithSimpleAwaitDuration(10*time.Second),
		rmq.WithSimpleSubscriptionExpressions(map[string]*rmq.FilterExpression{
			queue.Topic:      rmq.NewFilterExpression(filter),
			queue.RetryTopic: rmq.NewFilterExpression(filter),
		}),
	)
	if err != nil {
		slog.Error("mq consumer init", "group", group, "err", err)
		return
	}
	if err := c.Start(); err != nil {
		slog.Error("mq consumer start", "group", group, "err", err)
		return
	}
	defer func() { _ = c.GracefulStop() }()
	slog.Info("mq consumer started", "group", group, "filter", filter)

	for ctx.Err() == nil {
		mvs, err := c.Receive(ctx, 1, 2*time.Minute)
		if err != nil {
			continue
		}
		for _, mv := range mvs {
			stop := d.renewLease(ctx, c, mv, group)
			herr := handler(ctx, mv.GetBody())
			stop()
			if herr != nil {
				slog.Error("mq handler failed, left unacked", "group", group, "err", herr)
				continue
			}
			_ = c.Ack(ctx, mv)
		}
	}
}

// leaseDuration is renewed every renewalInterval while one delivery is being
// processed, so a long VISUAL/ASR batch never loses its POP lease (§3.1②).
const (
	leaseDuration   = 2 * time.Minute
	renewalInterval = 20 * time.Second
	// leaseSafety is the age below which a heartbeat proves the original
	// delivery is still alive. Between this and leaseDuration the duplicate
	// is left unacked once so the next redelivery can take over if the
	// original died just after its last heartbeat.
	leaseSafety = leaseDuration - renewalInterval
)

// renewLease keeps one POP delivery invisible until the returned stop func runs.
func messageTaskID(body []byte) uint64 {
	var envelope struct {
		TaskID uint64 `json:"task_id"`
	}
	if json.Unmarshal(body, &envelope) != nil {
		return 0
	}
	return envelope.TaskID
}

func (d *Dispatcher) renewLease(ctx context.Context, c rmq.SimpleConsumer, mv *rmq.MessageView, group string) func() {
	done := make(chan struct{})
	var once sync.Once
	go func() {
		t := time.NewTicker(renewalInterval)
		defer t.Stop()
		for {
			select {
			case <-done:
				return
			case <-ctx.Done():
				return
			case <-t.C:
				if err := c.ChangeInvisibleDuration(mv, leaseDuration); err != nil {
					slog.Warn("mq renew lease", "group", group, "err", err)
				} else {
					once.Do(func() { slog.Info("mq lease renewed for long delivery", "group", group) })
				}
				// The DB heartbeat lets a duplicate delivery distinguish a live
				// worker from a dead one; the broker lease alone cannot be read
				// from the task row (§3.1②). Keep it independent of a transient
				// broker-side renewal error.
				if id := messageTaskID(mv.GetBody()); id != 0 {
					if _, err := d.db.ExecContext(ctx,
						"UPDATE video_task SET updated_at = NOW(3) WHERE id = ? AND status = ?",
						id, tasks.StatusRunning); err != nil {
						slog.Warn("mq task heartbeat", "group", group, "task_id", id, "err", err)
					}
				}
			}
		}
	}()
	return func() { close(done) }
}

// handleWork claims the row and runs the stage worker. The completion event is
// published before the message is acknowledged.
func (d *Dispatcher) handleWork(ctx context.Context, body []byte) error {
	var wm queue.WorkMessage
	if err := json.Unmarshal(body, &wm); err != nil {
		slog.Error("mq work message discarded", "err", err, "body_len", len(body))
		return nil
	}
	if wm.TaskID == 0 {
		// Nothing can be done for a body with no task id, so it is acked; the
		// record is what keeps the drop visible.
		slog.Error("mq work message discarded", "reason", "no task_id", "body_len", len(body))
		return nil
	}

	res, err := d.db.ExecContext(ctx,
		"UPDATE video_task SET status = ?, updated_at = NOW(3) WHERE id = ? AND status = ?",
		tasks.StatusRunning, wm.TaskID, tasks.StatusPending)
	if err != nil {
		return fmt.Errorf("handleWork: %w", err)
	}
	claimed, _ := res.RowsAffected()

	row, err := tasks.GetByID(ctx, d.db, wm.TaskID, false)
	if err != nil {
		// A database error is not "the row is gone": leave the message unacked
		// so the lease redelivers it instead of losing the task (§4.5③).
		return fmt.Errorf("handleWork: load task %d: %w", wm.TaskID, err)
	}
	if row == nil {
		return nil
	}
	if claimed == 0 {
		// A duplicate delivery is only safe to take over after the previous
		// holder stopped heartbeating. renewLease refreshes updated_at while a
		// worker is alive, so an active task is left unacked for a later
		// redelivery instead of being run twice (§3.1②).
		if row.Status != tasks.StatusRunning {
			return nil
		}
		if age := time.Since(row.UpdatedAt); age < leaseDuration {
			if age < leaseSafety {
				// A fresh heartbeat proves the holder is alive: this is a
				// duplicate, not a dead lease. ACK it so redelivery cannot
				// exhaust the DLQ budget and kill the active task.
				slog.Warn("mq duplicate delivery ignored", "task_id", row.ID, "lease_age_ms", age.Milliseconds(), "trace_id", wm.TraceID)
				return nil
			}
			return fmt.Errorf("mq: task %d lease boundary (%s old), awaiting redelivery", row.ID, age.Round(time.Second))
		}
		slog.Info("mq takeover of running task", "task_id", row.ID, "type", row.Type, "trace_id", wm.TraceID)
	}
	d.publish(row.VideoItemID)

	taskCtx, cancelTask := d.taskContext(ctx, row.ID)
	out, werr := d.runWorker(taskCtx, row)
	cancelTask()
	dm := queue.DoneMessage{
		VideoItemID: row.VideoItemID,
		TaskID:      row.ID,
		TaskType:    row.Type,
		Result:      queue.DoneResult{DurationSec: out.DurationSec},
	}
	if werr != nil {
		if delay, ok := retry.Delay(werr); ok && wm.Attempt < maxWorkAttempts {
			next := wm.Attempt + 1
			res, uerr := d.db.ExecContext(ctx,
				"UPDATE video_task SET status = ?, retry_count = ?, error_msg = ?, updated_at = NOW(3) WHERE id = ? AND status = ?",
				tasks.StatusPending, next, trimErrText(werr.Error()), wm.TaskID, tasks.StatusRunning)
			if uerr == nil {
				if n, _ := res.RowsAffected(); n == 1 {
					wm.Attempt = next
					if perr := d.pub.PublishWorkDelayed(ctx, wm, delay); perr == nil {
						slog.Warn("mq task requeued", "task_id", wm.TaskID, "type", wm.TaskType, "delay_ms", delay.Milliseconds(), "attempt", next, "err", werr, "trace_id", wm.TraceID)
						d.publish(row.VideoItemID)
						return nil
					} else {
						slog.Error("mq requeue failed", "task_id", wm.TaskID, "err", perr, "trace_id", wm.TraceID)
						// The row is PENDING again; fail it through the same
						// video-locked settlement path so descendants do not
						// wait on a task that can never be delivered.
						if ferr := d.orch.FailPendingTask(ctx, wm.TaskID, "retry_publish_failed: "+perr.Error()); ferr != nil {
							return ferr
						}
						d.publish(row.VideoItemID)
						return nil
					}
				}
			}
		}
		dm.Error = werr.Error()
	}
	return d.pub.PublishDone(ctx, dm)
}

// maxWorkAttempts bounds application-level retries for 429/-352 backoff.
const maxWorkAttempts = 5

func trimErrText(s string) string {
	if len(s) > 480 {
		return s[:480]
	}
	return s
}

func (d *Dispatcher) handleDone(ctx context.Context, body []byte) error {
	var dm queue.DoneMessage
	if err := json.Unmarshal(body, &dm); err != nil {
		slog.Error("mq done message discarded", "err", err, "body_len", len(body))
		return nil
	}
	if dm.TaskID == 0 {
		// Without a task id the completion cannot be applied; log it rather
		// than acking a mistake into silence.
		slog.Error("mq done message discarded", "reason", "no task_id", "body_len", len(body))
		return nil
	}
	var taskErr error
	if dm.Error != "" {
		taskErr = errors.New(dm.Error)
	}
	res := orchestrator.Result{DurationSec: dm.Result.DurationSec}
	if err := d.orch.Close(ctx, dm.TaskID, taskErr, res); err != nil {
		return fmt.Errorf("handleDone: %w", err)
	}
	d.publish(dm.VideoItemID)
	if dm.Error == "" && dm.TaskType == tasks.TypeVisual {
		if space := d.payloadValue(ctx, dm.TaskID, "space"); space != "" {
			d.cleanupVisual(ctx, dm.VideoItemID, dm.TaskID, space)
		}
	}
	return nil
}
