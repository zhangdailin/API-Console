package doubao

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	"orchids-api/internal/provider"
	"orchids-api/internal/store"
)

const maxModelMenuBytes = 1 << 20

const routeProvider = "doubao-web"

var modelMenuKey = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,79}$`)

type modelMenuMode struct {
	ID           string   `json:"mode_id"`
	AgentMode    int      `json:"agent_mode"`
	DefaultScene string   `json:"default_conversation_mode"`
	Scenes       []string `json:"conversation_mode_list"`
	Supported    []struct {
		Key string `json:"model_item_key"`
	} `json:"support_models"`
	ModelList struct {
		Items []modelMenuItem `json:"item_list"`
	} `json:"model_list"`
}

type modelMenuItem struct {
	Key    string                     `json:"model_item_key"`
	Name   string                     `json:"name"`
	Scenes []string                   `json:"conversation_mode_list"`
	Extra  map[string]json.RawMessage `json:"model_extra_params"`
	Effort struct {
		Default int `json:"default_level"`
	} `json:"reasoning_effort_config"`
	Action struct {
		Disabled bool `json:"disable_click"`
	} `json:"action_control"`
	Subscription struct {
		Upgrade bool `json:"need_upgrade"`
	} `json:"subscribe_config"`
}

func observeCatalog(ctx context.Context, env provider.Env, acc *store.Account) (provider.Observation, error) {
	client := newClientWithStore(acc, env.Config, env.Store)
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	jar := client.jar()
	target := client.baseURL() + "/alice/slot/mode_model/menu?" + client.commonQuery(client.acc, fingerprintQuery(jar))
	response, err := client.doJSON(ctx, http.MethodPost, target, []byte(`{"page_scene":"web_conversation"}`), jar, false, "application/json", "application/json")
	if err != nil {
		return provider.Observation{}, errors.New("Doubao model menu request failed")
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return provider.Observation{}, fmt.Errorf("Doubao model menu returned HTTP %d", response.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(response.Body, maxModelMenuBytes+1))
	if err != nil || len(raw) > maxModelMenuBytes {
		return provider.Observation{}, errors.New("Could not read the Doubao model menu")
	}
	menu, err := parseModelMenu(raw)
	if err != nil {
		return provider.Observation{}, err
	}
	seenAt, userID, session := time.Now(), client.acc.UserID, client.sessionVersion
	return provider.Observation{Record: func(target *store.Account, _ time.Time) bool {
		target.DoubaoCatalog = &store.DoubaoCatalogSnapshot{Models: menu, ObservedAt: seenAt, UserID: userID, Session: session}
		return true
	}}, nil
}

func parseModelMenu(raw []byte) ([]Model, error) {
	var response struct {
		Code json.RawMessage `json:"code"`
		Data struct {
			Enabled bool `json:"use_menu_conf_v2"`
			Menu    struct {
				UseModeList bool `json:"use_mode_model_list"`
				Modes       struct {
					Items []modelMenuMode `json:"item_list"`
				} `json:"mode_list"`
			} `json:"menu_conf_v2"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &response); err != nil {
		return nil, errors.New("Invalid Doubao model menu response")
	}
	if code := string(response.Code); code != "0" && code != `"0"` {
		return nil, errors.New("Doubao did not return a successful model menu")
	}
	menu := response.Data.Menu
	if !response.Data.Enabled || !menu.UseModeList || len(menu.Modes.Items) == 0 || len(menu.Modes.Items) > 16 {
		return nil, errors.New("Doubao did not return a supported model menu")
	}

	observedModes := make(map[string]bool, 2)
	byID, ordered := make(map[string]Model), make([]Model, 0)
	for _, mode := range menu.Modes.Items {
		scene, conv := modeValues(mode.ID, mode.AgentMode)
		if scene == "" {
			if mode.ID == "1" || mode.ID == "3" {
				return nil, errors.New("Invalid Doubao model menu agent mode")
			}
			continue
		}
		if observedModes[mode.ID] || mode.DefaultScene != scene || !slices.Contains(mode.Scenes, scene) ||
			len(mode.ModelList.Items) == 0 || len(mode.ModelList.Items) > 128 {
			return nil, errors.New("Invalid Doubao model menu mode")
		}
		observedModes[mode.ID] = true
		supported := make(map[string]bool, len(mode.Supported))
		for _, item := range mode.Supported {
			supported[item.Key] = true
		}
		for _, item := range mode.ModelList.Items {
			if item.Action.Disabled || item.Subscription.Upgrade ||
				(len(supported) != 0 && !supported[item.Key]) || !slices.Contains(item.Scenes, scene) {
				continue
			}
			name := strings.TrimSpace(item.Name)
			if !modelMenuKey.MatchString(item.Key) || name == "" || len(name) > 240 ||
				item.Effort.Default < 1 || item.Effort.Default > 8 {
				return nil, errors.New("Invalid Doubao model menu item")
			}
			route := Model{
				ID: "doubao-" + item.Key, Name: name, ModeID: mode.ID, ModelItemKey: item.Key,
				AgentMode: mode.AgentMode, ConversationMode: conv, ReasoningEffort: item.Effort.Default,
				ExtraParams: modelMenuExtraParams(item.Extra),
			}
			legacy := false
			for _, alias := range models {
				if alias.ModeID != route.ModeID || alias.ModelItemKey != route.ModelItemKey {
					continue
				}
				r := route
				r.ID = alias.ID
				if alias.DeepThink != 0 {
					r.Name, r.DeepThink, r.ReasoningEffort = alias.Name, alias.DeepThink, alias.ReasoningEffort
				}
				if _, duplicate := byID[r.ID]; duplicate {
					return nil, errors.New("Duplicate Doubao model menu item")
				}
				byID[r.ID], legacy = r, true
			}
			if !legacy {
				if _, reserved := FindModel(route.ID); reserved {
					return nil, errors.New("Doubao model menu collides with a stable alias")
				}
				if _, duplicate := byID[route.ID]; duplicate {
					return nil, errors.New("Duplicate Doubao model menu item")
				}
				byID[route.ID] = route
				ordered = append(ordered, route)
			}
		}
	}
	if len(byID) == 0 {
		return nil, errors.New("Doubao did not return any selectable models")
	}
	out := make([]Model, 0, len(byID)+len(models))
	for _, alias := range models {
		if observed, ok := byID[alias.ID]; ok {
			out = append(out, observed)
		} else if !observedModes[alias.ModeID] {
			// An office-only menu says nothing about the existing chat aliases.
			out = append(out, alias)
		}
	}
	return append(out, ordered...), nil
}

func modeValues(id string, agent int) (scene, conversationMode string) {
	switch {
	case id == "1" && agent == 2:
		return "chat", "1"
	case id == "3" && agent == 1:
		return "office", "2"
	default:
		return "", ""
	}
}

func modelMenuExtraParams(extra map[string]json.RawMessage) map[string]string {
	out := make(map[string]string)
	for _, key := range []string{"disable_cot_summary", "memory_profile", "model_type", "provider_id", "total_window_size"} {
		var value string
		if raw, ok := extra[key]; ok && json.Unmarshal(raw, &value) == nil && modelMenuKey.MatchString(value) {
			out[key] = value
		}
	}
	return out
}
