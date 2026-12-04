package grokbase

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"time"

	"orchids-api/internal/config"
	"orchids-api/internal/httpclient"
	"orchids-api/internal/util"
)

// StepContext bounds an individual background maintenance or refresh step when
// its parent context carries a longer (or no) deadline. Zero or negative
// timeout inherits ctx unchanged.
func StepContext(ctx context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
	if ctx == nil {
		ctx = context.Background()
	}
	if timeout <= 0 {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, timeout)
}

// PrepareUpstreamResponse decodes the body and applies the idle policy to
// successful responses. The caller owns transport errors and deadline mapping.
func PrepareUpstreamResponse(resp *http.Response, idle time.Duration, wrapIdle func(io.ReadCloser, time.Duration) io.ReadCloser) error {
	if err := httpclient.DecodeContentEncoding(resp); err != nil {
		_ = resp.Body.Close()
		return fmt.Errorf("grok upstream decode failed: %w", err)
	}
	if idle > 0 && resp.StatusCode >= 200 && resp.StatusCode < 300 && resp.Body != nil {
		resp.Body = wrapIdle(resp.Body, idle)
	}
	return nil
}

// NewBrowserClient selects the shared browser transport for a Grok config.
// It does not set a separate response-header timeout.
func NewBrowserClient(cfg *config.Config, timeout time.Duration) *http.Client {
	key := "direct"
	if cfg != nil {
		key = httpclient.GenerateProxyKeyFromConfig(cfg)
	}
	return httpclient.GetSharedBrowserHTTPClientWithLimits(key, timeout, 0, httpclient.ProxyFuncFromConfig(cfg), cfg)
}

// RandomRequestID returns the UUID v4 carried in Grok request headers.
func RandomRequestID() string {
	return util.RandomUUID()
}
