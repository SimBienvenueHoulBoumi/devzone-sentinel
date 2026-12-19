package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/audit"
	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/clusters"
	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/links"
	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/metrics"
	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/repair"
	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/settings"
	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/watch"
)

// MetricsQuerier est la source des séries de métriques (implémentée par metrics.Store).
type MetricsQuerier interface {
	Query(q metrics.Query) []metrics.Series
}

// Handler serves the JSON API.
type Handler struct {
	store   *watch.Store
	history *repair.History
	links   links.LinkSource
	metrics MetricsQuerier
	bus     EventsBus
	// eventsToken est le jeton des sondes ; vide, POST /api/events répond 404.
	eventsToken string
	// probeLimit limite le débit de POST /api/events, toutes sondes confondues.
	probeLimit *tokenBucket
	// deploy regroupe les dépendances de l'API de déploiement ; vide, ses routes répondent 503.
	deploy DeployDeps
	// deployLimit limite les écritures de déploiement (POST et DELETE), toutes confondues.
	deployLimit *tokenBucket
	// settingsSvc porte les réglages (GET/PUT /api/settings) ; nil, ces routes répondent 503.
	settingsSvc *settings.Service
	// registry porte le registre des clusters (enregistrements, agents) ; nil, ses routes répondent 503.
	registry *clusters.Registry
	// auditSvc porte les instructions signées et les rapports d'audit ; nil, ses routes répondent 503.
	auditSvc *audit.Service
	// platformURL est l'URL de la plateforme, incluse dans la commande d'installation de l'agent.
	platformURL string
	// agentLimit limite le débit de /api/agents/*, par adresse.
	agentLimit   *ipLimiter
	groupsHeader string
	Now          func() time.Time
	// Heartbeat est la période du battement de cœur du flux SSE ; injectable pour les tests.
	Heartbeat time.Duration
	mux       *http.ServeMux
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
		Heartbeat:    sseDefaultHeartbeat,
		probeLimit:   newTokenBucket(probeRatePerMinute, time.Minute, time.Now),
		deployLimit:  newDeployLimit(time.Now),
		agentLimit:   newIPLimiter(agentRatePerMinute, time.Minute, time.Now),
		mux:          http.NewServeMux(),
	}
	h.mux.HandleFunc("/healthz", h.handleHealthz)
	h.mux.HandleFunc("/api/me", h.handleMe)
	h.mux.HandleFunc("/api/links", h.handleLinks)
	h.mux.HandleFunc("/api/apps", h.handleApps)
	h.mux.HandleFunc("/api/history", h.handleHistory)
	h.mux.HandleFunc("/api/metrics", h.handleMetrics)
	h.mux.HandleFunc("/api/events", h.handleEvents)
	h.mux.HandleFunc("/api/events/stream", h.handleEventsStream)
	h.mux.HandleFunc("/api/clusters", h.handleClusters)
	h.mux.HandleFunc("/api/clusters/registrations", h.handleClusterRegistrations)
	h.mux.HandleFunc("/api/clusters/", h.handleClusterAudit)
	h.mux.HandleFunc("/api/agents/register", h.handleAgentRegister)
	h.mux.HandleFunc("/api/agents/connect", h.handleAgentConnect)
	h.mux.HandleFunc("/api/setup", h.handleSetup)
	h.mux.HandleFunc("/api/deployments", h.handleDeployments)
	// Motif de sous-arbre : /api/deployments/{namespace}/{name} est découpé par handleDeploymentItem.
	h.mux.HandleFunc("/api/deployments/", h.handleDeploymentItem)
	h.mux.HandleFunc("/api/settings", h.handleSettings)
	h.mux.HandleFunc("/api/settings/status", h.handleSettingsStatus)
	h.mux.HandleFunc("/api/settings/secrets/gitlab-token", h.handleSettingsToken)
	return h
}

// WithMetrics branche la source de métriques. Sans elle, /api/metrics répond des séries vides.
// Pourquoi un setter : NewHandler garde sa signature, utilisée par tous les tests existants.
func (h *Handler) WithMetrics(m MetricsQuerier) *Handler {
	h.metrics = m
	return h
}

// WithEvents branche le bus d'événements et le jeton des sondes. Un jeton vide désactive POST /api/events.
// Pourquoi un setter : même raison que WithMetrics.
func (h *Handler) WithEvents(bus EventsBus, probeToken string) *Handler {
	h.bus = bus
	h.eventsToken = probeToken
	return h
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/healthz", "/api/me", "/api/links", "/api/apps", "/api/history", "/api/metrics", "/api/events", "/api/events/stream",
		"/api/clusters", "/api/clusters/registrations", "/api/agents/register", "/api/agents/connect", "/api/setup",
		"/api/deployments", "/api/settings", "/api/settings/status", "/api/settings/secrets/gitlab-token":
		h.mux.ServeHTTP(w, r)
	default:
		if strings.HasPrefix(r.URL.Path, "/api/deployments/") || strings.HasPrefix(r.URL.Path, "/api/clusters/") {
			h.mux.ServeHTTP(w, r)
			return
		}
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

// metricsParams regroupe les paramètres validés de /api/metrics.
type metricsParams struct {
	metric string
	scope  string
	unit   string
	name   string
	rng    time.Duration
	step   time.Duration
}

// metricsResponse est la réponse de /api/metrics ; l'unité est celle des valeurs de la série.
type metricsResponse struct {
	Metric string             `json:"metric"`
	Unit   string             `json:"unit"`
	Series []metricsSeriesRow `json:"series"`
}

// metricsSeriesRow est une série : ses labels et ses points [unix, valeur].
type metricsSeriesRow struct {
	Labels map[string]string `json:"labels"`
	Points [][2]float64      `json:"points"`
}

// handleMetrics sert les séries de métriques, réservé au superadmin comme /api/apps.
// Pourquoi la vérification des droits d'abord : un appelant sans droit ne doit pas apprendre si ses paramètres sont valides.
func (h *Handler) handleMetrics(w http.ResponseWriter, r *http.Request) {
	groups := h.groups(r)
	if !groups["superadmin"] {
		writeError(w, http.StatusForbidden, "forbidden")
		return
	}
	params, err := parseMetricsParams(r.URL.Query())
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request")
		return
	}

	now := h.Now()
	series := []metrics.Series{}
	if h.metrics != nil {
		series = h.metrics.Query(metrics.Query{
			Metric: params.metric,
			Scope:  params.scope,
			Unit:   params.unit,
			Name:   params.name,
			From:   now.Add(-params.rng),
			To:     now,
			Step:   params.step,
		})
	}

	out := metricsResponse{Metric: params.metric, Unit: params.unit, Series: make([]metricsSeriesRow, 0, len(series))}
	for _, s := range series {
		pts := make([][2]float64, 0, len(s.Points))
		for _, p := range s.Points {
			pts = append(pts, [2]float64{float64(p.Time.Unix()), p.Value})
		}
		out.Series = append(out.Series, metricsSeriesRow{
			Labels: map[string]string{"scope": s.Key.Scope, "name": s.Key.Name},
			Points: pts,
		})
	}
	writeJSON(w, http.StatusOK, out)
}

// parseMetricsParams valide les paramètres de /api/metrics ; toute valeur hors bornes est refusée (400).
// Pourquoi refuser plutôt que corriger : un pas silencieusement relevé fausserait la courbe affichée sans que personne ne le voie.
func parseMetricsParams(q url.Values) (metricsParams, error) {
	var p metricsParams

	p.metric = q.Get("metric")
	if p.metric != metrics.MetricCPU && p.metric != metrics.MetricMemory {
		return p, errBadParam
	}
	p.scope = q.Get("scope")
	if p.scope != metrics.ScopeNode && p.scope != metrics.ScopeNamespace && p.scope != metrics.ScopeApp {
		return p, errBadParam
	}
	p.unit = metrics.UnitFor(p.metric, p.scope)
	p.name = q.Get("name")

	p.rng = metrics.DefaultRange
	if v := q.Get("range"); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil || d <= 0 || d > metrics.MaxRange {
			return p, errBadParam
		}
		p.rng = d
	}

	p.step = metrics.DefaultStep
	if v := q.Get("step"); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil || d < metrics.MinStep {
			return p, errBadParam
		}
		p.step = d
	}
	return p, nil
}

// errBadParam signale un paramètre de requête invalide ; le détail n'est pas exposé au client.
var errBadParam = errors.New("paramètre invalide")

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
