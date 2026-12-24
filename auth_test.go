package main

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

const testSecret = "test-secret-value"

func signTestToken(t *testing.T, secret string, sub string, expiry time.Time) string {
	t.Helper()
	return signTestTokenWithRole(t, secret, sub, "", expiry)
}

func signTestTokenWithRole(t *testing.T, secret string, sub string, role string, expiry time.Time) string {
	t.Helper()
	return signTestTokenWithRoleAndUsername(t, secret, sub, role, "", expiry)
}

func signTestTokenWithRoleAndUsername(t *testing.T, secret string, sub string, role string, username string, expiry time.Time) string {
	t.Helper()
	claims := jwt.MapClaims{
		"sub": sub,
		"exp": expiry.Unix(),
	}
	if role != "" {
		claims["role"] = role
	}
	if username != "" {
		claims["username"] = username
	}
	token := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
	signed, err := token.SignedString([]byte(secret))
	if err != nil {
		t.Fatalf("failed to sign test token: %v", err)
	}
	return signed
}

func TestWithJWTAuthAllowsPublicPrefixWithoutHeader(t *testing.T) {
	called := false
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
	})
	handler := withJWTAuth(inner, testSecret, []string{"/auth"})

	req := httptest.NewRequest(http.MethodPost, "/auth/otp/send", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if !called {
		t.Fatal("expected public prefix request to reach the wrapped handler")
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
}

func TestWithJWTAuthAllowsHealthzWithoutHeader(t *testing.T) {
	called := false
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
	})
	handler := withJWTAuth(inner, testSecret, nil)

	req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if !called {
		t.Fatal("expected /healthz to reach the wrapped handler without auth")
	}
}

func TestWithJWTAuthAllowsOptionsWithoutHeader(t *testing.T) {
	called := false
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
	})
	handler := withJWTAuth(inner, testSecret, nil)

	req := httptest.NewRequest(http.MethodOptions, "/users/me", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if !called {
		t.Fatal("expected OPTIONS preflight to reach the wrapped handler without auth")
	}
}

func TestWithJWTAuthRejectsMissingHeader(t *testing.T) {
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Fatal("handler should not be called without a valid token")
	})
	handler := withJWTAuth(inner, testSecret, nil)

	req := httptest.NewRequest(http.MethodGet, "/users/me", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", rec.Code)
	}
	if body := rec.Body.String(); body == "" {
		t.Fatal("expected an error body")
	}
}

func TestWithJWTAuthRejectsMalformedHeader(t *testing.T) {
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Fatal("handler should not be called without a valid token")
	})
	handler := withJWTAuth(inner, testSecret, nil)

	req := httptest.NewRequest(http.MethodGet, "/users/me", nil)
	req.Header.Set("Authorization", "NotBearer abc123")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", rec.Code)
	}
}

func TestWithJWTAuthRejectsExpiredToken(t *testing.T) {
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Fatal("handler should not be called with an expired token")
	})
	handler := withJWTAuth(inner, testSecret, nil)

	token := signTestToken(t, testSecret, "user-1", time.Now().Add(-time.Hour))

	req := httptest.NewRequest(http.MethodGet, "/users/me", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", rec.Code)
	}
}

func TestWithJWTAuthRejectsWrongSignature(t *testing.T) {
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Fatal("handler should not be called with a wrongly-signed token")
	})
	handler := withJWTAuth(inner, testSecret, nil)

	token := signTestToken(t, "a-different-secret", "user-1", time.Now().Add(time.Hour))

	req := httptest.NewRequest(http.MethodGet, "/users/me", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", rec.Code)
	}
}

func TestWithJWTAuthAcceptsValidTokenAndInjectsUserID(t *testing.T) {
	var seenUserID string
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenUserID = r.Header.Get("X-User-Id")
		w.WriteHeader(http.StatusOK)
	})
	handler := withJWTAuth(inner, testSecret, nil)

	token := signTestToken(t, testSecret, "user-42", time.Now().Add(30*24*time.Hour))

	req := httptest.NewRequest(http.MethodGet, "/users/me", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	if seenUserID != "user-42" {
		t.Fatalf("expected X-User-Id header to be %q, got %q", "user-42", seenUserID)
	}
}

func TestWithJWTAuthForwardsRoleHeaderWhenPresent(t *testing.T) {
	var seenRole string
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenRole = r.Header.Get("X-User-Role")
		w.WriteHeader(http.StatusOK)
	})
	handler := withJWTAuth(inner, testSecret, nil)

	token := signTestTokenWithRole(t, testSecret, "admin", "admin", time.Now().Add(30*24*time.Hour))

	req := httptest.NewRequest(http.MethodGet, "/users/me", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if seenRole != "admin" {
		t.Fatalf("expected X-User-Role header to be %q, got %q", "admin", seenRole)
	}
}

func TestWithJWTAuthForwardsUsernameForAdminTokens(t *testing.T) {
	var seenUsername string
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenUsername = r.Header.Get("X-User-Username")
		w.WriteHeader(http.StatusOK)
	})
	handler := withJWTAuth(inner, testSecret, nil)

	token := signTestTokenWithRoleAndUsername(t, testSecret, "admin-id-1", "admin", "boss", time.Now().Add(30*24*time.Hour))
	req := httptest.NewRequest(http.MethodGet, "/admin/users", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if seenUsername != "boss" {
		t.Errorf("expected X-User-Username to be forwarded as boss, got %q", seenUsername)
	}
}

func TestWithJWTAuthDoesNotForwardUsernameWhenAbsent(t *testing.T) {
	var sawHeader bool
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, sawHeader = r.Header["X-User-Username"]
		w.WriteHeader(http.StatusOK)
	})
	handler := withJWTAuth(inner, testSecret, nil)

	token := signTestToken(t, testSecret, "user-42", time.Now().Add(30*24*time.Hour))
	req := httptest.NewRequest(http.MethodGet, "/users/me", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if sawHeader {
		t.Error("expected no X-User-Username header for a token with no username claim")
	}
}

func TestWithJWTAuthDoesNotSetRoleHeaderForOrdinaryUsers(t *testing.T) {
	var sawHeader bool
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, sawHeader = r.Header["X-User-Role"]
		w.WriteHeader(http.StatusOK)
	})
	handler := withJWTAuth(inner, testSecret, nil)

	token := signTestToken(t, testSecret, "user-42", time.Now().Add(30*24*time.Hour))

	req := httptest.NewRequest(http.MethodGet, "/users/me", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if sawHeader {
		t.Fatal("expected no X-User-Role header for a token with no role claim")
	}
}

func TestWithJWTAuthAllowsAdminRoleOnAdminPath(t *testing.T) {
	called := false
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		w.WriteHeader(http.StatusOK)
	})
	handler := withJWTAuth(inner, testSecret, nil)

	token := signTestTokenWithRole(t, testSecret, "admin", "admin", time.Now().Add(30*24*time.Hour))

	req := httptest.NewRequest(http.MethodGet, "/admin/users", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if !called {
		t.Fatal("expected an admin-role token to reach the wrapped handler on an /admin/ path")
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
}

func TestWithJWTAuthAllowsSuperadminRoleOnAdminPath(t *testing.T) {
	called := false
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		if got := r.Header.Get("X-User-Role"); got != "superadmin" {
			t.Errorf("expected X-User-Role to be forwarded as superadmin, got %q", got)
		}
		w.WriteHeader(http.StatusOK)
	})
	handler := withJWTAuth(inner, testSecret, nil)

	token := signTestTokenWithRole(t, testSecret, "super-1", "superadmin", time.Now().Add(30*24*time.Hour))

	req := httptest.NewRequest(http.MethodGet, "/admin/audit-log", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if !called {
		t.Fatal("expected a superadmin-role token to reach the wrapped handler on an /admin/ path")
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
}

func TestWithJWTAuthRejectsNonAdminOnAdminPath(t *testing.T) {
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Fatal("handler should not be called for a non-admin token on an /admin/ path")
	})
	handler := withJWTAuth(inner, testSecret, nil)

	token := signTestToken(t, testSecret, "user-42", time.Now().Add(30*24*time.Hour))

	req := httptest.NewRequest(http.MethodGet, "/admin/users", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403, got %d", rec.Code)
	}
}

func TestWithJWTAuthRejectsMissingTokenOnAdminPath(t *testing.T) {
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Fatal("handler should not be called without a token on an /admin/ path")
	})
	handler := withJWTAuth(inner, testSecret, nil)

	req := httptest.NewRequest(http.MethodGet, "/admin/users", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 (missing token checked before the admin-role check), got %d", rec.Code)
	}
}

// captureHeaders returns a handler that records the identity headers it was called with.
func captureHeaders(got *http.Header) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*got = r.Header.Clone()
		w.WriteHeader(http.StatusOK)
	})
}

func TestWithJWTAuthDropsSpoofedRoleForOrdinaryUser(t *testing.T) {
	var got http.Header
	handler := withJWTAuth(captureHeaders(&got), testSecret, []string{"/auth"})

	req := httptest.NewRequest(http.MethodGet, "/bookings/123", nil)
	req.Header.Set("Authorization", "Bearer "+signTestToken(t, testSecret, "user-1", time.Now().Add(time.Hour)))
	req.Header.Set("X-User-Role", "admin")
	req.Header.Set("X-User-Username", "superadmin")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	if got.Get("X-User-Id") != "user-1" {
		t.Errorf("expected X-User-Id user-1, got %q", got.Get("X-User-Id"))
	}
	if v := got.Values("X-User-Role"); len(v) != 0 {
		t.Errorf("client-supplied X-User-Role leaked through: %v", v)
	}
	if v := got.Values("X-User-Username"); len(v) != 0 {
		t.Errorf("client-supplied X-User-Username leaked through: %v", v)
	}
}

func TestWithJWTAuthDropsSpoofedIdentityOnPublicPath(t *testing.T) {
	var got http.Header
	handler := withJWTAuth(captureHeaders(&got), testSecret, []string{"/auth"})

	req := httptest.NewRequest(http.MethodPost, "/auth/otp/verify", nil)
	req.Header.Set("X-User-Id", "someone-else")
	req.Header.Set("X-User-Role", "superadmin")
	handler.ServeHTTP(httptest.NewRecorder(), req)

	for _, name := range []string{"X-User-Id", "X-User-Role", "X-User-Username"} {
		if v := got.Values(name); len(v) != 0 {
			t.Errorf("client-supplied %s leaked through on a public path: %v", name, v)
		}
	}
}

func TestWithJWTAuthReplacesSpoofedUserIDWithTokenSubject(t *testing.T) {
	var got http.Header
	handler := withJWTAuth(captureHeaders(&got), testSecret, nil)

	req := httptest.NewRequest(http.MethodGet, "/users/me", nil)
	req.Header.Set("Authorization", "Bearer "+signTestToken(t, testSecret, "real-user", time.Now().Add(time.Hour)))
	req.Header.Add("X-User-Id", "victim-1")
	req.Header.Add("X-User-Id", "victim-2")
	handler.ServeHTTP(httptest.NewRecorder(), req)

	if v := got.Values("X-User-Id"); len(v) != 1 || v[0] != "real-user" {
		t.Errorf("expected exactly [real-user], got %v", v)
	}
}

func TestWithJWTAuthKeepsRealAdminRole(t *testing.T) {
	var got http.Header
	handler := withJWTAuth(captureHeaders(&got), testSecret, nil)

	req := httptest.NewRequest(http.MethodGet, "/admin/users", nil)
	req.Header.Set("Authorization", "Bearer "+signTestTokenWithRoleAndUsername(t, testSecret, "admin-1", "admin", "alice", time.Now().Add(time.Hour)))
	req.Header.Set("X-User-Username", "mallory")
	handler.ServeHTTP(httptest.NewRecorder(), req)

	if got.Get("X-User-Role") != "admin" || got.Get("X-User-Username") != "alice" {
		t.Errorf("expected role admin and username alice from the token, got %q / %q", got.Get("X-User-Role"), got.Get("X-User-Username"))
	}
}

func TestPublicPrefixDoesNotCoverLookalikePath(t *testing.T) {
	handler := withJWTAuth(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}), "test-secret", []string{"/auth"})

	req := httptest.NewRequest(http.MethodGet, "/authx", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for /authx without a token, got %d", rec.Code)
	}
}
