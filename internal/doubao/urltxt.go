package doubao

import (
	"context"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"orchids-api/internal/httpclient"
	"orchids-api/internal/util"
)

const (
	urlTextMaxBytes       = 12 << 10
	urlTextMaxBytesBinary = 4 << 10
	maxExpandedURLBytes   = 32 << 10
	maxPromptURLs         = 3
	urlExpansionTimeout   = 8 * time.Second
)

// fetchURLText downloads a caller-supplied URL and returns it as prompt text.
//
// Doubao reads a URL written in the prompt through its own browsing path, but
// that path is the model's choice: it may answer from the link title alone. The
// gateway fetches the bytes itself so a file or page URL reliably reaches the
// model as content.
//
// The request is an SSRF sink, so it goes through the shared outbound guard:
// public addresses only, no credentials in the URL, bounded redirects, and the
// dial pinned to the validated address.
func (c *Client) fetchURLText(ctx context.Context, rawURL string) (string, bool, error) {
	proxy := httpclient.ProxyFuncFromConfig(c.cfg)
	target, err := httpclient.CheckRemoteFetchTarget(ctx, rawURL, proxy != nil)
	if err != nil {
		return "", false, err
	}
	client := httpclient.NewRemoteFetchClient(urlExpansionTimeout, proxy)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target.String(), nil)
	if err != nil {
		return "", false, err
	}
	req.Header.Set("User-Agent", c.userAgent())
	req.Header.Set("Accept", "text/*,application/json,application/xml;q=0.9,*/*;q=0.5")
	response, err := client.Do(req)
	if err != nil {
		return "", false, err
	}
	defer response.Body.Close()
	if response.StatusCode >= 400 {
		return "", false, fmt.Errorf("url fetch failed: status=%d", response.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, urlTextMaxBytes+1))
	if err != nil {
		return "", false, err
	}
	if !isTextPayload(body, response.Header.Get("Content-Type")) {
		return "", false, fmt.Errorf("url content is not text (%s)", util.FirstNonEmpty(response.Header.Get("Content-Type"), "unknown type"))
	}
	truncated := len(body) > urlTextMaxBytes
	if truncated {
		body = []byte(utf8Prefix(string(body), urlTextMaxBytes))
	}
	text := strings.ToValidUTF8(normalizeFetchedText(body), "\uFFFD")
	return utf8Prefix(text, urlTextMaxBytes), truncated || len(text) > urlTextMaxBytes, nil
}

// isTextPayload decides from the declared type and, when the type is absent or
// generic, from the bytes themselves.
func isTextPayload(body []byte, contentType string) bool {
	if mediaType, _, err := mime.ParseMediaType(contentType); err == nil {
		switch {
		case strings.HasPrefix(mediaType, "text/"):
			return true
		case mediaType == "application/json", mediaType == "application/xml", mediaType == "application/xhtml+xml":
			return true
		case strings.HasPrefix(mediaType, "image/"), strings.HasPrefix(mediaType, "audio/"), strings.HasPrefix(mediaType, "video/"):
			return false
		}
	}
	sample := utf8Prefix(string(body), urlTextMaxBytesBinary)
	return utf8.ValidString(sample) && !strings.ContainsRune(sample, 0)
}

// normalizeFetchedText trims a byte-order mark and normalizes line endings so the
// prompt does not carry transport artefacts.
func normalizeFetchedText(body []byte) string {
	text := strings.TrimPrefix(string(body), "\ufeff")
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = strings.ReplaceAll(text, "\r", "\n")
	return strings.TrimSpace(text)
}

// expandPromptURLs reads links from the current user turn only. Failed fetches
// leave the original link in the prompt for the provider to handle.
func expandPromptURLs(ctx context.Context, userText string, available int, fetch func(context.Context, string) (string, bool, error)) (string, error) {
	const suffix = "\n[Page content truncated.]\n"
	urls := promptURLs(userText, maxPromptURLs)
	if len(urls) == 0 {
		return "", ctx.Err()
	}
	fetchCtx, cancel := context.WithTimeout(ctx, urlExpansionTimeout)
	defer cancel()
	budget := min(available, maxExpandedURLBytes)
	var extra strings.Builder
	for _, rawURL := range urls {
		head := "\n\n[content of " + rawURL + "]\n"
		remaining := budget - extra.Len()
		if remaining <= len(suffix) {
			break
		}
		room := remaining - len(head)
		if room <= len(suffix) {
			continue
		}
		body, partial, err := fetch(fetchCtx, rawURL)
		if err := ctx.Err(); err != nil {
			return "", err
		}
		if fetchCtx.Err() != nil {
			break
		}
		if err != nil {
			continue
		}
		if body == "" {
			continue
		}
		if partial || len(body)+1 > room {
			body = utf8Prefix(body, room-len(suffix)) + suffix
		} else {
			body += "\n"
		}
		extra.WriteString(head)
		extra.WriteString(body)
	}
	return extra.String(), nil
}

func utf8Prefix(text string, n int) string {
	if n >= len(text) {
		return text
	}
	for n > 0 && !utf8.RuneStart(text[n]) {
		n--
	}
	return text[:n]
}

// promptURLs extracts distinct http(s) links in the order they appear.
func promptURLs(text string, limit int) []string {
	fields := strings.FieldsFunc(text, func(r rune) bool {
		switch r {
		case ' ', '\t', '\n', '\r', '"', '\'', '<', '>', '(', ')', '[', ']', '，', '。', '；', '、':
			return true
		}
		return false
	})
	seen := make(map[string]struct{}, limit)
	out := make([]string, 0, limit)
	for _, field := range fields {
		candidate := strings.TrimRight(field, ".,;:!?)]}\u3002\uff0c")
		if !isHTTPURL(candidate) {
			continue
		}
		if _, found := seen[candidate]; found {
			continue
		}
		seen[candidate] = struct{}{}
		out = append(out, candidate)
		if len(out) >= limit {
			break
		}
	}
	return out
}
