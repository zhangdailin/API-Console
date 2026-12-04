// Package provider is the port every upstream channel implements.
//
// A channel is one Spec: how to build its inference client, what its catalog
// can answer, how to probe it, how to read its model catalog and how to keep
// one account current. Each channel package registers its own Spec from an
// init function, and every consumer — the shared inference pipeline, the
// refresh scheduler, model discovery, startup — iterates the registry instead
// of switching on a channel name.
//
// This package imports no channel implementation. That is the rule that keeps
// the seam usable by all three channels: the table used to live here together
// with imports of three of them, so a fourth could only be added by repeating
// the dispatch in each consumer.
package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"orchids-api/internal/channel"
	"orchids-api/internal/config"
	"orchids-api/internal/debug"
	"orchids-api/internal/store"
	"orchids-api/internal/upstream"
)

// HealthRefreshInterval is how often a channel's catalog and allowance
// snapshots are re-read by the background scheduler.
const HealthRefreshInterval = 30 * time.Minute

// Client is the inference contract of a channel that runs through the shared
// pipeline. onMessage receives the channel's stream as protocol-neutral events.
type Client interface {
	SendRequestWithPayload(ctx context.Context, req upstream.UpstreamRequest, onMessage func(upstream.SSEMessage), logger *debug.Logger) error
}

// Env is what a control-plane operation may use. Store is nil in a caller that
// only needs a read (a startup probe); an operation that persists must tolerate
// that by skipping the write.
type Env struct {
	Config *config.Config
	Store  *store.Store
}

// Probe is a credential-free reachability check run once at startup, so a
// blocked egress path shows up in the boot log instead of as a per-request 502.
type Probe struct {
	// Subject names the backend in the log line ("WorkBuddy backend").
	Subject string
	// Endpoint is the address reported next to the verdict.
	Endpoint string
	Run      func(ctx context.Context, cfg *config.Config) error
}

// NewProbe constructs a startup reachability probe descriptor.
func NewProbe(subject, endpoint string, run func(ctx context.Context, cfg *config.Config) error) *Probe {
	return &Probe{Subject: subject, Endpoint: endpoint, Run: run}
}

// Spec describes one channel. A nil field means the channel does not offer
// that facet, and every consumer must treat it as "nothing to do".
type Spec struct {
	ID channel.ID

	// NewClient builds the inference client for one account and gives it the
	// store, so a credential the upstream rotates during a request is written
	// back. It is nil for a channel that serves inference through its own
	// handler (Grok).
	NewClient func(acc *store.Account, cfg *config.Config, s *store.Store) Client

	// ValidateRequest rejects unsupported wire fields before normalization can
	// discard them and before the shared pipeline looks up or selects accounts.
	ValidateRequest func(json.RawMessage) error

	// Capabilities answers catalog questions for the shared pipeline.
	Capabilities Capabilities

	// Selection optionally repairs stale control-plane state before choosing
	// an inference account. Refresh must never start a paid generation.
	Selection *Selection

	Probe *Probe

	// Catalog reads the channel's upstream model catalog.
	Catalog *Catalog

	// Admin serves the management API: account identity, writes, verification,
	// output and login.
	Admin *Admin

	// Maintain brings one enabled account up to date: credential, catalog and
	// allowance, each on the channel's own cadence. It is called on every
	// scheduler tick and decides for itself whether anything is due.
	Maintain func(ctx context.Context, env Env, acc *store.Account)

	// SingleGenerationAttempt forbids transparent replay/account switching for
	// upstreams whose accepted request may already incur credits before output.
	SingleGenerationAttempt bool
	// ExactModelID disables shared implicit effort/alias model resolution.
	ExactModelID bool
	// SkipSharedCacheMarkers leaves this provider's tools and text untouched by
	// Anthropic-specific cache_control injection from the shared cache policy.
	SkipSharedCacheMarkers bool
	// ExplicitResume accepts the caller's explicit continuation opt-in header.
	// Unsupported providers reject the header rather than silently ignoring it.
	ExplicitResume bool

	// PublishModels reconciles routes backed by verified account state for a
	// channel that has no upstream model-list endpoint.
	PublishModels func(ctx context.Context, env Env) error
}

type Selection struct {
	NeedsRefresh func(*store.Account) bool
	Refresh      func(context.Context, Env, *store.Account) error
}

// specs is written only by Register during package initialization and read
// without a lock afterwards; the request path looks a channel up on every
// account selection.
var specs = map[channel.ID]Spec{}

// Register publishes a channel. It must be called from an init function.
//
// A channel that is not in internal/channel, or one registered twice, is a
// wiring mistake that would otherwise surface as a request silently served by
// the wrong implementation, so both stop the process at startup.
func Register(spec Spec) {
	if _, known := channel.DefinitionFor(spec.ID); !known {
		panic(fmt.Sprintf("provider: channel %q is not defined in internal/channel", spec.ID))
	}
	if _, dup := specs[spec.ID]; dup {
		panic(fmt.Sprintf("provider: channel %q registered twice", spec.ID))
	}
	specs[spec.ID] = spec
}

// Lookup returns the channel that owns an account type.
//
// The lookup is case-insensitive because account types are normalized to lower
// case when stored but reach this seam from an operator, an import file, or a
// URL path in whatever case they were written.
func Lookup(accountType string) (Spec, bool) {
	spec, ok := specs[channel.ID(strings.ToLower(strings.TrimSpace(accountType)))]
	return spec, ok
}

// All returns the registered channels in channel-definition order, so a caller
// that iterates them is deterministic.
func All() []Spec {
	definitions := channel.All()
	out := make([]Spec, 0, len(definitions))
	for _, definition := range definitions {
		if spec, ok := specs[definition.ID]; ok {
			out = append(out, spec)
		}
	}
	return out
}
