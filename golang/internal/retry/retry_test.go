package retry

import (
	"errors"
	"testing"
	"time"
)

func TestAfterAndDelay(t *testing.T) {
	base := errors.New("boom")
	wrapped := After(base, 5*time.Second)
	if !errors.Is(wrapped, base) {
		t.Fatal("wrapped error must unwrap to the cause")
	}
	d, ok := Delay(wrapped)
	if !ok || d != 5*time.Second {
		t.Fatalf("delay = %v %v", d, ok)
	}
	if _, ok := Delay(base); ok {
		t.Fatal("plain error must not be retryable")
	}
	if d, _ := Delay(After(base, 0)); d != 30*time.Second {
		t.Fatalf("default delay = %v", d)
	}
}
