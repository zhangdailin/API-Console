package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"math/rand"
	"net/http"
	"orchids-api/internal/chatwire"
	"orchids-api/internal/debug"
	"orchids-api/internal/grok/grokbase"
	"orchids-api/internal/grok/ratelimit"
	"orchids-api/internal/util"
	"strconv"
	"strings"
	"time"
)

func parseRetryAfter(raw string) time.Duration {
	return ratelimit.ParseRetryAfter(raw, time.Now())
}

func parseUpstreamStatus(err error) int {
	if err == nil {
		return 0
	}
	if carrier, ok := errors.AsType[interface {
		error
		AttemptFailure() (grokbase.UpstreamFailure, bool)
	}](err); ok {
		if failure, has := carrier.AttemptFailure(); has && failure.Status > 0 {
			return failure.Status
		}
	}
	raw := err.Error()
	for offset := 0; offset < len(raw); {
		idx := strings.Index(raw[offset:], "status=")
		if idx < 0 {
			return 0
		}
		pos := offset + idx
		offset = pos + len("status=")
		if pos > 0 {
			prev := raw[pos-1]
			if prev == '_' || (prev >= 'a' && prev <= 'z') || (prev >= 'A' && prev <= 'Z') || (prev >= '0' && prev <= '9') {
				continue
			}
		}
		rest := raw[offset:]
		n := 0
		for n < len(rest) && rest[n] >= '0' && rest[n] <= '9' {
			n++
		}
		if n == 0 {
			continue
		}
		code, convErr := strconv.Atoi(rest[:n])
		if convErr != nil {
			continue
		}
		return code
	}
	return 0
}

func backoffDelay(baseDelay, retry429Delay, lastDelay time.Duration, attempt int, status int, retryAfter time.Duration) time.Duration {
	maxDelay := 30 * time.Second
	if retryAfter > 0 {
		if retryAfter > maxDelay {
			return maxDelay
		}
		return retryAfter
	}

	if status == http.StatusTooManyRequests {
		if retry429Delay > 0 {
			if retry429Delay > maxDelay {
				return maxDelay
			}
			return retry429Delay
		}
		if lastDelay <= 0 {
			lastDelay = baseDelay
		}
		upper := max(lastDelay*3, baseDelay)
		delay := baseDelay + time.Duration(rand.Int63n(int64(upper-baseDelay)+1))
		if delay > maxDelay {
			return maxDelay
		}
		return delay
	}

	if baseDelay <= 0 {
		baseDelay = 500 * time.Millisecond
	}
	exp := min(baseDelay*time.Duration(1<<max(0, attempt)), maxDelay)
	if exp <= 0 {
		return baseDelay
	}
	return time.Duration(rand.Int63n(int64(exp) + 1))
}

func (c *Client) doRequest(ctx context.Context, reqURL string, method string, body []byte, headers http.Header, asset bool) (*http.Response, error) {
	return c.doRequestWithHTTPClient(ctx, c.clientForAsset(asset), reqURL, method, body, headers, http.StatusOK, true)
}

func (c *Client) doAppChatRequest(ctx context.Context, reqURL string, body []byte, headers http.Header) (*http.Response, error) {
	return c.doRequestWithHTTPClient(ctx, c.clientForAppChat(), reqURL, http.MethodPost, body, headers, http.StatusOK, false)
}

func appChatRateLimitRequest(body []byte, headers http.Header) (token, model string) {
	if headers != nil {
		token = NormalizeSSOToken(headers.Get("Cookie"))
	}
	if len(body) == 0 {
		return token, ""
	}
	var payload map[string]any
	if json.Unmarshal(body, &payload) == nil {
		model = util.FirstNonEmpty(chatwire.ParseLooseStringAny(payload["modelName"]), chatwire.ParseLooseStringAny(payload["model"]))
	}
	return token, model
}

func (c *Client) doRequestWithHTTPClient(ctx context.Context, httpClient *http.Client, reqURL string, method string, body []byte, headers http.Header, okStatus int, retry429 bool) (*http.Response, error) {
	if okStatus == 0 {
		okStatus = http.StatusOK
	}
	if httpClient == nil {
		httpClient = http.DefaultClient
	}
	maxRetries := 0
	if c.cfg != nil && c.cfg.MaxRetries > 0 {
		maxRetries = c.cfg.MaxRetries
	}
	baseDelay := 1 * time.Second
	if c.cfg != nil && c.cfg.RetryDelay > 0 {
		baseDelay = time.Duration(c.cfg.RetryDelay) * time.Millisecond
	}
	retry429Delay := time.Duration(0)

	var lastStatus int
	var lastBody string
	lastDelay := baseDelay

	for attempt := 0; attempt <= maxRetries; attempt++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		req, err := http.NewRequestWithContext(ctx, method, reqURL, bytes.NewReader(body))
		if err != nil {
			return nil, err
		}
		reqHeaders := cloneHeaderShallow(headers, 1)
		reqHeaders.Set("x-xai-request-id", grokbase.RandomRequestID())
		req.Header = reqHeaders

		diagnosticAttempt := debug.BeginUpstream(ctx, method, reqURL, req.Header, body)
		resp, err := httpClient.Do(req)
		if err == nil {
			err = grokbase.PrepareUpstreamResponse(resp, c.cfg.GrokWebStreamIdleTimeout(), grokbase.WrapByteIdle)
		}
		if err != nil {
			resp = nil
		}
		diagnosticAttempt.Response(resp, err)
		if err != nil {
			if attempt >= maxRetries {
				return nil, err
			}
			delay := backoffDelay(baseDelay, retry429Delay, lastDelay, attempt, 0, 0)
			lastDelay = delay
			if !util.SleepWithContext(ctx, delay) {
				return nil, ctx.Err()
			}
			continue
		}
		resp.Body = diagnosticAttempt.CaptureBody(resp.Body)
		if resp.StatusCode == okStatus {
			return resp, nil
		}

		lastStatus = resp.StatusCode
		raw, headerCopy := grokbase.ReadBoundedResponse(resp)
		lastBody = string(raw)

		if lastStatus == http.StatusTooManyRequests {
			// Web/app-chat must use the same scoped registry as Build.
			// noteTeamRateLimit only recorded a raw TeamID key, while request
			// admission checks provider+account/team identities; that mismatch made
			// every later Web request miss the cooldown and hit upstream again.
			token, model := appChatRateLimitRequest(body, headers)
			if meta := noteScopedRateLimit(ctx, ProviderWeb, token, model, lastStatus, resp.Header, raw); meta != nil {
				if desc := meta.Describe(); desc != "" {
					lastBody = lastBody + " " + desc
				}
			}
			if retry429 && attempt < maxRetries {
				slog.Debug("doRequest retry triggered", "status", lastStatus, "attempt", attempt, "body", lastBody)
				retryAfter := parseRetryAfter(resp.Header.Get("Retry-After"))
				delay := backoffDelay(baseDelay, retry429Delay, lastDelay, attempt, lastStatus, retryAfter)
				lastDelay = delay
				if !util.SleepWithContext(ctx, delay) {
					return nil, ctx.Err()
				}
				continue
			}
			return nil, newUpstreamError(lastStatus, headerCopy, []byte(lastBody))
		}

		// Response-aware classification: Cloudflare/DPoP challenges are egress
		// problems, never account problems.
		switch ClassifyUpstreamResponse(lastStatus, resp.Header, raw) {
		case UpstreamErrorCloudflareChallenge:
			recordUpstreamChallenge("cloudflare")
		case UpstreamErrorDPoPChallenge:
			recordUpstreamChallenge("dpop")
		case UpstreamErrorGenericForbidden:
			recordGenericForbidden()
		}
		return nil, newUpstreamError(lastStatus, headerCopy, raw)
	}

	// Loop always returns; this trailing return satisfies the compiler.
	return nil, newUpstreamError(lastStatus, nil, []byte(lastBody))
}
