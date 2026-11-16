package queue

import (
	"context"
	"testing"
	"time"
)

func TestMemoryTransportWorkEventDone(t *testing.T) {
	mt := NewMemoryTransport(8)
	defer mt.Close()

	ctx := context.Background()
	if err := mt.PublishWork(ctx, WorkMessage{TaskID: 11, VideoItemID: 3, TaskType: "ASR"}); err != nil {
		t.Fatalf("PublishWork: %v", err)
	}
	gotWork := <-mt.WorkChan("ASR")
	if gotWork.TaskID != 11 || gotWork.VideoItemID != 3 {
		t.Fatalf("got work %+v", gotWork)
	}

	if err := mt.PublishEvent(ctx, EventMessage{TaskID: 11, Kind: "start"}); err != nil {
		t.Fatalf("PublishEvent: %v", err)
	}
	gotEvt := <-mt.EventChan()
	if gotEvt.Kind != "start" || gotEvt.TaskID != 11 {
		t.Fatalf("got event %+v", gotEvt)
	}

	if err := mt.PublishWorkDelayed(ctx, WorkMessage{TaskID: 12, TaskType: "VISUAL"}, 15*time.Millisecond); err != nil {
		t.Fatalf("PublishWorkDelayed: %v", err)
	}
	select {
	case w := <-mt.WorkChan("VISUAL"):
		if w.TaskID != 12 {
			t.Fatalf("delayed task = %d", w.TaskID)
		}
	case <-time.After(time.Second):
		t.Fatal("delayed work did not arrive")
	}

	for _, stage := range []string{"FETCH", "DEMUX", "ASR", "SPRITE", "VISUAL", "SUMMARY"} {
		if mt.WorkChan(stage) == nil {
			t.Fatalf("missing memory channel for %s", stage)
		}
		if TagForType(stage) == "" || GroupForType(stage) == "" {
			t.Fatalf("missing tag/group mapping for %s", stage)
		}
	}
	if got := len(DLQTopics()); got != 7 {
		t.Fatalf("DLQTopics count = %d, want 7", got)
	}
}
