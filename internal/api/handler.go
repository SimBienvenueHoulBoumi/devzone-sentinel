package api

import (
	"encoding/json"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/links"
	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/repair"
	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/watch"
)

// Handler serves the JSON API.
type Handler struct {
	store        *watch.Store
	history      *repair.History
	links        links.LinkSource
	groupsHeader string
	Now          func() time.Time
	mux          *http.ServeMux
}

// NewHandler crée le handler HTTP de l'API.
// Il renvoie le type concret *Handler : les tests peuvent ainsi injecter Now ou
// la source de liens sans assertion de type, et main le passe toujours comme http.Handler.
func NewHandler(store *watch.Store, history *repair.History, links links.LinkSource, groupsHeader string) *Handler {
	h := &Handler{
		store:        store,
		history:      history,
		links:        links,
		groupsHeader: groupsHeader,
		Now:          time.Now,
		mux:          http.NewServeMux(),
	}
	h.mux.HandleFunc("/healthz", h.handleHealthz)
	h.mux.HandleFunc("/api/me", h.handleMe)
	h.mux.HandleFunc("/api/links", h.handleLinks)
	h.mux.HandleFunc("/api/apps", h.handleApps)
	h.mux.HandleFunc("/api/history", h.handleHistory)
	return h
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/healthz", "/api/me", "/api/links", "/api/apps", "/api/history":
		h.mux.ServeHTTP(w, r)
	default:
		writeError(w, http.StatusNotFound, "not_found")
	}
}

func (h *Handler) handleHealthz(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte("ok\n"))
}

func (h *Handler) handleMe(w http.ResponseWriter, r *http.Request) {
	groups := h.groups(r)
	gs := make([]string, 0, len(groups))
	for g := range groups {
		gs = append(gs, g)
	}
	sort.Strings(gs)
	writeJSON(w, http.StatusOK, map[string]any{
		"groups":       gs,
		"canPortal":    groups["portail"],
		"canSupervise": groups["superadmin"],
	})
}

func (h *Handler) handleLinks(w http.ResponseWriter, r *http.Request) {
	groups := h.groups(r)
	if !hasAny(groups, "portail", "superadmin") {
		writeError(w, http.StatusForbidden, "forbidden")
		return
	}
	// Un tableau vide doit sortir en "[]" et non en "null" : le frontend itère sur la liste.
	out := []links.Link{}
	if h.links != nil {
		if found := h.links.Links(); found != nil {
			out = found
		}
	}
	writeJSON(w, http.StatusOK, out)
}

func (h *Handler) handleApps(w http.ResponseWriter, r *http.Request) {
	groups := h.groups(r)
	if !groups["superadmin"] {
		writeError(w, http.StatusForbidden, "forbidden")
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
	}
	rows := []appRow{}
	if h.store != nil {
		for _, s := range h.store.Snapshot() {
			count := 0
			if h.history != nil {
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
	if h.history != nil {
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
		})
	}
	writeJSON(w, http.StatusOK, out)
}

func (h *Handler) groups(r *http.Request) map[string]bool {
	out := map[string]bool{}
	raw := r.Header.Get(h.groupsHeader)
	for _, part := range strings.Split(raw, ",") {
		v := strings.TrimSpace(part)
		if v != "" {
			out[v] = true
		}
	}
	return out
}

func hasAny(groups map[string]bool, allowed ...string) bool {
	for _, a := range allowed {
		if groups[a] {
			return true
		}
	}
	return false
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, code string) {
	writeJSON(w, status, map[string]string{"error": code})
}
