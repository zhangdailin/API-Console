package util

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"orchids-api/internal/testutil"
)

func TestRetryWaitFitsRequestDeadlineWithoutChangingRetryAfter(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		testutil.False(t, !RetryWaitFits(ctx, 15*time.Second) || RetryWaitFits(ctx, time.Minute), "request deadline ignored")
		testutil.True(t, RetryWaitFits(context.Background(), time.Hour), "wait rejected without a deadline")
		cancel()
		testutil.False(t, RetryWaitFits(ctx, 0), "canceled context admitted retry")
	})
}
