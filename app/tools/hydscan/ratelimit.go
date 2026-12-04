package main

import (
	"sync"
	"time"
)

// rateLimiter caps the read rate shared by all workers. A nil limiter or a
// zero rate means no limit.
type rateLimiter struct {
	mu          sync.Mutex
	bytesPerSec float64
	next        time.Time // when the bytes granted so far have been "paid"
}

func newRateLimiter(mbPerSec float64) *rateLimiter {
	if mbPerSec <= 0 {
		return nil
	}
	return &rateLimiter{bytesPerSec: mbPerSec * 1024 * 1024}
}

// burst is how far ahead of the schedule reads may run without sleeping.
const burst = 250 * time.Millisecond

func (r *rateLimiter) wait(n int) {
	if r == nil || n <= 0 {
		return
	}
	r.mu.Lock()
	now := time.Now()
	if r.next.Before(now.Add(-burst)) {
		r.next = now.Add(-burst)
	}
	r.next = r.next.Add(time.Duration(float64(n) / r.bytesPerSec * float64(time.Second)))
	sleep := r.next.Sub(now)
	r.mu.Unlock()
	if sleep > 0 {
		time.Sleep(sleep)
	}
}
