package grok

import (
	"errors"
	"net/http"

	apperrors "orchids-api/internal/errors"
	"orchids-api/internal/grok/grokbase"
)

// grokRequestFailure separates terminal request/configuration failures from
// unusable credentials. Messages are stable and never relay upstream bodies.
func grokRequestFailure(err error) (grokbase.PoolAnswer, bool) {
	if errors.Is(err, errQualityEmpty) {
		return grokbase.PoolAnswer{Status: 503, Code: "empty_upstream_stream", Message: err.Error()}, true
	}
	if errors.Is(err, errQualityExhausted) {
		return grokbase.PoolAnswer{Status: 503, Code: "quality_degraded", Message: err.Error()}, true
	}
	switch ClassifyUpstreamError(err) {
	case UpstreamErrorContentRefusal:
		return grokRequestFailureByCode("content_policy_violation")
	case UpstreamErrorUpgradeRequired:
		return grokRequestFailureByCode("upstream_upgrade_required")
	default:
		return grokbase.PoolAnswer{}, false
	}
}

func grokRequestFailureByCode(code string) (grokbase.PoolAnswer, bool) {
	switch code {
	case "content_policy_violation":
		return grokbase.PoolAnswer{Status: http.StatusForbidden, Code: "content_policy_violation", Message: "The upstream declined this request because of its content policy."}, true
	case "upstream_upgrade_required":
		return grokbase.PoolAnswer{Status: http.StatusServiceUnavailable, Code: "upstream_upgrade_required", Message: apperrors.CategoryMessage("upstream_upgrade_required")}, true
	default:
		return grokbase.PoolAnswer{}, false
	}
}
