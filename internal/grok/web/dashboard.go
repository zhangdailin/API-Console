package web

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strconv"
	"strings"
	"time"

	"golang.org/x/net/publicsuffix"

	"orchids-api/internal/httpclient"
	"orchids-api/internal/store"
)

const (
	dashboardLogin = "/dashboard/api/auth/login"
	dashboardPlan  = "/dashboard/api/dashboard/get-plan-info"
	dashboardUsage = "/dashboard/api/dashboard/v2/usage-status?scope=user"
)

var errDashboardUnavailable = errors.New("personal weekly Dashboard quota unavailable")

// fetchDashboardQuota keeps Dashboard sessions transient and isolated from the
// shared Web client. Only the configured origin receives the account's SSO.
func (c *Client) fetchDashboardQuota(ctx context.Context, token, userID string) (store.GrokDashboardQuota, error) {
	var empty store.GrokDashboardQuota
	base, err := url.Parse(c.baseURL())
	if err != nil || base.Host == "" || base.User != nil || token == "" {
		return empty, errDashboardUnavailable
	}
	jar, _ := cookiejar.New(&cookiejar.Options{PublicSuffixList: publicsuffix.List})
	client := &http.Client{Transport: c.httpClient.Transport, Jar: jar,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	origin := base.Scheme + "://" + base.Host
	usageURL := origin + "/dashboard/usage"
	clearance, bm := c.cloudflareCookies()
	cookie := buildGrokCookie(token, clearance, bm)
	do := func(target *url.URL, post, api bool) (*http.Response, error) {
		method := http.MethodGet
		var body io.Reader
		if post {
			method = http.MethodPost
			body = strings.NewReader("{}")
		}
		req, err := http.NewRequestWithContext(ctx, method, target.String(), body)
		if err != nil {
			return nil, errDashboardUnavailable
		}
		req.Header.Set("User-Agent", c.userAgent())
		applyChromiumClientHints(req.Header, c.userAgent())
		if target.Scheme == base.Scheme && strings.EqualFold(target.Host, base.Host) {
			req.Header.Set("Cookie", cookie)
		}
		if api {
			req.Header.Set("Accept", "application/json")
			req.Header.Set("Origin", origin)
			req.Header.Set("Referer", usageURL)
			req.Header.Set("X-Cursor-Dashboard-Surface", "v2")
			if post {
				req.Header.Set("Content-Type", "application/json")
			}
		} else {
			req.Header.Set("Accept", "text/html,application/xhtml+xml")
		}
		resp, err := client.Do(req)
		if err != nil {
			return nil, errDashboardUnavailable
		}
		return resp, nil
	}

	// A replacement cookie can precede the ordinary Web identity refresh.
	// Never project its quota onto a Build account using the old identity.
	if userID = strings.TrimSpace(userID); userID != "" {
		isolated := *c
		isolated.httpClient = client
		identity, err := isolated.FetchSessionIdentity(ctx, token)
		if err != nil || identity.UserID != userID {
			return empty, errDashboardUnavailable
		}
	}
	target, _ := base.Parse(dashboardLogin + "?redirect_uri=" + url.QueryEscape(usageURL))
	usage, _ := base.Parse(dashboardUsage)
	for hop := 0; ; hop++ {
		if hop > 12 || !dashboardLoginOrigin(target, base) {
			return empty, errDashboardUnavailable
		}
		resp, err := do(target, false, false)
		if err != nil {
			return empty, err
		}
		resp.Body.Close()
		if resp.StatusCode >= 400 {
			return empty, errDashboardUnavailable
		}
		if dashboardSessionReady(jar.Cookies(usage)) {
			break
		}
		if resp.StatusCode < 300 || resp.StatusCode >= 400 {
			return empty, errDashboardUnavailable
		}
		target, err = resp.Location()
		if err != nil {
			return empty, errDashboardUnavailable
		}
	}

	read := func(path string, out any) error {
		target, _ := base.Parse(path)
		resp, err := do(target, path == dashboardPlan, true)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK || httpclient.DecodeContentEncoding(resp) != nil {
			return errDashboardUnavailable
		}
		const limit = 1 << 20
		raw, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
		if err != nil || len(raw) > limit || json.Unmarshal(raw, out) != nil {
			return errDashboardUnavailable
		}
		return nil
	}
	var plan struct {
		Merged bool `json:"isMerged"`
		Info   struct {
			Name   string `json:"planName"`
			Period string `json:"includedUsagePeriod"`
		} `json:"planInfo"`
	}
	if err := read(dashboardPlan, &plan); err != nil || !plan.Merged || plan.Info.Period != "INCLUDED_USAGE_PERIOD_WEEKLY" {
		return empty, errDashboardUnavailable
	}
	var status struct {
		Availability string `json:"availability"`
		Weekly       struct {
			Budget json.Number     `json:"budgetCents"`
			Used   json.Number     `json:"usedCents"`
			Reset  json.RawMessage `json:"resetsAt"`
		} `json:"weeklyIncludedUsage"`
	}
	if err := read(dashboardUsage, &status); err != nil || (status.Availability != "" && status.Availability != "available") {
		return empty, errDashboardUnavailable
	}
	q := store.GrokDashboardQuota{Plan: strings.TrimSpace(plan.Info.Name), BudgetCents: dashboardCents(status.Weekly.Budget),
		UsedCents: dashboardCents(status.Weekly.Used), ResetAt: dashboardReset(status.Weekly.Reset), SyncedAt: time.Now().UTC()}
	if !q.Current(q.SyncedAt) || strings.Contains(q.Plan, token) {
		return empty, errDashboardUnavailable
	}
	return q, nil
}

func dashboardLoginOrigin(target, base *url.URL) bool {
	if target.User != nil {
		return false
	}
	if target.Scheme == base.Scheme && strings.EqualFold(target.Host, base.Host) {
		return true
	}
	if target.Scheme != "https" || target.Port() != "" {
		return false
	}
	host := strings.ToLower(target.Hostname())
	for _, domain := range []string{"grok.com", "x.ai", "cursor.com", "cursor.sh", "workos.com"} {
		if host == domain || strings.HasSuffix(host, "."+domain) {
			return true
		}
	}
	return false
}

func dashboardSessionReady(cookies []*http.Cookie) bool {
	var token, origin, id bool
	for _, cookie := range cookies {
		if cookie.Value == "" {
			continue
		}
		switch cookie.Name {
		case "WorkosCursorSessionToken":
			token = true
		case "WorkosCursorXaiOrigin":
			origin = true
		case "workos_id":
			id = true
		}
	}
	return token && origin && id
}

func dashboardCents(number json.Number) int32 {
	text := strings.TrimSuffix(strings.TrimSuffix(number.String(), ".00"), ".0")
	n, err := strconv.ParseInt(text, 10, 32)
	if err != nil || n < 0 {
		return -1
	}
	return int32(n)
}

func dashboardReset(raw json.RawMessage) time.Time {
	var t time.Time
	if json.Unmarshal(raw, &t) == nil {
		return t.UTC()
	}
	var stamp struct {
		Seconds json.Number `json:"seconds"`
	}
	if json.Unmarshal(raw, &stamp) != nil {
		if json.Unmarshal(raw, &stamp.Seconds) != nil {
			return time.Time{}
		}
	}
	n, err := stamp.Seconds.Int64()
	if err != nil || n <= 0 {
		return time.Time{}
	}
	if n >= 1e12 {
		return time.UnixMilli(n).UTC()
	}
	return time.Unix(n, 0).UTC()
}
