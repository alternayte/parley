package auth

import (
	"math"
	"sync"
	"time"
)

// Limiter holds token buckets in memory, one per key (Appendix B.1). Each node counts its own requests.
type Limiter struct {
	mu      sync.Mutex
	buckets map[string]*bucket
	swept   time.Time
	now     func() time.Time
}

type bucket struct {
	tokens float64
	last   time.Time
	rate   float64 // tokens per second
	burst  float64
}

// NewLimiter returns an empty limiter.
func NewLimiter() *Limiter { return &Limiter{buckets: map[string]*bucket{}, now: time.Now} }

// Allow takes one token from the bucket of key, which holds n tokens per period. When the bucket is empty it
// returns false and the time until the next token.
func (l *Limiter) Allow(key string, n int, period time.Duration) (bool, time.Duration) {
	if n <= 0 {
		return true, 0
	}
	now := l.now()
	l.mu.Lock()
	defer l.mu.Unlock()
	if now.Sub(l.swept) > time.Minute {
		l.sweep(now)
	}
	rate := float64(n) / period.Seconds()
	b := l.buckets[key]
	if b == nil || b.rate != rate {
		b = &bucket{tokens: float64(n), last: now, rate: rate, burst: float64(n)}
		l.buckets[key] = b
	}
	b.tokens = math.Min(b.burst, b.tokens+now.Sub(b.last).Seconds()*b.rate)
	b.last = now
	if b.tokens >= 1 {
		b.tokens--
		return true, 0
	}
	wait := time.Duration((1 - b.tokens) / b.rate * float64(time.Second))
	return false, wait
}

// sweep drops full buckets: they hold no state that a new bucket would not have.
func (l *Limiter) sweep(now time.Time) {
	l.swept = now
	for k, b := range l.buckets {
		if b.tokens+now.Sub(b.last).Seconds()*b.rate >= b.burst {
			delete(l.buckets, k)
		}
	}
}
