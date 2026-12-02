package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"orchids-api/internal/channel"
	"orchids-api/internal/loadbalancer"
	"orchids-api/internal/store"
	"orchids-api/internal/testutil"
)

func TestOpsPoolsReadOnlyScopeAndCapacity(t *testing.T) {
	a, s, _ := setupConfigAPI(t)
	tracker := loadbalancer.NewMemoryConnTracker()
	a.connTracker = tracker
	ctx := context.Background()
	accounts := []*store.Account{
		{AccountType: "cline", Name: "active", Enabled: true, MaxConcurrent: 4, ClineAccessToken: "must-not-leak", ClineRefreshToken: "never-refresh"},
		{AccountType: "cline", Name: "held", Enabled: true, StatusCode: "401", LastAttempt: time.Now()},
		{AccountType: "cline", Name: "disabled", Enabled: false},
		{AccountType: "workbuddy", Name: "other", Enabled: true},
	}
	for _, acc := range accounts {
		testutil.NoError(t, s.CreateAccount(ctx, acc))
	}
	for _, account := range accounts[:2] {
		release, ok := tracker.Reserve(t.Context(), account.ID, 0)
		testutil.True(t, ok, "failed to reserve a slot")
		defer release()
	}
	read := func(path string) map[string]any {
		t.Helper()
		rec := httptest.NewRecorder()
		a.HandleOpsPools(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != 200 {
			t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
		}
		var result map[string]any
		testutil.NoError(t, json.Unmarshal(rec.Body.Bytes(), &result))
		testutil.False(t, rec.Header().Get("Cache-Control") != "no-store", "capacity response may be cached")
		return result
	}
	all := read("/api/ops/pools")
	// The live traffic screen renders a fixed channel set; channels it hides
	// must not add a row here, or the screen's pool totals stop matching.
	testutil.False(t, len(all["rows"].([]any)) != len(channel.FlowDefinitions()), "the pool must retain one stable row per flow channel")
	scoped := read("/api/ops/pools?channel=cline")
	rows := scoped["rows"].([]any)
	row := rows[0].(map[string]any)
	if len(rows) != 1 || row["channel"] != "cline" || row["accounts_enabled"] != float64(2) || row["accounts_available"] != float64(1) || row["capacity_slots"] != float64(4) || row["occupied_slots"] != float64(1) || row["active_requests"] != float64(2) {
		t.Fatalf("wrong pool counts: %+v", row)
	}
	for _, key := range []string{"sampled_at"} {
		if _, err := time.Parse(time.RFC3339Nano, scoped[key].(string)); err != nil {
			t.Fatal(err)
		}
	}
	saved, err := s.GetAccount(ctx, accounts[0].ID)
	testutil.NoError(t, err)
	testutil.False(t, saved.ClineAccessToken != "must-not-leak" || saved.ClineRefreshToken != "never-refresh", "monitoring changed credentials")
	raw, _ := json.Marshal(scoped)
	testutil.False(t, len(raw) == 0, "empty response")
	for _, secret := range []string{"must-not-leak", "never-refresh"} {
		testutil.False(t, strings.Contains(string(raw), secret), "pool endpoint exposed credentials")
	}
	for _, r := range rows {
		for key := range r.(map[string]any) {
			testutil.False(t, key == "name" || key == "id" || key == "cline_access_token", "pool endpoint exposed account identity")
		}
	}
}

func TestOpsPoolsFailuresAreNotIdleCapacity(t *testing.T) {
	a, _, _ := setupConfigAPI(t)
	cases := []struct {
		method, path string
		status       int
	}{{"POST", "/api/ops/pools", 405}, {"GET", "/api/ops/pools?channel=unknown", 400}}
	for _, c := range cases {
		rec := httptest.NewRecorder()
		a.HandleOpsPools(rec, httptest.NewRequest(c.method, c.path, nil))
		if rec.Code != c.status {
			t.Fatalf("status %d expected %d", rec.Code, c.status)
		}
	}
	a.connTracker = failedMonitoringCounts{loadbalancer.NewMemoryConnTracker()}
	rec := httptest.NewRecorder()
	a.HandleOpsPools(rec, httptest.NewRequest("GET", "/api/ops/pools", nil))
	testutil.False(t, rec.Code != http.StatusServiceUnavailable, "failed Redis capacity read looked idle")
	a.connTracker = nil
	rec = httptest.NewRecorder()
	a.HandleOpsPools(rec, httptest.NewRequest("GET", "/api/ops/pools", nil))
	var result struct {
		Rows []struct {
			CapacityAvailable    bool `json:"capacity_available"`
			ConcurrencyAvailable bool `json:"concurrency_available"`
		}
	}
	testutil.NoError(t, json.Unmarshal(rec.Body.Bytes(), &result))
	testutil.False(t, rec.Code != 200 || len(result.Rows) != len(channel.FlowDefinitions()), "missing tracker must retain account counts")
	for _, row := range result.Rows {
		testutil.False(t, row.CapacityAvailable || row.ConcurrencyAvailable, "unknown capacity became zero capacity")
	}
	rec = httptest.NewRecorder()
	(&API{}).HandleOpsPools(rec, httptest.NewRequest("GET", "/api/ops/pools", nil))
	testutil.False(t, rec.Code != http.StatusServiceUnavailable, "missing store looked like a healthy empty pool")
}
