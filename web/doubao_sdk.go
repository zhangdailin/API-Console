package web

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"sync"
	"time"
)

// Only the pinned public SDK is mirrored. No request headers, account data,
// challenge parameters or answers pass through to the CDN.
const doubaoSDKPath = "/js/doubao/1.0.0.739/captcha.js"
const doubaoSDKDigest = "22870ad05d9f5c4d7cbf08fcdfd97982ff943c7e19ec8c6d5cb82b6f95b77f32"

const doubaoCDNs = "https://lf-rc1.yhgfb-cn-static.com https://lf-rc2.yhgfb-cn-static.com https://lf-cdn-tos.bytescm.com"

// The pinned SDK's WASM loader also uses dynamic JavaScript. Restrict that
// permission to the opaque verification document, never the admin page.
const doubaoFramePolicy = "sandbox allow-scripts; default-src 'none'; frame-ancestors 'self'; base-uri 'none'; form-action 'none'; " +
	"script-src 'unsafe-inline' 'unsafe-eval' blob: " + doubaoCDNs + "; " +
	"connect-src https://verify.zijieapi.com " + doubaoCDNs + "; " +
	"style-src 'unsafe-inline'; img-src data: blob: https:; media-src blob: https:; worker-src blob:; frame-src 'self' blob:"

var doubaoSDK = &sdkCache{client: &http.Client{
	Timeout:       4 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}}

type sdkCache struct {
	mu      sync.Mutex
	client  *http.Client
	data    []byte
	retryAt time.Time
}

func (s *sdkCache) load(ctx context.Context) []byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.data != nil || time.Now().Before(s.retryAt) {
		return s.data
	}
	for _, host := range []string{"lf-rc1.yhgfb-cn-static.com", "lf-rc2.yhgfb-cn-static.com", "lf-cdn-tos.bytescm.com"} {
		if ctx.Err() != nil {
			return nil
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+host+"/obj/rc-verifycenter/rmc-captcha/1.0.0.739/captcha.js", nil)
		if err != nil {
			continue
		}
		resp, err := s.client.Do(req)
		if err != nil {
			continue
		}
		raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		resp.Body.Close()
		sum := sha256.Sum256(raw)
		if err == nil && resp.StatusCode == http.StatusOK && hex.EncodeToString(sum[:]) == doubaoSDKDigest {
			s.data = raw
			return raw
		}
	}
	if ctx.Err() == nil {
		s.retryAt = time.Now().Add(30 * time.Second)
	}
	return nil
}

func (s *sdkCache) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	data := s.load(r.Context())
	if data == nil {
		w.Header().Set("Cache-Control", "no-store")
		http.Error(w, "Verification SDK unavailable", http.StatusBadGateway)
		return
	}
	w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cross-Origin-Resource-Policy", "cross-origin")
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Cache-Control", "public, max-age=86400")
	w.Write(data)
}
