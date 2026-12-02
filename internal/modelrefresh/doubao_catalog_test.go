package modelrefresh

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"orchids-api/internal/config"
	"orchids-api/internal/prompt"
	"orchids-api/internal/provider"
	"orchids-api/internal/store"
	"orchids-api/internal/testutil"
	"orchids-api/internal/upstream"
)

func TestDoubaoRefreshPublishesAndRoutesAccountMenu(t *testing.T) {
	s, cleanup := setupModelRefreshStore(t)
	defer cleanup()
	ctx := t.Context()
	accounts := []*store.Account{
		{AccountType: "doubao", Enabled: true, UserID: "catalog-a", ClientCookie: `{"sid":"a"}`},
		{AccountType: "doubao", Enabled: true, UserID: "catalog-b", ClientCookie: `{"sid":"b"}`},
	}
	for _, account := range accounts {
		testutil.NoError(t, s.CreateAccount(ctx, account))
	}
	var omitA, rotateA atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cookie, err := r.Cookie("sid")
		if err != nil {
			t.Error("missing account session")
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/alice/slot/mode_model/menu":
			raw, _ := io.ReadAll(r.Body)
			if r.Method != http.MethodPost || string(raw) != `{"page_scene":"web_conversation"}` {
				t.Errorf("unexpected catalog request: %s %s", r.Method, raw)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			if cookie.Value == "a" && omitA.Load() {
				_, _ = io.WriteString(w, `{"code":0,"data":{}}`)
				return
			}
			key, name := "5101", "Example Flash"
			if cookie.Value == "b" {
				key, name = "5102", "Example Pro"
			} else if rotateA.Load() {
				// Rotate the credential after the catalog read has admitted its
				// request, but before the returned menu can be persisted.
				if err := s.UpdateDoubaoSession(r.Context(), accounts[0].ID, store.DoubaoSessionPatch{
					Expected: store.DoubaoSessionVersion(accounts[0]), CookieChanged: true, Cookie: `{"sid":"rotated"}`,
				}); err != nil {
					t.Error(err)
					w.WriteHeader(http.StatusInternalServerError)
					return
				}
				key, name = "5103", "Stale observation"
			}
			_, _ = fmt.Fprintf(w, `{"code":0,"data":{"use_menu_conf_v2":true,"menu_conf_v2":{"use_mode_model_list":true,"mode_list":{"item_list":[{
				"mode_id":"3","agent_mode":1,"default_conversation_mode":"office","conversation_mode_list":["office"],"model_list":{"item_list":[
				{"item_id":9,"model_item_key":"9","name":"Auto","conversation_mode_list":["office"],"reasoning_effort_config":{"default_level":4}},
				{"item_id":10001,"model_item_key":%q,"name":%q,"conversation_mode_list":["office"],"reasoning_effort_config":{"default_level":3},"model_extra_params":{"provider_id":"example","memory_profile":"300k_230"}},
				{"item_id":10001,"model_item_key":"locked","name":"Locked","conversation_mode_list":["office"],"subscribe_config":{"need_upgrade":true},"reasoning_effort_config":{"default_level":3}}
				]}}]}}}}`, key, name)
		case "/im/conversation/create":
			_, _ = io.WriteString(w, `{"status_code":0,"downlink_body":{"create_conv_downlink_body":{"conversation_info":{"conversation_id":"101"}}}}`)
		case "/chat/completion":
			var req struct {
				Option struct {
					AgentMode int               `json:"agent_mode"`
					Init      map[string]string `json:"conversation_init_ext"`
					Aggregate map[string]string `json:"aggregate_params"`
					Config    struct {
						Key   string            `json:"model_item_key"`
						Think int               `json:"reasoning_effort"`
						Extra map[string]string `json:"model_extra_params"`
					} `json:"model_config"`
				} `json:"option"`
			}
			err := json.NewDecoder(r.Body).Decode(&req)
			o := req.Option
			if err != nil || cookie.Value != "a" || o.AgentMode != 1 || o.Aggregate["conversation_mode"] != "2" ||
				o.Init["mode_id"] != "3" || o.Init["model_item_key"] != "5101" || o.Config.Key != "5101" ||
				o.Config.Think != 3 || o.Config.Extra["memory_profile"] != "300k_230" || o.Aggregate["provider_id"] != "example" {
				t.Errorf("chat did not use the saved Office route: %+v, error=%v", o, err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			_, _ = io.WriteString(w, "event: CHUNK_DELTA\ndata: {\"text\":\"OK\"}\n\ndata: [DONE]\n\n")
		default:
			t.Errorf("unexpected catalog or chat path: %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	cfg := &config.Config{DoubaoBaseURL: server.URL, DoubaoRequestGapMS: 1}
	result, err := syncModelsForChannelConcurrent(ctx, cfg, s, "doubao", 2)
	testutil.NoError(t, err)
	testutil.Equal(t, result.Source, "doubao_web_menu")
	testutil.Equal(t, result.AccountsSuccess, 2)
	model, err := s.GetModelByChannelAndModelID(ctx, "doubao", "doubao-5101")
	testutil.NoError(t, err)
	testutil.Equal(t, model.Name, "Example Flash")
	testutil.Equal(t, model.UpstreamModel, "5101")
	_, err = s.GetModelByChannelAndModelID(ctx, "doubao", "doubao-locked")
	testutil.Error(t, err)
	_, err = s.GetModelByChannelAndModelID(ctx, "doubao", "doubao-think")
	testutil.NoError(t, err, "an Office-only menu must preserve the Chat aliases")

	a, err := s.GetAccount(ctx, accounts[0].ID)
	testutil.NoError(t, err)
	b, err := s.GetAccount(ctx, accounts[1].ID)
	testutil.NoError(t, err)
	testutil.True(t, provider.SupportsModel("doubao", a, model.ModelID))
	testutil.False(t, provider.SupportsModel("doubao", b, model.ModelID))
	spec, _ := provider.Lookup("doubao")
	err = spec.NewClient(a, cfg, s).SendRequestWithPayload(ctx, upstream.UpstreamRequest{
		Model: model.ModelID, Messages: []prompt.Message{{Role: "user", Content: prompt.MessageContent{Text: "Hello"}}},
	}, func(upstream.SSEMessage) {}, nil)
	testutil.NoError(t, err)

	omitA.Store(true)
	result, err = syncModelsForChannelConcurrent(ctx, cfg, s, "doubao", 2)
	testutil.NoError(t, err)
	testutil.True(t, result.Partial)
	testutil.Equal(t, result.Deleted, 0)
	_, err = s.GetModelByChannelAndModelID(ctx, "doubao", model.ModelID)
	testutil.NoError(t, err, "an empty account menu must not delete the last known route")

	omitA.Store(false)
	rotateA.Store(true)
	result, err = syncModelsForChannelConcurrent(ctx, cfg, s, "doubao", 2)
	testutil.NoError(t, err)
	testutil.True(t, result.Partial)
	_, err = s.GetModelByChannelAndModelID(ctx, "doubao", "doubao-5103")
	testutil.Error(t, err, "a menu from the old credential must not be published")
}
