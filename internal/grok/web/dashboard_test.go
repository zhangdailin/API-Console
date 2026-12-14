package web

import (
	"encoding/json"
	"net/url"
	"testing"
	"time"

	"orchids-api/internal/store"
	"orchids-api/internal/testutil"
)

func TestDashboardRejectsAmbiguousWebLinks(t *testing.T) {
	a := &store.Account{ID: 1, AccountType: "grok", GrokProvider: "web", UserID: "one", Email: "person@example.test"}
	b := &store.Account{ID: 2, AccountType: "grok", GrokProvider: "build", Email: a.Email}
	testutil.True(t, store.GrokDashboardSources([]*store.Account{a, b})[b.ID] == nil)
	b.UserID = a.UserID
	duplicate := *a
	duplicate.ID = 3
	sources := store.GrokDashboardSources([]*store.Account{a, b, &duplicate})
	testutil.True(t, sources[b.ID] == nil)
	testutil.Equal(t, sources[a.ID], a)
}

func TestDashboardRejectsInvalidAmountsAndUnsafeRedirects(t *testing.T) {
	for _, input := range []string{"", "-1", "1.1", "2147483648", "1e10"} {
		testutil.Equal(t, dashboardCents(json.Number(input)), int32(-1))
	}
	testutil.Equal(t, dashboardCents("0.00"), int32(0))
	for _, raw := range []string{`"2030-01-01T00:00:00Z"`, `1893456000000`, `"1893456000"`, `{"seconds":"1893456000"}`} {
		testutil.Equal(t, dashboardReset(json.RawMessage(raw)), time.Unix(1893456000, 0).UTC())
	}
	base, _ := url.Parse("https://grok.com")
	for _, raw := range []string{"http://grok.com", "https://grok.com.example.org", "https://user@grok.com", "https://evil.invalid", "https://grok.com:8443"} {
		target, err := url.Parse(raw)
		testutil.NoError(t, err)
		testutil.False(t, dashboardLoginOrigin(target, base), raw)
	}
}
