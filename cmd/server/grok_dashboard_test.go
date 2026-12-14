package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"orchids-api/internal/config"
	"orchids-api/internal/store"
	"orchids-api/internal/testutil"
)

func TestGrokDashboardIsSharedButNeverChangesRouting(t *testing.T) {
	var logins atomic.Int32
	var deny atomic.Bool
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if c, err := r.Cookie("sso"); err != nil || c.Value != "private-web-cookie" {
			t.Error("missing web session")
		}
		switch r.URL.Path {
		case "/api/auth/session":
			fmt.Fprint(w, `{"session":{"userId":"user-one"}}`)
		case "/dashboard/api/auth/login":
			logins.Add(1)
			http.Redirect(w, r, "/dashboard/return", http.StatusFound)
		case "/dashboard/return":
			for _, name := range []string{"WorkosCursorSessionToken", "WorkosCursorXaiOrigin", "workos_id"} {
				http.SetCookie(w, &http.Cookie{Name: name, Value: "private-login", Path: "/dashboard"})
			}
		case "/dashboard/api/dashboard/get-plan-info":
			if _, err := r.Cookie("WorkosCursorSessionToken"); err != nil || r.Method != "POST" {
				t.Error("missing dashboard login")
			}
			if deny.Load() {
				http.Error(w, "private refusal", 401)
				return
			}
			fmt.Fprint(w, `{"isMerged":true,"planInfo":{"planName":"Personal","includedUsagePeriod":"INCLUDED_USAGE_PERIOD_WEEKLY"}}`)
		case "/dashboard/api/dashboard/v2/usage-status":
			if r.URL.Query().Get("scope") != "user" || r.Method != "GET" || r.Header.Get("X-Cursor-Dashboard-Surface") != "v2" {
				t.Error("wrong usage request")
			}
			fmt.Fprintf(w, `{"availability":"available","weeklyIncludedUsage":{"budgetCents":"1000","usedCents":1250,"resetsAt":{"seconds":"%d"}}}`, time.Now().Add(time.Hour).Unix())
		default:
			http.NotFound(w, r)
		}
	}))
	defer up.Close()
	cfg := &config.Config{AdminUser: "admin", AdminPass: "secret", AdminToken: "admintoken", AdminPath: "/admin", GrokWebBaseURL: up.URL}
	mux, s, h := newRouteMux(t, "grok-dashboard:", cfg)
	e := newChannelE2EWith(t, mux, s, h, "sk-grok-dashboard")
	web := &store.Account{AccountType: "grok", GrokProvider: "web", UserID: "user-one", ClientCookie: "sso=private-web-cookie", Enabled: true, Subscription: "supergrok", StatusCode: "429", RateLimitFailures: 2}
	build := &store.Account{AccountType: "grok", GrokProvider: "build", CredentialType: "oauth", UserID: "user-one", OAuthAccessToken: "private-build", Enabled: true}
	for _, a := range []*store.Account{web, build} {
		testutil.NoError(t, s.CreateAccount(t.Context(), a))
	}
	before, err := s.GetAccount(t.Context(), web.ID)
	testutil.NoError(t, err)
	ids := fmt.Sprintf(`{"account_ids":[%d,%d]}`, build.ID, web.ID)
	const path = "/api/grok/dashboard/sync"
	resp := e.do(t, "POST", path, ids, false)
	e.readBody(t, resp)
	testutil.False(t, resp.StatusCode == 200)
	testutil.Equal(t, logins.Load(), int32(0))
	sync := func() string {
		r := e.do(t, "POST", path, ids, true)
		body := e.readBody(t, r)
		testutil.Equal(t, r.StatusCode, 200)
		testutil.MustNotContain(t, body, "private")
		return body
	}
	list := func() string {
		r := e.do(t, "GET", "/api/accounts", "", true)
		body := e.readBody(t, r)
		testutil.Equal(t, r.StatusCode, 200)
		testutil.MustNotContain(t, body, "private")
		return body
	}
	testutil.MustContain(t, sync(), `"ok":1`)
	testutil.Equal(t, logins.Load(), int32(1))
	var rows []struct {
		Quota *store.GrokDashboardQuota `json:"grok_dashboard_quota"`
	}
	testutil.NoError(t, json.Unmarshal([]byte(list()), &rows))
	testutil.Equal(t, len(rows), 2)
	for _, row := range rows {
		if row.Quota == nil || row.Quota.Plan != "Personal" || row.Quota.UsedCents != 1250 || row.Quota.BudgetCents != 1000 {
			t.Fatalf("bad shared quota: %+v", row.Quota)
		}
	}
	rotated := *web
	rotated.ClientCookie = "sso=another-login"
	testutil.Equal(t, len(s.GrokDashboardQuotas(t.Context(), store.GrokDashboardSources([]*store.Account{&rotated}))), 0)
	deny.Store(true)
	testutil.MustContain(t, sync(), `"failed":1`)
	testutil.False(t, strings.Contains(list(), "grok_dashboard_quota"))
	after, err := s.GetAccount(t.Context(), web.ID)
	testutil.NoError(t, err)
	testutil.Equal(t, after.StatusCode, before.StatusCode)
	testutil.Equal(t, after.AuthStatus, before.AuthStatus)
	testutil.Equal(t, after.RateLimitFailures, before.RateLimitFailures)
	testutil.Equal(t, after.Subscription, before.Subscription)
}
