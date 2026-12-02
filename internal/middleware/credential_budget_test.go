package middleware

import (
	"context"
	"testing"
	"time"

	"orchids-api/internal/testutil"
)

func TestCredentialBackendFailureDoesNotLockOutValidLogins(t *testing.T) {
	limiter := &RateLimiter{maxAttempts: 1, window: time.Hour}
	for range 6 {
		valid, allowed, err := limiter.CheckCredentialsWithError("source", func() (bool, error) { return false, context.DeadlineExceeded })
		testutil.False(t, valid || !allowed || err != context.DeadlineExceeded, "backend outage spent the password failure budget")
	}
	valid, allowed, err := limiter.CheckCredentialsWithError("source", func() (bool, error) { return true, nil })
	testutil.False(t, !valid || !allowed || err != nil, "healthy authentication remained locked out after recovery")
	limiter.CheckCredentialsWithError("source", func() (bool, error) { return false, nil })
	_, allowed, err = limiter.CheckCredentialsWithError("source", func() (bool, error) { t.Fatal("exhausted budget verified credentials"); return true, nil })
	testutil.False(t, allowed || err != nil, "incorrect passwords did not spend the failure budget")
}
