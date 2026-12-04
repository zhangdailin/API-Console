package web

import (
	"errors"
	"fmt"
	"net/http"
	"testing"
)

func TestParseUpstreamStatusIgnoresGRPCStatusField(t *testing.T) {
	t.Parallel()
	if got := parseUpstreamStatus(errors.New("accept tos failed grpc_status=16 message=unauthenticated")); got != 0 {
		t.Fatalf("expected grpc_status=16 to yield HTTP status 0, got %d", got)
	}
	if got := parseUpstreamStatus(errors.New("grok upstream status=429 body=too_many_requests")); got != http.StatusTooManyRequests {
		t.Fatalf("expected status=429, got %d", got)
	}
	wrapped := fmt.Errorf("wrap: %w", newUpstreamError(http.StatusUnauthorized, nil, []byte("unauth")))
	if got := parseUpstreamStatus(wrapped); got != http.StatusUnauthorized {
		t.Fatalf("expected typed wrapped 401, got %d", got)
	}
}
