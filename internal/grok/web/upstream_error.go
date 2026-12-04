package web

import (
	"net/http"
	"orchids-api/internal/grok/grokbase"
	"strings"
)

type grokUpstreamError = grokbase.UpstreamError

// newUpstreamError builds a typed error with a sanitized header copy and a
// bounded body.
func newUpstreamError(status int, header http.Header, body []byte) error {
	return grokbase.NewUpstreamError("", status, header, body)
}

// upstreamErrorBody extracts the body portion of a legacy plain error's text.
func upstreamErrorBody(err error) string {
	if err == nil {
		return ""
	}
	raw := err.Error()
	_, after, ok := strings.Cut(raw, "body=")
	if !ok {
		return ""
	}
	return after
}
