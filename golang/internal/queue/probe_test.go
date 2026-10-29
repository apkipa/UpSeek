package queue

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"testing"
	"time"

	rmq "github.com/apache/rocketmq-clients/golang/v5"
	"github.com/apache/rocketmq-clients/golang/v5/credentials"
)

// TestProbeAutoCreateSubscriptionGroup checks whether the broker provisions a
// brand-new consumer group on first use. Set UPSEEK_MQ_PROBE=host:port (the gRPC
// endpoint) to run it against a live broker.
func TestProbeAutoCreateSubscriptionGroup(t *testing.T) {
	endpoint := os.Getenv("UPSEEK_MQ_PROBE")
	if endpoint == "" {
		t.Skip("UPSEEK_MQ_PROBE not set")
	}
	rmq.EnableSsl = false
	group := os.Getenv("UPSEEK_MQ_PROBE_GROUP")
	if group == "" {
		group = fmt.Sprintf("CG_GO_PROBE_%d", time.Now().UnixNano()%1_000_000)
	}
	c, err := rmq.NewSimpleConsumer(&rmq.Config{
		Endpoint:      endpoint,
		ConsumerGroup: group,
		Credentials:   &credentials.SessionCredentials{},
	},
		rmq.WithSimpleAwaitDuration(2*time.Second),
		rmq.WithSimpleSubscriptionExpressions(map[string]*rmq.FilterExpression{
			Topic: rmq.NewFilterExpression("*"),
		}),
	)
	if err != nil {
		t.Fatalf("new consumer %s: %v", group, err)
	}
	if err := c.Start(); err != nil {
		t.Fatalf("start consumer %s (group was NOT auto-created): %v", group, err)
	}
	t.Logf("consumer group %s started without pre-creation", group)
	c.GracefulStop()
}

// TestProbeTopicAutoCreate sends to a topic that does not exist yet. Run with
// UPSEEK_MQ_PROBE=host:port and UPSEEK_MQ_PROBE_TOPIC=<fresh topic>.
func TestProbeTopicAutoCreate(t *testing.T) {
	endpoint := os.Getenv("UPSEEK_MQ_PROBE")
	topic := os.Getenv("UPSEEK_MQ_PROBE_TOPIC")
	if endpoint == "" || topic == "" {
		t.Skip("UPSEEK_MQ_PROBE / UPSEEK_MQ_PROBE_TOPIC not set")
	}
	rmq.EnableSsl = false
	p, err := rmq.NewProducer(&rmq.Config{
		Endpoint:    endpoint,
		Credentials: &credentials.SessionCredentials{},
	}, rmq.WithTopics(topic))
	if err != nil {
		t.Fatalf("new producer: %v", err)
	}
	if err := p.Start(); err != nil {
		t.Fatalf("producer start: %v", err)
	}
	defer p.GracefulStop()

	tag := "PROBE"
	if _, err := p.Send(context.Background(), &rmq.Message{Topic: topic, Body: []byte("probe"), Tag: &tag}); err != nil {
		t.Fatalf("send to %s (topic was NOT auto-created): %v", topic, err)
	}
	t.Logf("sent to %s without pre-creation", topic)
}

// TestProbePublishWork republishes one work message. Run with
// UPSEEK_MQ_PROBE=host:port plus UPSEEK_PROBE_TASK/VIDEO/TYPE to exercise
// redelivery and lease-expiry takeover.
func TestProbePublishWork(t *testing.T) {
	endpoint := os.Getenv("UPSEEK_MQ_PROBE")
	taskID := os.Getenv("UPSEEK_PROBE_TASK")
	videoID := os.Getenv("UPSEEK_PROBE_VIDEO")
	taskType := os.Getenv("UPSEEK_PROBE_TYPE")
	if endpoint == "" || taskID == "" || videoID == "" || taskType == "" {
		t.Skip("probe env not set")
	}
	pub, err := NewRocketPublisher(endpoint, "", "")
	if err != nil {
		t.Fatalf("publisher: %v", err)
	}
	defer pub.Close()

	tid, _ := strconv.ParseUint(taskID, 10, 64)
	vid, _ := strconv.ParseUint(videoID, 10, 64)
	if err := pub.PublishWork(context.Background(), WorkMessage{
		VideoItemID: vid,
		TaskID:      tid,
		TaskType:    taskType,
		Stage:       TagForType(taskType),
	}); err != nil {
		t.Fatalf("publish: %v", err)
	}
	t.Logf("published work task=%d video=%d type=%s", tid, vid, taskType)
}
