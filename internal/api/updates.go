package api

import (
	"errors"
	"log/slog"
	"net/http"

	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/updates"
)

// WithUpdates active GET et POST /api/updates (#220).
func (h *Handler) WithUpdates(svc *updates.Service) *Handler {
	h.updatesSvc = svc
	return h
}

// handleUpdates : GET lit les versions en service et disponibles ; POST lance la mise à jour (superadmin seulement).
// Pourquoi jamais d'office : une mise à jour redémarre les agents puis la console, l'administrateur choisit le moment.
func (h *Handler) handleUpdates(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		w.Header().Set("Allow", "GET, POST")
		writeError(w, http.StatusMethodNotAllowed, "method_not_allowed")
		return
	}
	if !h.groups(r)["superadmin"] {
		writeError(w, http.StatusForbidden, "forbidden")
		return
	}
	if h.updatesSvc == nil {
		writeError(w, http.StatusServiceUnavailable, "unavailable")
		return
	}
	if r.Method == http.MethodGet {
		st, err := h.updatesSvc.Status(r.Context())
		if err != nil {
			slog.Warn("updates status failed", "err", err)
			writeError(w, http.StatusServiceUnavailable, "unavailable")
			return
		}
		writeJSON(w, http.StatusOK, st)
		return
	}
	res, err := h.updatesSvc.Apply(r.Context(), deployAuthor(r))
	switch {
	case errors.Is(err, updates.ErrNothingToApply):
		writeError(w, http.StatusConflict, "no_update")
	case err != nil:
		slog.Warn("update failed", "err", err)
		writeError(w, http.StatusBadGateway, "update_failed")
	default:
		writeJSON(w, http.StatusAccepted, res)
	}
}
