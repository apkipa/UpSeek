package orchestrator

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"sync"
	"time"

	rmq "github.com/apache/rocketmq-clients/golang/v5"
	"github.com/apache/rocketmq-clients/golang/v5/credentials"

	"upseek/internal/queue"
)

const (
	orchLeaseDuration   = 2 * time.Minute
	orchRenewalInterval = 20 * time.Second
)

// RunMemory consumes Worker events and completion verdicts from an in-process
// MemoryTransport (used when dispatch.in_process=true).
func (s *Service) RunMemory(ctx context.Context, mem *queue.MemoryTransport) {
	if mem == nil {
		return
	}
	for range 2 {
		go s.consumeMemoryLoop(ctx, mem)
	}
}

func (s *Service) consumeMemoryLoop(ctx context.Context, mem *queue.MemoryTransport) {
	events := mem.EventChan()
	dones := mem.DoneChan()
	for {
		// Drain pending events first so start/progress logs emitted immediately
		// before PublishDone land before Close settles the row.
		select {
		case <-ctx.Done():
			return
		case evt, ok := <-events:
			if !ok {
				return
			}
			if err := s.HandleEvent(ctx, evt); err != nil {
				slog.Warn("in-process event handler", "task_id", evt.TaskID, "kind", evt.Kind, "err", err)
			}
			continue
		default:
		}

		select {
		case <-ctx.Done():
			return
		case evt, ok := <-events:
			if !ok {
				return
			}
			if err := s.HandleEvent(ctx, evt); err != nil {
				slog.Warn("in-process event handler", "task_id", evt.TaskID, "kind", evt.Kind, "err", err)
			}
		case dm, ok := <-dones:
			if !ok {
				return
			}
			if err := s.Close(ctx, dm); err != nil {
				slog.Error("in-process close failed, retrying", "task_id", dm.TaskID, "type", dm.TaskType, "err", err)
				go func(msg queue.DoneMessage) {
					for attempt := 1; attempt <= 5 && ctx.Err() == nil; attempt++ {
						select {
						case <-ctx.Done():
							return
						case <-time.After(time.Duration(attempt) * time.Second):
						}
						if cerr := s.Close(ctx, msg); cerr == nil {
							return
						}
					}
					_ = s.FailTaskWithGen(ctx, msg.TaskID, msg.DispatchGen, "close_failed")
				}(dm)
			}
		}
	}
}

// RunMQ starts Master's CG_GO_ORCH consumer (handling TASK_EVENT and TASK_DONE)
// plus the CG_GO_DLQ dead-letter consumer.
func (s *Service) RunMQ(ctx context.Context, endpoint, accessKey, secretKey string) {
	rmq.EnableSsl = false
	go s.runOrchLoop(ctx, endpoint, accessKey, secretKey)
	go s.runDLQLoop(ctx, endpoint, accessKey, secretKey)
}

func (s *Service) runOrchLoop(ctx context.Context, endpoint, accessKey, secretKey string) {
	filter := queue.TagDone + "||" + queue.TagEvent
	for ctx.Err() == nil {
		s.consumeOrchOnce(ctx, endpoint, accessKey, secretKey, filter)
		select {
		case <-ctx.Done():
			return
		case <-time.After(5 * time.Second):
		}
	}
}

func (s *Service) consumeOrchOnce(ctx context.Context, endpoint, accessKey, secretKey, filter string) {
	c, err := rmq.NewSimpleConsumer(&rmq.Config{
		Endpoint:      endpoint,
		ConsumerGroup: queue.GroupOrch,
		Credentials:   &credentials.SessionCredentials{AccessKey: accessKey, AccessSecret: secretKey},
	},
		rmq.WithSimpleAwaitDuration(10*time.Second),
		rmq.WithSimpleSubscriptionExpressions(map[string]*rmq.FilterExpression{
			queue.Topic: rmq.NewFilterExpression(filter),
		}),
	)
	if err != nil {
		slog.Error("mq orch consumer init", "err", err)
		return
	}
	if err := c.Start(); err != nil {
		slog.Error("mq orch consumer start", "err", err)
		return
	}
	defer func() { _ = c.GracefulStop() }()
	slog.Info("mq orch consumer started", "group", queue.GroupOrch, "filter", filter)

	for ctx.Err() == nil {
		mvs, err := c.Receive(ctx, 4, orchLeaseDuration)
		if err != nil {
			continue
		}
		for _, mv := range mvs {
			stop := renewOrchLease(ctx, c, mv)
			herr := s.handleOrchMessage(ctx, mv.GetTag(), mv.GetBody())
			stop()
			if herr != nil {
				slog.Error("mq orch handler failed, left unacked", "err", herr)
				continue
			}
			_ = c.Ack(ctx, mv)
		}
	}
}

func (s *Service) handleOrchMessage(ctx context.Context, tag *string, body []byte) error {
	if tag != nil && *tag == queue.TagEvent {
		var evt queue.EventMessage
		if err := json.Unmarshal(body, &evt); err != nil {
			slog.Error("mq event message discarded", "err", err, "body_len", len(body))
			return nil
		}
		if err := s.HandleEvent(ctx, evt); err != nil {
			// Best-effort telemetry: log and ACK rather than sending TASK_EVENT to DLQ.
			slog.Warn("mq event handler failed", "task_id", evt.TaskID, "kind", evt.Kind, "err", err)
		}
		return nil
	}

	var dm queue.DoneMessage
	if err := json.Unmarshal(body, &dm); err != nil {
		slog.Error("mq done message discarded", "err", err, "body_len", len(body))
		return nil
	}
	if dm.TaskID == 0 {
		slog.Error("mq done message discarded", "reason", "no task_id", "body_len", len(body))
		return nil
	}
	return s.Close(ctx, dm)
}

func (s *Service) runDLQLoop(ctx context.Context, endpoint, accessKey, secretKey string) {
	for ctx.Err() == nil {
		s.consumeDLQOnce(ctx, endpoint, accessKey, secretKey)
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Minute):
		}
	}
}

func (s *Service) consumeDLQOnce(ctx context.Context, endpoint, accessKey, secretKey string) {
	dlqTopics := queue.DLQTopics()
	topics := make(map[string]*rmq.FilterExpression, len(dlqTopics))
	for _, t := range dlqTopics {
		topics[t] = rmq.NewFilterExpression("*")
	}
	c, err := rmq.NewSimpleConsumer(&rmq.Config{
		Endpoint:      endpoint,
		ConsumerGroup: queue.GroupDLQ,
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
		mvs, err := c.Receive(ctx, 1, orchLeaseDuration)
		if err != nil {
			continue
		}
		for _, mv := range mvs {
			if err := s.handleDeadLetter(ctx, mv.GetBody()); err != nil {
				slog.Error("mq dlq handler", "err", err)
				continue
			}
			_ = c.Ack(ctx, mv)
		}
	}
}

func (s *Service) handleDeadLetter(ctx context.Context, body []byte) error {
	var envelope struct {
		TaskID      uint64 `json:"task_id"`
		DispatchGen int64  `json:"dispatch_gen"`
		Kind        string `json:"kind"`
	}
	if err := json.Unmarshal(body, &envelope); err != nil {
		slog.Error("mq dead letter discarded", "err", err, "body_len", len(body))
		return nil
	}
	if envelope.Kind != "" {
		slog.Warn("mq telemetry dead letter ignored", "task_id", envelope.TaskID, "kind", envelope.Kind)
		return nil
	}
	if envelope.TaskID == 0 {
		slog.Error("mq dead letter discarded", "reason", "no task_id", "body_len", len(body))
		return nil
	}
	if err := s.FailTaskWithGen(ctx, envelope.TaskID, envelope.DispatchGen, "dead_letter"); err != nil {
		return fmt.Errorf("handleDeadLetter: %w", err)
	}
	return nil
}

func renewOrchLease(ctx context.Context, c rmq.SimpleConsumer, mv *rmq.MessageView) func() {
	done := make(chan struct{})
	var (
		once     sync.Once
		stopOnce sync.Once
		wg       sync.WaitGroup
	)
	wg.Add(1)
	go func() {
		defer wg.Done()
		t := time.NewTicker(orchRenewalInterval)
		defer t.Stop()
		for {
			select {
			case <-done:
				return
			case <-ctx.Done():
				return
			case <-t.C:
				if err := queue.RenewMessageLease(c, mv, orchLeaseDuration); err != nil {
					slog.Warn("mq orch renew lease", "err", err)
				} else {
					once.Do(func() { slog.Info("mq orch lease renewed for long settlement") })
				}
			}
		}
	}()
	return func() {
		stopOnce.Do(func() { close(done) })
		wg.Wait()
	}
}
