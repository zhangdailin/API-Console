package web

import (
	"crypto/sha256"
	"encoding/base64"
	"strings"
)

// tokenCacheKey is a non-reversible key for a credential, safe for maps and logs.
func tokenCacheKey(token string) string {
	digest := sha256.Sum256([]byte(strings.TrimSpace(token)))
	return base64.RawURLEncoding.EncodeToString(digest[:])
}
