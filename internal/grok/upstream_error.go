package grok

import (
	"encoding/json"
	"errors"
	"net/http"
	"orchids-api/internal/grok/grokbase"
)

// Only this structured rejection proves that the request was refused before
// generation. A bare 429, transport error or successful tool turn cannot prove
// that replaying a hosted tool request is safe.
func isFreeUsageExhaustedError(err error) bool {
	var upstream *grokUpstreamError
	if !errors.As(err, &upstream) || upstream == nil || upstream.Status != http.StatusTooManyRequests {
		return false
	}
	return hasFreeUsageExhaustionCode([]byte(upstream.Body))
}

func hasFreeUsageExhaustionCode(body []byte) bool {
	var rejection struct {
		Code  string          `json:"code"`
		Error json.RawMessage `json:"error"`
	}
	if json.Unmarshal(body, &rejection) != nil {
		return false
	}
	if rejection.Code != "" {
		return rejection.Code == "subscription:free-usage-exhausted"
	}
	var nested struct {
		Code string `json:"code"`
	}
	return json.Unmarshal(rejection.Error, &nested) == nil && nested.Code == "subscription:free-usage-exhausted"
}

type grokUpstreamError = grokbase.UpstreamError

// newCLIUpstreamError builds a typed error with a sanitized header copy, a
// bounded body, and a CLI-prefixed message.
func newCLIUpstreamError(status int, header http.Header, body []byte) error {
	return grokbase.NewUpstreamError("grok cli upstream", status, header, body)
}

// upstreamStatus reads HTTP evidence from typed failures, including OAuth
// failures and wrapped synthetic cooldowns. Local prose carries no status.
func upstreamStatus(err error) int {
	if upstream, ok := errors.AsType[*grokUpstreamError](err); ok {
		return upstream.Status
	}
	if oauth, ok := errors.AsType[*cliOAuthError](err); ok {
		return oauth.status
	}
	return 0
}
