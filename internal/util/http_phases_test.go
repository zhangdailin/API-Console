package util

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"orchids-api/internal/testutil"
)

func TestHTTPPhasesWithoutCaptureAndReusedConnection(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "ok") }))
	defer server.Close()
	client := server.Client()
	for i := range 2 {
		var phases map[string]int64
		var samples int
		ctx := WithHTTPPhaseObserver(context.Background(), func(v map[string]int64) { phases = v; samples++ })
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, server.URL, nil)
		req = TraceHTTPPhases(req)
		resp, err := client.Do(req)
		testutil.NoError(t, err)
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		FinishHTTPPhases(req)
		FinishHTTPPhases(req)
		testutil.Falsef(t, samples != 1, "header snapshot counted %d times", samples)
		if _, ok := phases["response_headers_ms"]; !ok {
			t.Fatal("missing header measurement")
		}
		if _, ok := phases["tls_ms"]; ok {
			t.Fatal("fabricated TLS stage")
		}
		testutil.False(t, i == 1 && phases["reused_connections"] != 1, "connection reuse lost")
	}
}
