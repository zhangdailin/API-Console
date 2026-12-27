package grok

import (
	"context"
	"encoding/json"
	"log/slog"
	"math"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"orchids-api/internal/middleware"
	"orchids-api/internal/store"
)

type historyBucket struct {
	Label  string `json:"label"`
	Count  int    `json:"count"`
	Severe int    `json:"severe"`
}
type historyNode struct {
	Name     string  `json:"name"`
	Hits     int     `json:"hits"`
	Accounts int     `json:"accounts"`
	MaxTPS   float64 `json:"maxTPS"`
}
type historyAccount struct {
	ID      int64          `json:"id,string"`
	Name    string         `json:"name"`
	Email   string         `json:"email"`
	Enabled bool           `json:"enabled"`
	Found   bool           `json:"found"`
	Hits    int            `json:"hits"`
	MaxTPS  float64        `json:"maxTPS"`
	Last    time.Time      `json:"last"`
	Classes map[string]int `json:"classes"`
	Nodes   []string       `json:"nodes"`
}
type historyHit struct {
	store.GrokQualityEvent
	Class string  `json:"class"`
	TPS   float64 `json:"tps"`
}

func (h *Handler) saveQualityEvent(ctx context.Context, event store.GrokQualityEvent) {
	st := h.affinityStore()
	if st == nil || ctx.Err() != nil {
		return
	}
	event.RequestID = middleware.GetRequestID(ctx)
	if strings.HasPrefix(event.RequestID, "quality_") {
		return
	}
	event.CreatedAt = time.Now().UTC()
	write, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	if err := st.AppendGrokQuality(write, event); err != nil {
		slog.Warn("Grok quality journal unavailable", "account_id", event.AccountID, "error", err)
	}
}

func historyWindow(window string) (time.Duration, time.Duration, string) {
	switch window {
	case "1h":
		return time.Hour, 5 * time.Minute, "15:04"
	case "6h":
		return 6 * time.Hour, 20 * time.Minute, "15:04"
	case "24h":
		return 24 * time.Hour, time.Hour, "15:00"
	case "7d":
		return store.GrokHistoryRetention, 2 * time.Hour, "01-02 15:00"
	}
	return 0, 0, ""
}

func historyInt(params url.Values, key string, fallback int) int {
	v, err := strconv.Atoi(params.Get(key))
	if err != nil || v < 1 {
		return fallback
	}
	return v
}

func (p qualitySpeedPolicy) historyThresholds(params url.Values) qualitySpeedPolicy {
	for k, dst := range map[string]*float64{"softTPS": &p.soft, "hardTPS": &p.hard} {
		v, err := strconv.ParseFloat(params.Get(k), 64)
		if err == nil && v > 0 && !math.IsInf(v, 0) {
			*dst = v
		}
	}
	if p.hard <= p.soft {
		p.soft, p.hard = 500, 1000
	}
	p.minMS = int64(historyInt(params, "minGenMs", int(p.minMS)))
	if strict, err := strconv.ParseBool(params.Get("failClosed")); err == nil {
		p.strict = strict
	}
	return p
}

func (h *Handler) HandleQualityHistory(w http.ResponseWriter, r *http.Request) {
	params := r.URL.Query()
	window := params.Get("window")
	if window == "" {
		window = "24h"
	}
	duration, step, layout := historyWindow(window)
	if duration == 0 {
		http.Error(w, "invalid quality window", 400)
		return
	}
	st := h.affinityStore()
	if st == nil {
		http.Error(w, "quality storage unavailable", 503)
		return
	}
	now := time.Now().UTC()
	start := now.Add(-duration)
	series := make([]historyBucket, int(duration/step))
	for i := range series {
		series[i].Label = start.Add(time.Duration(i) * step).Format(layout)
	}
	speed := h.quality.speed.historyThresholds(params)
	minOutput := int64(historyInt(params, "minOutputTokens", 32))
	totals := map[string]int{"hits": 0, "accounts": 0, "stillEnabled": 0, "disabled": 0, "deleted": 0, "hard": 0, "soft": 0, "burst": 0, "thinking": 0}
	classes := map[string]string{"hard_tps": "hard", "soft_tps": "soft", "buffered_burst": "burst", "missing_thinking": "thinking"}
	maxTPS := 0.0
	recent := make([]historyHit, 0, 80)
	accounts := map[int64]*historyAccount{}
	nodes := map[string]*historyNode{}
	memberships := map[string]map[int64]bool{}
	err := st.WalkGrokQuality(r.Context(), start, now, func(e store.GrokQualityEvent) {
		class, tps := "missing_thinking", 0.0
		if e.Reason == "" {
			if e.Output < minOutput {
				return
			}
			class, tps, _ = speed.classify(e.Output, e.Reasoning, e.FirstMS, e.TotalMS)
			if class == "" {
				return
			}
		}
		totals["hits"]++
		totals[classes[class]]++
		maxTPS = max(maxTPS, tps)
		bucket := &series[e.CreatedAt.Sub(start)/step]
		bucket.Count++
		if class != "soft_tps" {
			bucket.Severe++
		}
		if len(recent) < 80 {
			recent = append(recent, historyHit{e, class, tps})
		}
		a := accounts[e.AccountID]
		if a == nil {
			a = &historyAccount{ID: e.AccountID, Name: e.AccountName, Last: e.CreatedAt, Classes: map[string]int{}}
			accounts[e.AccountID] = a
		}
		a.Hits++
		a.Classes[class]++
		a.MaxTPS = max(a.MaxTPS, tps)
		if e.CreatedAt.After(a.Last) {
			a.Last = e.CreatedAt
		}
		node := nodes[e.Node]
		if node == nil {
			node = &historyNode{Name: e.Node}
			nodes[e.Node] = node
			memberships[e.Node] = map[int64]bool{}
		}
		node.Hits++
		node.MaxTPS = max(node.MaxTPS, tps)
		if !memberships[e.Node][a.ID] {
			memberships[e.Node][a.ID] = true
			node.Accounts++
			a.Nodes = append(a.Nodes, e.Node)
		}
	})
	if err != nil {
		http.Error(w, "quality history unavailable", 503)
		return
	}
	ids := make([]string, 0, len(accounts))
	for id := range accounts {
		ids = append(ids, strconv.FormatInt(id, 10))
	}
	info, err := st.QualityAccountInfo(r.Context(), ids)
	if err != nil {
		http.Error(w, "account lookup unavailable", 503)
		return
	}
	totals["accounts"] = len(accounts)
	search := strings.ToLower(strings.TrimSpace(params.Get("search")))
	status, filter := params.Get("status"), params.Get("class")
	if status != "enabled" && status != "disabled" && status != "deleted" {
		status = ""
	}
	if _, ok := classes[filter]; !ok {
		filter = ""
	}
	minHits := historyInt(params, "minHits", 1)
	list := make([]*historyAccount, 0, len(accounts))
	for id, a := range accounts {
		current, found := info[id]
		a.Found, a.Enabled = found, current.Enabled
		state := "deleted"
		if found {
			if current.Name != "" {
				a.Name = current.Name
			}
			a.Email = current.Email
			state = "disabled"
			if a.Enabled {
				state = "enabled"
			}
		}
		if state == "enabled" {
			totals["stillEnabled"]++
		} else {
			totals[state]++
		}
		if status != "" && status != state || filter != "" && a.Classes[filter] == 0 || a.Hits < minHits {
			continue
		}
		if !strings.Contains(strings.ToLower(a.Name+" "+a.Email+" "+strconv.FormatInt(id, 10)), search) {
			continue
		}
		sort.Strings(a.Nodes)
		list = append(list, a)
	}
	sort.Slice(list, func(i, j int) bool {
		a, b := list[i], list[j]
		if a.Hits != b.Hits {
			return a.Hits > b.Hits
		}
		if a.MaxTPS != b.MaxTPS {
			return a.MaxTPS > b.MaxTPS
		}
		return a.ID < b.ID
	})
	routes := make([]*historyNode, 0, len(nodes))
	for _, node := range nodes {
		routes = append(routes, node)
	}
	sort.Slice(routes, func(i, j int) bool {
		if routes[i].Hits != routes[j].Hits {
			return routes[i].Hits > routes[j].Hits
		}
		return routes[i].Name < routes[j].Name
	})
	size := historyInt(params, "pageSize", 50)
	if size > 100 {
		size = 50
	}
	page := min(historyInt(params, "page", 1), max(1, (len(list)+size-1)/size))
	offset := (page - 1) * size
	end := min(len(list), offset+size)
	summary := map[string]any{"maxTPS": maxTPS}
	for k, v := range totals {
		summary[k] = v
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"window": window, "generatedAt": now, "series": series, "events": recent, "nodes": routes, "accounts": list[offset:end], "totals": summary,
		"thresholds":  map[string]any{"softTPS": speed.soft, "hardTPS": speed.hard, "minGenMs": speed.minMS, "minOutputTokens": minOutput, "failClosed": speed.strict},
		"accountPage": map[string]any{"page": page, "pageSize": size, "total": len(list), "hasMore": end < len(list)},
	})
}
