package grok

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"orchids-api/internal/audit"
	"strings"
	"testing"
	"time"

	"orchids-api/internal/store"
)

func TestQualityHistoryAcrossHandlers(t *testing.T) {
	t.Setenv("GROK_QUALITY_MODE", "observe")
	t.Setenv("GROK_QUALITY_SOFT_TPS", "500")
	t.Setenv("GROK_QUALITY_HARD_TPS", "1000")
	t.Setenv("GROK_QUALITY_SPEED_FAIL_CLOSED", "0")
	h, s, _ := setupValidationHandler(t)
	ctx := t.Context()
	accounts := []*store.Account{{Name: "Alpha", Enabled: true}, {Name: "Beta"}, {Name: "Gone", Enabled: true}}
	for _, a := range accounts {
		a.AccountType = "grok"
		a.OAuthAccessToken = "PRIVATE-TOKEN"
		if err := s.CreateAccount(ctx, a); err != nil {
			t.Fatal(err)
		}
	}
	write := func(i int, reason string, out int64) {
		a := accounts[i]
		h.saveQualityEvent(ctx, store.GrokQualityEvent{AccountID: a.ID, AccountName: a.Name, Node: "proxy-1", Reason: reason, Output: out, FirstMS: 1000, TotalMS: 2000})
	}
	write(0, "missing_reasoning", 0)
	write(0, "", 500)
	write(1, "", 1000)
	write(2, "", 400)
	if err := s.DeleteAccount(ctx, accounts[2].ID); err != nil {
		t.Fatal(err)
	}
	restarted := NewHandler(nil, h.lb)
	type result struct {
		Totals      map[string]float64
		Accounts    []historyAccount
		AccountPage struct {
			Page, Total int
			HasMore     bool
		}
		Events []historyHit
		Series []historyBucket
		Nodes  []historyNode
	}
	get := func(query string) result {
		w := httptest.NewRecorder()
		restarted.HandleQualityHistory(w, httptest.NewRequest("GET", "/api/grok/quality/history?"+query, nil))
		var data result
		if w.Code != 200 || strings.Contains(w.Body.String(), "PRIVATE-TOKEN") {
			t.Fatalf("history failed: %d", w.Code)
		}
		if err := json.Unmarshal(w.Body.Bytes(), &data); err != nil {
			t.Fatal(err)
		}
		return data
	}
	for window, count := range map[string]int{"1h": 12, "6h": 18, "24h": 24, "7d": 84} {
		data := get("pageSize=1&window=" + window)
		if len(data.Series) != count || data.Totals["hits"] != 3 || data.Totals["disabled"] != 1 || len(data.Accounts) != 1 || data.Accounts[0].ID != accounts[0].ID || !data.AccountPage.HasMore || len(data.Events) != 3 || data.Nodes[0].Accounts != 2 {
			t.Fatalf("%s: %+v", window, data)
		}
		if b := data.Series[count-1]; b.Count != 3 || b.Severe != 2 {
			t.Fatal(b)
		}
	}
	data := get("status=deleted&softTPS=350")
	if data.Totals["hits"] != 4 || len(data.Accounts) != 1 || data.Accounts[0].Name != "Gone" || data.Accounts[0].Found {
		t.Fatal(data)
	}
	data = get("search=ALPH&class=soft_tps&minHits=2")
	if len(data.Accounts) != 1 || data.Accounts[0].Hits != 2 || len(data.Events) != 3 {
		t.Fatal(data)
	}
	data = get("page=999&pageSize=1")
	if data.AccountPage.Page != 2 || data.Accounts[0].ID != accounts[1].ID {
		t.Fatal(data)
	}
	w := httptest.NewRecorder()
	h.HandleQualityHistory(w, httptest.NewRequest("GET", "/?window=42h", nil))
	if w.Code != 400 {
		t.Fatal(w.Code)
	}
}

func TestQualityHistoryFallbackOnce(t *testing.T) {
	t.Setenv("GROK_QUALITY_MODE", "retry")
	t.Setenv("GROK_QUALITY_MAX_ATTEMPTS", "1")
	t.Setenv("GROK_QUALITY_ON_EXHAUSTED", "fail_open")
	t.Setenv("GROK_QUALITY_PROXIES", "")
	h, st, _ := setupValidationHandler(t)
	ctx := t.Context()
	sess := &chatAccountSession{acc: &store.Account{ID: 11, Name: "test"}}
	call := func() (*http.Response, error) {
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(qualityFixture(strings.Repeat("private prompt", 12))))}, nil
	}
	var client *http.Client
	resp, err := h.qualityRequest(ctx, sess, map[string]any{"model": "grok-4.7", "reasoning": map[string]any{"effort": "low"}}, call, nil, func() bool { return true }, true, &client)()
	if err != nil {
		t.Fatal(err)
	}
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	sess.quality.started = time.Now().Add(-time.Second * 3)
	h.scoreQualitySpeed(ctx, sess, chatOutcome{FirstToken: time.Now().Add(-time.Second), Finish: "stop", UsageSource: audit.UsageSourceUpstream, Usage: map[string]any{"completion_tokens": 2000}})
	count := 0
	err = st.WalkGrokQuality(ctx, time.Now().Add(-time.Hour), time.Now(), func(e store.GrokQualityEvent) {
		count++
		raw, _ := json.Marshal(e)
		if strings.Contains(string(raw), "private prompt") || e.Reason != "missing_reasoning" || e.Model != "grok-4.7" || e.Attempt != 1 {
			t.Fatal("incorrect event")
		}
	})
	if err != nil || count != 1 {
		t.Fatal(count, err)
	}
}
