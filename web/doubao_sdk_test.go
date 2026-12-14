package web

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type sdkTransport func(*http.Request) (*http.Response, error)

func (f sdkTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestVerificationSDKRejectsUnexpectedBytesAndIsolatesRequests(t *testing.T) {
	hits := 0
	s := sdkCache{client: &http.Client{Transport: sdkTransport(func(r *http.Request) (*http.Response, error) {
		hits++
		if r.URL.Scheme != "https" || r.URL.RawQuery != "" || r.Header.Get("Cookie") != "" || r.Header.Get("Authorization") != "" || r.URL.Host == "untrusted.invalid" {
			t.Fatal("client input reached the SDK source")
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("untrusted script"))}, nil
	})}}
	for range 2 {
		r := httptest.NewRequest("GET", doubaoSDKPath+"?url=https://untrusted.invalid", nil)
		r.Header.Set("Cookie", "session_token=private")
		r.Header.Set("Authorization", "Bearer private")
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		if w.Code != 502 || strings.Contains(w.Body.String(), "untrusted") {
			t.Fatal("mismatched script was served")
		}
	}
	if hits != 3 {
		t.Fatalf("expected one bounded fallback pass, got %d requests", hits)
	}
}
