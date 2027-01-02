package api

import (
	"net/http"
	"strconv"
	"time"

	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/clusters"
	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/repair"
)

func (h *Handler) handleApps(w http.ResponseWriter, r *http.Request) {
	groups := h.groups(r)
	if !groups["superadmin"] {
		writeError(w, http.StatusForbidden, "forbidden")
		return
	}
	sc, ok := h.scopeOf(w, r, false)
	if !ok {
		return
	}
	now := h.Now()
	type appRow struct {
		Namespace       string `json:"namespace"`
		Name            string `json:"name"`
		Kind            string `json:"kind"`
		Healthy         bool   `json:"healthy"`
		Reason          string `json:"reason"`
		Since           string `json:"since"`
		RepairsLastHour int    `json:"repairsLastHour"`
		// Part : application, service ou platform.
		Part clusters.Part `json:"part"`
	}
	catalog, _ := h.modules(r.Context())
	rows := []appRow{}
	if sc.store != nil {
		for _, s := range sc.store.Snapshot() {
			count := 0
			if h.history != nil && !sc.remote {
				count = h.history.CountSince(s.Key, now.Add(-time.Hour))
			}
			rows = append(rows, appRow{
				Namespace:       s.Key.Namespace,
				Name:            s.Key.Name,
				Kind:            s.Key.Kind,
				Healthy:         s.Healthy,
				Reason:          s.Reason,
				Since:           s.Since.UTC().Format(time.RFC3339),
				RepairsLastHour: count,
				Part:            clusters.PartOf(s.Key.Namespace, catalog, h.deploy.Options.Namespaces),
			})
		}
	}
	writeJSON(w, http.StatusOK, rows)
}

func (h *Handler) handleHistory(w http.ResponseWriter, r *http.Request) {
	groups := h.groups(r)
	if !groups["superadmin"] {
		writeError(w, http.StatusForbidden, "forbidden")
		return
	}
	sc, ok := h.scopeOf(w, r, true)
	if !ok {
		return
	}
	limit := 100
	if v := r.URL.Query().Get("limit"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			if n > 500 {
				n = 500
			}
			limit = n
		}
	}
	var entries []repair.Entry
	if h.history != nil && !sc.remote {
		entries = h.history.Entries()
	}
	if len(entries) > limit {
		entries = entries[:limit]
	}
	type histRow struct {
		Time      string `json:"time"`
		Namespace string `json:"namespace"`
		Name      string `json:"name"`
		Kind      string `json:"kind"`
		Action    string `json:"action"`
		Reason    string `json:"reason"`
		Result    string `json:"result"`
		DryRun    bool   `json:"dryRun"`
		Author    string `json:"author,omitempty"`
	}
	out := make([]histRow, 0, len(entries))
	for _, e := range entries {
		out = append(out, histRow{
			Time:      e.Time.UTC().Format(time.RFC3339),
			Namespace: e.Key.Namespace,
			Name:      e.Key.Name,
			Kind:      e.Key.Kind,
			Action:    string(e.Action),
			Reason:    e.Reason,
			Result:    e.Result,
			DryRun:    e.DryRun,
			Author:    e.Author,
		})
	}
	writeJSON(w, http.StatusOK, out)
}
