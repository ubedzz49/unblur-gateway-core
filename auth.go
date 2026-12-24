package main

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/golang-jwt/jwt/v5"
)

type contextKey string

const userIDContextKey contextKey = "userID"

// withJWTAuth verifies a bearer JWT (HS256, shared secret) on every request
// except public prefixes, the health check, and CORS preflight (OPTIONS never
// carries an auth header). On success it injects the verified user id as an
// X-User-Id header on the forwarded request so downstream services can trust
// a gateway-verified identity instead of re-verifying the JWT themselves.
func withJWTAuth(next http.Handler, secret string, publicPrefixes []string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Backend services trust these headers as gateway-verified identity, so a client must
		// never be able to supply them. Drop whatever arrived before anything else runs, on
		// every path including public ones, then set only what the verified token says below.
		stripIdentityHeaders(r.Header)

		if r.Method == http.MethodOptions || r.URL.Path == "/healthz" || isPublicPath(r.URL.Path, publicPrefixes) {
			next.ServeHTTP(w, r)
			return
		}

		authHeader := r.Header.Get("Authorization")
		const prefix = "Bearer "
		if authHeader == "" || !strings.HasPrefix(authHeader, prefix) || strings.TrimSpace(authHeader[len(prefix):]) == "" {
			writeAuthError(w, http.StatusUnauthorized, "missing or invalid authorization header")
			return
		}

		tokenString := strings.TrimSpace(authHeader[len(prefix):])

		claims := jwt.MapClaims{}
		token, err := jwt.ParseWithClaims(tokenString, claims, func(t *jwt.Token) (any, error) {
			if _, ok := t.Method.(*jwt.SigningMethodHMAC); !ok {
				return nil, jwt.ErrSignatureInvalid
			}
			return []byte(secret), nil
		})
		if err != nil || !token.Valid {
			writeAuthError(w, http.StatusUnauthorized, "invalid or expired token")
			return
		}

		sub, ok := claims["sub"].(string)
		if !ok || sub == "" {
			writeAuthError(w, http.StatusUnauthorized, "invalid or expired token")
			return
		}

		// optional -- absent for every ordinary user token, "admin" or "superadmin" for a real
		// admin account (Version 9 RBAC, user-service's admin_users table). Forwarded verbatim
		// so backend services can trust it the same way they trust X-User-Id, without
		// re-verifying the JWT themselves.
		role, _ := claims["role"].(string)
		isAdminTier := role == "admin" || role == "superadmin"

		// admin routes are a distinct trust tier from "any logged-in user" -- enforced here,
		// at the one place that actually verifies the JWT, rather than trusting every backend
		// service to remember to check this on every admin-gated route it adds. superadmin is a
		// strictly higher tier than admin (can manage other admin accounts, see the audit log),
		// not a separate one -- anywhere "admin" is allowed, "superadmin" is too.
		if strings.HasPrefix(r.URL.Path, "/admin/") && !isAdminTier {
			writeAuthError(w, http.StatusForbidden, "admin access required")
			return
		}

		r.Header.Set("X-User-Id", sub)
		if role != "" {
			r.Header.Set("X-User-Role", role)
		}
		// only present on admin/superadmin tokens (user-service embeds it so audit-log entries
		// don't need a DB round trip to resolve "which admin did this" to a human-readable name)
		if username, ok := claims["username"].(string); ok && username != "" {
			r.Header.Set("X-User-Username", username)
		}
		ctx := context.WithValue(r.Context(), userIDContextKey, sub)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// identityHeaders are set only by this middleware, from a verified JWT.
var identityHeaders = []string{"X-User-Id", "X-User-Role", "X-User-Username"}

func stripIdentityHeaders(h http.Header) {
	for _, name := range identityHeaders {
		h.Del(name)
	}
}

func isPublicPath(path string, publicPrefixes []string) bool {
	for _, prefix := range publicPrefixes {
		if prefix != "" && matchesPrefix(path, prefix) {
			return true
		}
	}
	return false
}

func writeAuthError(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(map[string]string{"error": message})
}

// matchesPrefix reports whether path is prefix itself or sits under it, so "/auth" covers
// "/auth" and "/auth/otp" but not "/authx". A prefix ending in "/" already marks a boundary.
func matchesPrefix(path, prefix string) bool {
	if !strings.HasPrefix(path, prefix) {
		return false
	}
	return len(path) == len(prefix) || strings.HasSuffix(prefix, "/") || path[len(prefix)] == '/'
}
