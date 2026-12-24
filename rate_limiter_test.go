package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestRateLimiterAllowsUpToBurst(t *testing.T) {
	rl := NewRateLimiter(3, 1)
	for i := 0; i < 3; i++ {
		if !rl.Allow("client-a") {
			t.Fatalf("request %d should have been allowed within burst", i)
		}
	}
	if rl.Allow("client-a") {
		t.Error("4th request should be rejected once burst is exhausted")
	}
}

func TestRateLimiterTracksClientsIndependently(t *testing.T) {
	rl := NewRateLimiter(1, 1)
	if !rl.Allow("client-a") {
		t.Fatal("client-a's first request should be allowed")
	}
	if !rl.Allow("client-b") {
		t.Error("client-b should have its own independent budget")
	}
}

func TestClientKeyUsesVerifiedUserIDFromContext(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/seminars", nil)
	req = req.WithContext(context.WithValue(req.Context(), userIDContextKey, "user-123"))
	req.RemoteAddr = "10.0.0.1:1234"

	if got := clientKey(req, false); got != "user:user-123" {
		t.Errorf("expected user:user-123, got %q", got)
	}
}

func TestClientKeyIgnoresClientSentUserIDHeader(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/seminars", nil)
	req.Header.Set("X-User-Id", "spoofed")
	req.RemoteAddr = "10.0.0.1:1234"

	if got := clientKey(req, false); got != "ip:10.0.0.1" {
		t.Errorf("expected ip:10.0.0.1, got %q", got)
	}
}

func TestClientKeyDropsPortFromRemoteAddr(t *testing.T) {
	first := httptest.NewRequest(http.MethodGet, "/auth/otp/send", nil)
	first.RemoteAddr = "10.0.0.1:1234"
	second := httptest.NewRequest(http.MethodGet, "/auth/otp/send", nil)
	second.RemoteAddr = "10.0.0.1:5678"

	if clientKey(first, false) != clientKey(second, false) {
		t.Errorf("two connections from one IP should share a key")
	}
}

func TestClientKeyUsesLastForwardedForEntryOnlyWhenTrusted(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/auth/otp/send", nil)
	req.RemoteAddr = "172.18.0.5:40000"
	req.Header.Set("X-Forwarded-For", "1.2.3.4, 203.0.113.9")

	if got := clientKey(req, true); got != "ip:203.0.113.9" {
		t.Errorf("trusted proxy: expected ip:203.0.113.9, got %q", got)
	}
	if got := clientKey(req, false); got != "ip:172.18.0.5" {
		t.Errorf("untrusted: expected ip:172.18.0.5, got %q", got)
	}
}

func TestRateLimiterSweepDropsOnlyRefilledBuckets(t *testing.T) {
	rl := NewRateLimiter(2, 1)
	rl.Allow("idle")
	rl.Allow("busy")
	now := time.Now()
	rl.buckets["idle"].lastRefill = now.Add(-3 * time.Second)

	rl.sweep(now)

	if _, ok := rl.buckets["idle"]; ok {
		t.Error("idle bucket should have been swept")
	}
	if _, ok := rl.buckets["busy"]; !ok {
		t.Error("recently used bucket should be kept")
	}
}

func TestSpoofedUserIDHeaderCannotBypassLimitThroughAuth(t *testing.T) {
	rl := NewRateLimiter(1, 0.001)
	handler := withJWTAuth(withRateLimit(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}), rl, false), "test-secret", []string{"/auth"})

	codes := []int{}
	for _, id := range []string{"a", "b"} {
		req := httptest.NewRequest(http.MethodPost, "/auth/otp/send", nil)
		req.RemoteAddr = "10.0.0.1:1234"
		req.Header.Set("X-User-Id", id)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		codes = append(codes, rec.Code)
	}

	if codes[0] != http.StatusOK || codes[1] != http.StatusTooManyRequests {
		t.Errorf("expected [200 429], got %v", codes)
	}
}

func TestWithRateLimitRejects429OnceExhausted(t *testing.T) {
	rl := NewRateLimiter(1, 1)
	called := 0
	handler := withRateLimit(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called++
		w.WriteHeader(http.StatusOK)
	}), rl, false)

	req := httptest.NewRequest(http.MethodGet, "/seminars", nil)
	req.RemoteAddr = "10.0.0.2:1234"

	first := httptest.NewRecorder()
	handler.ServeHTTP(first, req)
	if first.Code != http.StatusOK {
		t.Fatalf("first request should succeed, got %d", first.Code)
	}

	second := httptest.NewRecorder()
	handler.ServeHTTP(second, req)
	if second.Code != http.StatusTooManyRequests {
		t.Errorf("second request should be rate limited, got %d", second.Code)
	}
	if called != 1 {
		t.Errorf("handler should only have been called once, got %d", called)
	}
}
