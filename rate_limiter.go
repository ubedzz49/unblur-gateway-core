package main

import (
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

// simple in-memory token bucket per client key (the verified user id if the request has a
// gateway-verified identity, else client IP for pre-auth requests like /auth/*). Good enough for
// a single-instance gateway; a multi-instance deployment would need this backed by Redis instead
// -- flagged in KNOWN_GAPS.md rather than built now, since gateway-core only ever runs as one
// task today.
type tokenBucket struct {
	tokens     float64
	lastRefill time.Time
}

type RateLimiter struct {
	mu         sync.Mutex
	buckets    map[string]*tokenBucket
	maxTokens  float64
	refillRate float64 // tokens per second
	calls      int
}

// sweepEvery is how many Allow calls pass between sweeps of idle buckets.
const sweepEvery = 1024

func NewRateLimiter(maxTokens float64, refillPerSecond float64) *RateLimiter {
	return &RateLimiter{
		buckets:    make(map[string]*tokenBucket),
		maxTokens:  maxTokens,
		refillRate: refillPerSecond,
	}
}

func (rl *RateLimiter) Allow(key string) bool {
	rl.mu.Lock()
	defer rl.mu.Unlock()

	now := time.Now()
	rl.calls++
	if rl.calls%sweepEvery == 0 {
		rl.sweep(now)
	}

	b, ok := rl.buckets[key]
	if !ok {
		b = &tokenBucket{tokens: rl.maxTokens - 1, lastRefill: now}
		rl.buckets[key] = b
		return true
	}

	elapsed := now.Sub(b.lastRefill).Seconds()
	b.tokens = min(rl.maxTokens, b.tokens+elapsed*rl.refillRate)
	b.lastRefill = now

	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}

// clientKey identifies who a request counts against. The user id comes from the request
// context, which only withJWTAuth sets after verifying a token; a client-sent X-User-Id header
// is never trusted here. Anonymous requests count against the client IP, without the port, so
// opening a new connection doesn't reset the budget.
func clientKey(r *http.Request, trustProxy bool) string {
	if userID, ok := r.Context().Value(userIDContextKey).(string); ok && userID != "" {
		return "user:" + userID
	}
	return "ip:" + clientIP(r, trustProxy)
}

// clientIP returns the caller's IP. With trustProxy set (the gateway sits behind a reverse
// proxy that appends the real client address), the last X-Forwarded-For entry is used: that is
// the one the proxy added, while earlier entries are whatever the client chose to send.
func clientIP(r *http.Request, trustProxy bool) string {
	if trustProxy {
		if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
			parts := strings.Split(xff, ",")
			if ip := strings.TrimSpace(parts[len(parts)-1]); ip != "" {
				return ip
			}
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// withRateLimit rejects a client once they exceed the configured request budget, 429 with a
// Retry-After hint. It must run inside withJWTAuth so authenticated requests are keyed on the
// verified user id.
func withRateLimit(next http.Handler, limiter *RateLimiter, trustProxy bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !limiter.Allow(clientKey(r, trustProxy)) {
			recordRateLimited()
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(http.StatusTooManyRequests)
			w.Write([]byte(`{"error":"rate limit exceeded, try again shortly"}`))
			return
		}
		next.ServeHTTP(w, r)
	})
}

// sweep drops buckets that have been idle long enough to refill completely. A full bucket
// behaves exactly like a missing one, so this only bounds memory: without it, every distinct
// client ever seen would keep an entry forever.
func (rl *RateLimiter) sweep(now time.Time) {
	fullAfter := time.Duration(rl.maxTokens / rl.refillRate * float64(time.Second))
	for key, b := range rl.buckets {
		if now.Sub(b.lastRefill) >= fullAfter {
			delete(rl.buckets, key)
		}
	}
}
