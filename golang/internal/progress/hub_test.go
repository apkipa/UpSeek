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

	// Cancelling removes subscriptions cleanly.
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
