package api

import (
	"context"
	"errors"
	"log/slog"
	"net/http"

	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/remote"
	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/watch"
)

// RemoteClusters donne l'état d'un cluster distant (implémenté par remote.Supervisor).
type RemoteClusters interface {
	Get(ctx context.Context, id string) (*remote.Cluster, error)
}

// WithRemote active le paramètre « cluster » des routes de supervision (#291).
func (h *Handler) WithRemote(r RemoteClusters) *Handler {
	h.remotes = r
	return h
}

// scope est le cluster lu par une requête de supervision.
type scope struct {
	store   *watch.Store
	metrics MetricsQuerier
	bus     EventsBus
	// remote : pas de réparation ni d'historique, ils appartiennent au cluster de la console.
	remote bool
}

// scopeOf lit le paramètre « cluster ». Sans lui, ou pour le cluster de la console, rien ne change.
// history : un journal passé reste vrai même si le cluster ne répond plus, alors qu'un état ou une mesure ne l'est plus.
// Faux : la réponse est déjà écrite. Les droits se vérifient avant : un refus ne dit pas si le cluster existe.
func (h *Handler) scopeOf(w http.ResponseWriter, r *http.Request, history bool) (scope, bool) {
	own := scope{store: h.store, metrics: h.metrics, bus: h.bus}
	id := r.URL.Query().Get("cluster")
	if id == "" {
		return own, true
	}
	if h.remotes == nil {
		writeError(w, http.StatusServiceUnavailable, "unavailable")
		return scope{}, false
	}
	c, err := h.remotes.Get(r.Context(), id)
	switch {
	case err == nil && c == nil:
		return own, true
	case err == nil, history && c != nil:
		return scope{store: c.Apps, metrics: c.Metrics, bus: c.Events, remote: true}, true
	case errors.Is(err, remote.ErrUnknown):
		writeError(w, http.StatusNotFound, "not_found")
	case errors.Is(err, remote.ErrAgentTooOld):
		writeError(w, http.StatusConflict, "agent_too_old")
	case errors.Is(err, remote.ErrNoData):
		writeError(w, http.StatusServiceUnavailable, "unavailable")
	default:
		slog.Error("remote cluster not read", "err", err)
		writeError(w, http.StatusServiceUnavailable, "unavailable")
	}
	return scope{}, false
}
