package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"orchids-api/internal/modelcatalog"
	"orchids-api/internal/store"
	"orchids-api/internal/testutil"
)

func TestPublicModelResponseUsesRouteCreatedAt(t *testing.T) {
	created := time.Date(2026, 9, 1, 12, 0, 0, 0, time.UTC)
	entry := publicModelResponse("grok-4.6", "grok", created)
	testutil.Equal(t, entry.Created, created.Unix())
	// A row stored before the field existed keeps the legacy placeholder.
	legacy := publicModelResponse("grok-4.6", "grok", time.Time{})
	testutil.Equal(t, legacy.Created, legacyModelCreated)
}

func TestGrokPublicCatalogUsesConfiguredModelIDs(t *testing.T) {
	h, s, _ := setupModelValidationHandler(t)
	publishModel(t, s,
		&store.Model{Channel: "Grok", ModelID: "grok-4.7"},
		&store.Model{Channel: "Grok", ModelID: "grok-4.6"},
		&store.Model{Channel: "Grok", ModelID: "grok-4.6-high"},
		&store.Model{Channel: "Grok", ModelID: "grok-4.7-offline", Status: store.ModelStatusOffline},
	)
	rec := httptest.NewRecorder()
	observeTestGrokCatalog(t, s)
	h.HandleModels(rec, httptest.NewRequest(http.MethodGet, "/grok/v1/models", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body)
	}
	var payload PublicModelsListResponse
	testutil.NoError(t, json.Unmarshal(rec.Body.Bytes(), &payload), "decode: %v")
	var ids []string
	for _, row := range payload.Data {
		ids = append(ids, row.ID)
	}
	if strings.Join(ids, ",") != "grok-4.6,grok-4.6-high,grok-4.7" {
		t.Fatalf("catalog invented or lost configured rows: %v", ids)
	}
}

// The catalog publishes bare model names: plane qualifiers such as build/ are
// routing details, and two routes that differ only by plane are the same public
// model. Resolution keeps accepting both spellings.
func TestPublicModelsPublishExternalIDs(t *testing.T) {
	h, s, _ := setupModelValidationHandler(t)
	publishModel(t, s,
		&store.Model{Channel: "Grok", ModelID: "grok-4.3"},
		&store.Model{Channel: "Grok", ModelID: "grok-4.5"},
		&store.Model{Channel: "Grok", ModelID: "grok-4.6"},
	)

	rec := httptest.NewRecorder()
	observeTestGrokCatalog(t, s)
	h.HandleModels(rec, httptest.NewRequest(http.MethodGet, "http://example.com/grok/v1/models", nil))
	testutil.Equal(t, rec.Code, http.StatusOK)
	var payload struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	testutil.NoError(t, json.Unmarshal(rec.Body.Bytes(), &payload), "decode: %v")
	seen := map[string]int{}
	for _, entry := range payload.Data {
		seen[entry.ID]++
	}
	for _, want := range []string{"grok-4.3", "grok-4.5", "grok-4.6"} {
		testutil.NotEqual(t, seen[want], 0)
	}
	for id := range seen {
		testutil.MustNotContain(t, id, "/")
	}
	testutil.Equal(t, seen["grok-4.6"], 1)
}

func TestHandleModelsPublishesGrok47GatewayDefault(t *testing.T) {
	h, s, _ := setupModelValidationHandler(t)
	publishModel(t, s, &store.Model{Channel: "Grok", ModelID: "grok-4.7", Provider: "build", UpstreamModel: "grok-4.7"})
	acc := &store.Account{AccountType: "grok", Enabled: true, GrokProvider: "build", CredentialType: "oauth", OAuthAccessToken: "test",
		GrokModelCatalog: []modelcatalog.Profile{{ModelID: "GROK-4.7", ReasoningEfforts: []string{"high", "medium", "low"}, DefaultReasoningEffort: "high"}}}
	testutil.NoError(t, s.CreateAccount(t.Context(), acc))
	rec := httptest.NewRecorder()
	h.HandleModels(rec, httptest.NewRequest(http.MethodGet, "/grok/v1/models", nil))
	var payload PublicModelsListResponse
	testutil.NoError(t, json.Unmarshal(rec.Body.Bytes(), &payload))
	testutil.Equal(t, len(payload.Data), 1)
	testutil.Equal(t, payload.Data[0].DefaultReasoningEffort, "medium")
	testutil.Equal(t, strings.Join(payload.Data[0].ReasoningEfforts, ","), "high,medium,low")
}

func TestHandleModelsPublishesConservativeEnabledBuildProfile(t *testing.T) {
	h, s, _ := setupModelValidationHandler(t)
	publishModel(t, s, &store.Model{Channel: "Grok", ModelID: "grok-4.6", Provider: "build", UpstreamModel: "grok-4.6"})

	ctx := context.Background()
	for _, acc := range []*store.Account{
		{AccountType: "grok", Enabled: true, CredentialType: "oauth", GrokProvider: "build", OAuthAccessToken: "one", GrokModelCatalog: []modelcatalog.Profile{{ModelID: "grok-4.6", ReasoningEfforts: []string{"low", "high", "xhigh"}, DefaultReasoningEffort: "high", SupportsReasoningEffort: true, SupportsBackendSearch: true, ContextWindow: 500000, MaxCompletionTokens: 100000}}},
		{AccountType: "grok", Enabled: true, CredentialType: "oauth", GrokProvider: "build", OAuthAccessToken: "two", GrokModelCatalog: []modelcatalog.Profile{{ModelID: "GROK-4.6", ReasoningEfforts: []string{"low", "high"}, DefaultReasoningEffort: "high", SupportsReasoningEffort: true, SupportsBackendSearch: false, ContextWindow: 256000, MaxCompletionTokens: 64000}}},
		{AccountType: "grok", Enabled: false, CredentialType: "oauth", GrokProvider: "build", OAuthAccessToken: "disabled", GrokModelCatalog: []modelcatalog.Profile{{ModelID: "grok-4.6", ReasoningEfforts: []string{"none"}, ContextWindow: 1, MaxCompletionTokens: 1}}},
	} {
		testutil.NoError(t, s.CreateAccount(ctx, acc), "CreateAccount: %v")
	}

	rec := httptest.NewRecorder()
	h.HandleModels(rec, httptest.NewRequest(http.MethodGet, "http://example.com/grok/v1/models", nil))
	testutil.Equal(t, rec.Code, http.StatusOK)
	var payload PublicModelsListResponse
	testutil.NoError(t, json.Unmarshal(rec.Body.Bytes(), &payload), "decode: %v")
	var got *PublicModelResponse
	for i := range payload.Data {
		if payload.Data[i].ID == "grok-4.6" {
			got = &payload.Data[i]
			break
		}
	}
	testutil.Falsef(t, got == nil, "grok-4.6 missing: %+v", payload.Data)
	testutil.Equal(t, strings.Join(got.ReasoningEfforts, ","), "low,high")
	testutil.Equal(t, got.DefaultReasoningEffort, "high")
	if got.SupportsReasoningEffort == nil || !*got.SupportsReasoningEffort || got.SupportsBackendSearch == nil || *got.SupportsBackendSearch {
		t.Fatalf("feature metadata=%+v", *got)
	}
	if got.ContextLength != 256000 || got.MaxInputTokens != 256000 || got.MaxOutputTokens != 64000 {
		t.Fatalf("dynamic budgets=%+v", *got)
	}
}

func TestGrokCatalogFiltersUnobservedDisabledAndBoundModels(t *testing.T) {
	h, s, _ := setupModelValidationHandler(t)
	ctx := context.Background()
	active := &store.Account{AccountType: "grok", Enabled: true, GrokModels: []string{"future-model", "grok-composer-2.5-fast"}, GrokModelCatalog: []modelcatalog.Profile{{ModelID: "future-model", Name: "Upstream Future", ReasoningEfforts: []string{"balanced"}, DefaultReasoningEffort: "balanced"}}}
	disabled := &store.Account{AccountType: "grok", Enabled: false, GrokModels: []string{"disabled-only"}}
	testutil.NoError(t, s.CreateAccount(ctx, active))
	testutil.NoError(t, s.CreateAccount(ctx, disabled))
	publishModel(t, s, &store.Model{Channel: "grok", ModelID: "future-model"}, &store.Model{Channel: "grok", ModelID: "grok-composer-2.5-fast"}, &store.Model{Channel: "grok", ModelID: "disabled-only"}, &store.Model{Channel: "grok", ModelID: "bound-alias", UpstreamModel: "future-model", BoundAccountIDs: []int64{disabled.ID}})
	rec := httptest.NewRecorder()
	h.HandleModels(rec, httptest.NewRequest(http.MethodGet, "/grok/v1/models", nil))
	testutil.Equal(t, rec.Code, http.StatusOK)
	var payload PublicModelsListResponse
	testutil.NoError(t, json.Unmarshal(rec.Body.Bytes(), &payload))
	testutil.Equal(t, len(payload.Data), 1)
	testutil.Equal(t, payload.Data[0].ID, "future-model")
	testutil.Equal(t, payload.Data[0].Name, "Upstream Future")
	codex := newCodexModelCatalog(payload.Data)
	testutil.Equal(t, codex.Models[0].SupportedReasoningLevels[0].Effort, "balanced")
	active.Enabled = false
	testutil.NoError(t, s.UpdateAccount(ctx, active))
	rec = httptest.NewRecorder()
	h.HandleModelByID(rec, httptest.NewRequest(http.MethodGet, "/grok/v1/models/future-model", nil))
	testutil.Equal(t, rec.Code, http.StatusNotFound)
}

// A Grok Web route answers through the chat bridge, which refuses the hosted
// search tools; the tools page read the missing flag as "supported" and sent
// x_search, which failed with "requires a native Responses provider".
func TestGrokWebRoutesPublishNoHostedSearch(t *testing.T) {
	h, s, _ := setupModelValidationHandler(t)
	publishModel(t, s, &store.Model{Channel: "Grok", ModelID: "grok-chat-fast", Provider: "web"})
	testutil.NoError(t, s.CreateAccount(context.Background(), &store.Account{AccountType: "grok", GrokProvider: "web", CredentialType: "sso", ClientCookie: "sso=x", Enabled: true}))

	rec := httptest.NewRecorder()
	h.HandleModels(rec, httptest.NewRequest(http.MethodGet, "http://example.com/grok/v1/models", nil))
	testutil.Equal(t, rec.Code, http.StatusOK)
	var payload struct {
		Data []struct {
			ID                    string `json:"id"`
			SupportsBackendSearch *bool  `json:"supports_backend_search"`
		} `json:"data"`
	}
	testutil.NoError(t, json.Unmarshal(rec.Body.Bytes(), &payload))
	found := false
	for _, entry := range payload.Data {
		if entry.ID != "grok-chat-fast" {
			continue
		}
		found = true
		testutil.True(t, entry.SupportsBackendSearch != nil && !*entry.SupportsBackendSearch, "a Web route must publish supports_backend_search=false")
	}
	testutil.True(t, found, "grok-chat-fast is listed")
}
