package web

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"

	"orchids-api/internal/testutil"
)

func TestAssetVersionIsContentDerived(t *testing.T) {
	const script, stylesheet = "static/js/example.js", "static/css/example.css"
	fixture := func() fstest.MapFS {
		return fstest.MapFS{
			script:     {Data: []byte("let n = 1;")},
			stylesheet: {Data: []byte("p { color: blue; }")},
		}
	}
	base := assetVersionFor(fixture())
	if again := assetVersionFor(fixture()); base == "" || again != base {
		t.Fatalf("identical assets did not produce a stable version: %q, %q", base, again)
	}
	for path, changed := range map[string]string{
		script: "let n = 2;", stylesheet: "p { color: cyan; }",
	} {
		t.Run(path, func(t *testing.T) {
			assets := fixture()
			assets[path].Data = []byte(changed)
			if got := assetVersionFor(assets); got == base {
				t.Fatalf("editing %s did not invalidate the asset version %q", path, base)
			}
		})
	}
	if got, want := AssetVersion(), assetVersionFor(staticFS); got != want {
		t.Fatalf("embedded version = %q, want %q from the shipped assets", got, want)
	}
}

// TestLoginPageResolvesAssetVersion covers the static login page, which is the
// one asset URL that cannot read PageData.
func TestLoginPageResolvesAssetVersion(t *testing.T) {
	page, err := LoginPage()
	testutil.Falsef(t, err != nil, "LoginPage() error = %v", err)
	testutil.Falsef(t, bytes.Contains(page, []byte(assetVersionPlaceholder)), "LoginPage() still carries %q", assetVersionPlaceholder)
	want := []byte("main.css?v=" + AssetVersion())
	testutil.Falsef(t, !bytes.Contains(page, want), "LoginPage() does not link %s", want)
	testutil.True(t, strings.Contains(string(page), "<title>"), "LoginPage() does not look like the login page")
}

func TestStaticHandlerCachePolicy(t *testing.T) {
	handler := StaticHandler()
	tests := []struct {
		path string
		want string
	}{
		{"/css/main.css?v=release", "public, max-age=31536000, immutable"},
		{"/js/common.js?v=release", "public, max-age=31536000, immutable"},
		{"/css/main.css", "no-cache"},
		{"/login.html", "no-cache"},
	}

	for _, tt := range tests {
		t.Run(tt.path, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			request := httptest.NewRequest(http.MethodGet, tt.path, nil)
			handler.ServeHTTP(recorder, request)
			if got := recorder.Header().Get("Cache-Control"); got != tt.want {
				t.Fatalf("Cache-Control = %q, want %q", got, tt.want)
			}
			if recorder.Code != http.StatusOK {
				t.Fatalf("status = %d, want %d", recorder.Code, http.StatusOK)
			}
		})
	}
}

func TestDoubaoVerificationDocumentHasIsolatedPolicy(t *testing.T) {
	assets := StaticHandler()
	for _, url := range []string{"/js/doubao-verification.html?v=test", "/js/account-verification.js", "/login.html"} {
		w := httptest.NewRecorder()
		w.Header().Set("X-Frame-Options", "DENY")
		assets.ServeHTTP(w, httptest.NewRequest("GET", url, nil))
		testutil.Equal(t, w.Code, http.StatusOK)
		policy := w.Header().Get("Content-Security-Policy")
		if strings.HasPrefix(url, "/js/doubao-verification.html") {
			testutil.Equal(t, w.Header().Get("X-Frame-Options"), "SAMEORIGIN")
			testutil.Equal(t, w.Header().Get("Cache-Control"), "no-store")
			testutil.MustContainAll(t, policy, "sandbox allow-scripts;", "frame-ancestors 'self'", "blob:", "'unsafe-eval'", "https://verify.zijieapi.com")
			testutil.MustNotContain(t, policy, "allow-same-origin")
			testutil.MustContain(t, w.Body.String(), "bdCaptcha.CaptchaVerify")
		} else {
			testutil.Equal(t, w.Header().Get("X-Frame-Options"), "DENY")
			testutil.MustNotContain(t, policy, "unsafe-eval")
		}
	}
}
