package util

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
)

// RandomHex returns size random bytes as lowercase hex. It is used for the
// synthetic identifiers the gateway mints, so a collision is not a correctness
// question but the output is still unpredictable.
func RandomHex(size int) string {
	if size <= 0 {
		return ""
	}
	buf := make([]byte, size)
	if _, err := rand.Read(buf); err != nil {
		return ""
	}
	return hex.EncodeToString(buf)
}

// RandomUUID returns a random RFC 4122 version-4 UUID string.
func RandomUUID() string {
	var buf [16]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return ""
	}
	buf[6] = (buf[6] & 0x0f) | 0x40
	buf[8] = (buf[8] & 0x3f) | 0x80
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x", buf[0:4], buf[4:6], buf[6:8], buf[8:10], buf[10:16])
}
