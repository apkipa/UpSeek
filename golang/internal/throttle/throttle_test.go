package throttle

import (
	"context"
	"testing"
	"time"
)

func TestWaitBlocksAfterBurst(t *testing.T) {
	l := New(20, 1) // 50ms per token after the free one
	if err := l.Wait(context.Background()); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	if err := l.Wait(context.Background()); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(start); d < 30*time.Millisecond {
		t.Fatalf("second wait returned after %v", d)
	}
}

func TestNilLimiterIsNoop(t *testing.T) {
	var l *Limiter
	if err := l.Wait(context.Background()); err != nil {
		t.Fatal(err)
	}
}
