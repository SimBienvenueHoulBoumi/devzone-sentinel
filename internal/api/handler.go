package api

import (
	"encoding/json"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/audit"
	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/clusters"
	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/links"
	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/members"
	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/metrics"
	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/repair"
	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/settings"
	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/updates"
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
	// auditSvc carries signed instructions and audit reports; when nil, its routes return 503.
	auditSvc *audit.Service
	// updatesSvc compare les versions et applique une mise à jour à la demande (#220) ; nil, /api/updates répond 503.
	updatesSvc *updates.Service
	// repairsSvc suit les incidents et lance les actions acceptées (#233) ; nil, /api/repairs répond 503.
	repairsSvc RepairService
	// membersSvc porte la gestion des membres (Zitadel) ; nil, /api/members répond 503.
	membersSvc *members.Service
	// membersLimit limite les écritures de membres, toutes confondues.
	membersLimit *tokenBucket
	// platformURL est l'URL de la plateforme, incluse dans la commande d'installation de l'agent.
	platformURL string
	// platformCAFile : autorité du certificat de la plateforme (PEM), publiée aux agents ; vide, aucune.
	platformCAFile string
	// localCluster : lancement hors cluster sans registre (#99), le cluster du kubeconfig est surveillé directement.
	localCluster bool
	// agentLimit limite le débit de /api/agents/*, par adresse.
	agentLimit *ipLimiter
	// remotes porte l'état des clusters distants (#291) ; nil, le paramètre « cluster » répond 503.
	remotes      RemoteClusters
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
	h.mux.HandleFunc("/api/agents/ca.crt", h.handleAgentCA)
	h.mux.HandleFunc("/api/setup", h.handleSetup)
	h.mux.HandleFunc("/api/deployments", h.handleDeployments)
	// Motif de sous-arbre : /api/deployments/{namespace}/{name} est découpé par handleDeploymentItem.
	h.mux.HandleFunc("/api/deployments/", h.handleDeploymentItem)
	h.mux.HandleFunc("/api/settings", h.handleSettings)
	h.mux.HandleFunc("/api/updates", h.handleUpdates)
	h.mux.HandleFunc("/api/repairs", h.handleRepairs)
	h.mux.HandleFunc("/api/repairs/", h.handleRepairApply)
	h.mux.HandleFunc("/api/members", h.handleMembers)
	h.mux.HandleFunc("/api/members/", h.handleMemberItem)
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
		"/api/clusters", "/api/clusters/registrations", "/api/agents/register", "/api/agents/connect", "/api/agents/ca.crt", "/api/setup",
		"/api/deployments", "/api/settings", "/api/settings/status", "/api/settings/secrets/gitlab-token", "/api/members", "/api/updates", "/api/repairs":
		h.mux.ServeHTTP(w, r)
	default:
		if strings.HasPrefix(r.URL.Path, "/api/deployments/") || strings.HasPrefix(r.URL.Path, "/api/clusters/") ||
			strings.HasPrefix(r.URL.Path, "/api/members/") || strings.HasPrefix(r.URL.Path, "/api/repairs/") {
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
		"canPortal":    canPortal(groups),
		"canSupervise": groups["superadmin"],
	})
}

// linkView : lien et droit de l'appelant sur le service.
type linkView struct {
	links.Link
	Allowed bool `json:"allowed"`
}

func (h *Handler) handleLinks(w http.ResponseWriter, r *http.Request) {
	groups := h.groups(r)
	if !canPortalOrSupervise(groups) {
		writeError(w, http.StatusForbidden, "forbidden")
		return
	}
	// Un tableau vide doit sortir en "[]" et non en "null" : le frontend itère sur la liste.
	out := []linkView{}
	if h.links != nil {
		for _, l := range h.links.Links() {
			out = append(out, linkView{Link: l, Allowed: l.AllowedFor(groups)})
		}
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

// RolePortal ouvre la console.
const RolePortal = "portal"

// canPortal : porteur du rôle de la console.
func canPortal(groups map[string]bool) bool { return groups[RolePortal] }

// canPortalOrSupervise : rôle de la console ou superadmin.
func canPortalOrSupervise(groups map[string]bool) bool {
	return canPortal(groups) || groups["superadmin"]
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, code string) {
	writeJSON(w, status, map[string]string{"error": code})
}
