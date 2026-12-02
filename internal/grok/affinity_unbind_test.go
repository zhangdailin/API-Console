package grok

import (
	"context"
	"orchids-api/internal/grok/grokbase"
	"testing"

	"orchids-api/internal/testutil"
)

func TestUnbindAffinityDropsTheSessionBinding(t *testing.T) {
	h := &Handler{}
	ctx := grokbase.WithSession(context.Background(), grokbase.Session{Key: "session-1", Model: "grok-4.6"})
	h.affinity.Bind(ctx, h.affinityStore(), ProviderBuild, 7)
	testutil.Equal(t, h.affinity.Account(ctx, h.affinityStore(), ProviderBuild), 7)

	h.affinity.Unbind(ctx, h.affinityStore(), ProviderBuild, 7)

	testutil.Equal(t, h.affinity.Account(ctx, h.affinityStore(), ProviderBuild), 0)
	// An unrelated account id must not clear the binding.
	h.affinity.Bind(ctx, h.affinityStore(), ProviderBuild, 7)
	h.affinity.Unbind(ctx, h.affinityStore(), ProviderBuild, 9)
	testutil.Equal(t, h.affinity.Account(ctx, h.affinityStore(), ProviderBuild), 7)
}
