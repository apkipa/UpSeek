package progress

import "testing"

func TestHubPerVideoAndGlobalWildcard(t *testing.T) {
	h := NewHub()

	chVideo1, cancel1 := h.Subscribe(1)
	defer cancel1()
	chVideo2, cancel2 := h.Subscribe(2)
	defer cancel2()
	chAll, cancelAll := h.Subscribe(0)
	defer cancelAll()

	// Publishing video 1 wakes video 1 and global wildcard, but not video 2.
	h.Publish(1)
	select {
	case <-chVideo1:
	default:
		t.Fatal("expected chVideo1 signal")
	}
	select {
	case <-chAll:
	default:
		t.Fatal("expected chAll signal for video 1")
	}
	select {
	case <-chVideo2:
		t.Fatal("unexpected chVideo2 signal when publishing video 1")
	default:
	}

	// Publishing 0 wakes global wildcard only.
	h.Publish(0)
	select {
	case <-chAll:
	default:
		t.Fatal("expected chAll signal on Publish(0)")
	}
	select {
	case <-chVideo1:
		t.Fatal("unexpected chVideo1 signal on Publish(0)")
	default:
	}

	// Cancelling is idempotent (double cancel must not panic or double-decrement active gauge).
	cancelAll()
	cancelAll()
	h.Publish(2)
	select {
	case <-chAll:
		t.Fatal("cancelled chAll must not receive signals")
	default:
	}
	select {
	case <-chVideo2:
	default:
		t.Fatal("expected chVideo2 signal")
	}
}

func TestHubWakeAllLocalAndPayloadHandling(t *testing.T) {
	h := NewHub()
	ch1, cancel1 := h.Subscribe(10)
	defer cancel1()
	ch2, cancel2 := h.Subscribe(20)
	defer cancel2()
	chAll, cancelAll := h.Subscribe(0)
	defer cancelAll()

	// Malformed payload is ignored safely.
	h.handlePayload("not-a-number")
	for name, ch := range map[string]<-chan struct{}{"ch1": ch1, "ch2": ch2, "chAll": chAll} {
		select {
		case <-ch:
			t.Fatalf("unexpected signal on %s for malformed payload", name)
		default:
		}
	}

	// Valid Pub/Sub payload wakes target video and global wildcard.
	h.handlePayload(" 10\n")
	select {
	case <-ch1:
	default:
		t.Fatal("expected ch1 signal")
	}
	select {
	case <-chAll:
	default:
		t.Fatal("expected chAll signal")
	}
	select {
	case <-ch2:
		t.Fatal("unexpected ch2 signal")
	default:
	}

	// WakeAllLocal (used on Pub/Sub reconnect self-heal) wakes every subscriber.
	h.WakeAllLocal()
	for name, ch := range map[string]<-chan struct{}{"ch1": ch1, "ch2": ch2, "chAll": chAll} {
		select {
		case <-ch:
		default:
			t.Fatalf("expected WakeAllLocal signal on %s", name)
		}
	}

	// Close is idempotent and closes Done() immediately for SSE graceful exit.
	select {
	case <-h.Done():
		t.Fatal("Done() closed before Close()")
	default:
	}
	h.Close()
	h.Close()
	select {
	case <-h.Done():
	default:
		t.Fatal("Done() not closed after Close()")
	}
}
