package throttle

import (
	"context"

	"golang.org/x/time/rate"
)

// Limiter is a process-local token bucket guarding one outbound dependency.
// A nil receiver is a no-op so tests can skip throttling.
type Limiter struct{ l *rate.Limiter }

func New(perSecond float64, burst int) *Limiter {
	if perSecond <= 0 {
		perSecond = 1
	}
	if burst < 1 {
		burst = 1
	}
	return &Limiter{l: rate.NewLimiter(rate.Limit(perSecond), burst)}
}

// Wait blocks until the bucket admits one call or the context ends.
func (l *Limiter) Wait(ctx context.Context) error {
	if l == nil || l.l == nil {
		return nil
	}
	return l.l.Wait(ctx)
}
