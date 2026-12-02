package loadbalancer

import (
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"orchids-api/internal/accountpolicy"
	"orchids-api/internal/store"
	"orchids-api/internal/testutil"
)

func TestDoubaoLateAuthVerdictDoesNotPoisonNewSessionOrCache(t *testing.T) {
	for _, rotate := range []bool{false, true} {
		t.Run(map[bool]string{false: "same-session", true: "new-login"}[rotate], func(t *testing.T) {
			mini := miniredis.RunT(t)
			s, err := store.New(store.Options{RedisAddr: mini.Addr(), RedisPrefix: "doubao-routing:", CredentialEncryptionKey: []byte("01234567890123456789012345678901")})
			testutil.NoError(t, err)
			t.Cleanup(func() { _ = s.Close() })
			acc := &store.Account{AccountType: "doubao", Enabled: true, Name: "admin", Weight: 2, ClientCookie: `{"sessionid":"synthetic-old"}`}
			testutil.NoError(t, s.CreateAccount(t.Context(), acc))
			stale := acc.Clone()
			acc.Enabled, acc.Name, acc.Weight = false, "new admin name", 9
			if rotate {
				acc.ClientCookie = `{"sessionid":"synthetic-new"}`
			}
			testutil.NoError(t, s.UpdateAccount(t.Context(), acc))
			lb := &LoadBalancer{Store: s, cachedAccounts: []*store.Account{acc.Clone()}}
			accountpolicy.Verdict{Status: "401", NeedsLogin: true, At: time.Now()}.Apply(stale)
			lb.PersistAppliedAccountStatus(t.Context(), stale, "synthetic failure")
			got, err := s.GetAccount(t.Context(), acc.ID)
			testutil.NoError(t, err)
			testutil.False(t, got.Enabled || got.Name != "new admin name" || got.Weight != 9, "request failure overwrote administrator settings")
			for _, observed := range []*store.Account{got, lb.cachedAccounts[0]} {
				testutil.False(t, rotate && (!store.AccountAuthActive(observed) || observed.StatusCode != ""), "old failure poisoned new login")
				testutil.False(t, !rotate && (store.AccountAuthActive(observed) || observed.StatusCode != "401"), "current rejection was lost")
			}
		})
	}
}
