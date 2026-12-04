package middleware

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestAdminTokenMatchesRejectsWhitespaceOnlyAndMatchesBearerOrHeader(t *testing.T) {
	t.Parallel()
	req := httptest.NewRequest(http.MethodGet, "/admin/", nil)
	req.Header.Set("Authorization", "Bearer   ")
	if AdminTokenMatches(req, "   ") {
		t.Fatal("expected whitespace-only admin secret to be rejected")
	}
	req.Header.Set("Authorization", "Bearer s3cr3t")
	if !AdminTokenMatches(req, "s3cr3t") {
		t.Fatal("expected Bearer token to match")
	}
	if AdminTokenMatches(req, "s3cr3t-other") {
		t.Fatal("expected mismatched token to fail")
	}
	req2 := httptest.NewRequest(http.MethodGet, "/admin/", nil)
	req2.Header.Set("X-Admin-Token", "s3cr3t")
	if !IsAdminSessionOrTokenAuthenticated(req2, "s3cr3t") {
		t.Fatal("expected X-Admin-Token to authenticate")
	}
}
