// Package retry marks upstream rejections that deserve a delayed retry.
package retry

import (
	"errors"
	"net/http"
	"strconv"
	"time"
)

// Error wraps an upstream rejection and the delay before the next attempt.
type Error struct {
	Err   error
	After time.Duration
}

func (e *Error) Error() string { return e.Err.Error() }
func (e *Error) Unwrap() error { return e.Err }

const maxRetryDelay = 15 * time.Minute

// After marks err as retryable after d (30s when d <= 0, capped at 15m so
// upstream Retry-After headers never exceed RocketMQ's maxDelayTime).
func After(err error, d time.Duration) error {
	if err == nil {
		return nil
	}
	if d <= 0 {
		d = 30 * time.Second
	} else if d > maxRetryDelay {
		d = maxRetryDelay
	}
	return &Error{Err: err, After: d}
}

// Delay reports whether err asks for a delayed retry and how long to wait.
func Delay(err error) (time.Duration, bool) {
	var e *Error
	if errors.As(err, &e) {
		return e.After, true
	}
	return 0, false
}

// HeaderAfter reads positive Retry-After seconds from an HTTP response; callers
// pass the result to After, which defaults 0 to 30s.
func HeaderAfter(resp *http.Response) time.Duration {
	if resp == nil {
		return 0
	}
	if v := resp.Header.Get("Retry-After"); v != "" {
		if sec, err := strconv.Atoi(v); err == nil && sec > 0 {
			return time.Duration(sec) * time.Second
		}
	}
	return 0
}
