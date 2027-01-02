package api

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"

	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/repair"
)

// RepairService suit les incidents et lance une action acceptée (implémenté par repair.Repairer).
type RepairService interface {
	Status(ctx context.Context) repair.Status
	Apply(ctx context.Context, id, author string) error
}

// WithRepairs active /api/repairs (#233).
func (h *Handler) WithRepairs(svc RepairService) *Handler {
	h.repairsSvc = svc
	return h
}

// handleRepairs : GET /api/repairs, incidents en cours et réparations (superadmin).
func (h *Handler) handleRepairs(w http.ResponseWriter, r *http.Request) {
	if !h.allowRepairs(w, r, http.MethodGet) {
		return
	}
	sc, ok := h.scopeOf(w, r, true)
	if !ok {
		return
	}
	if sc.remote {
		// Les réparations d'un cluster distant appartiennent à son agent : la console n'en lance aucune.
		writeJSON(w, http.StatusOK, repair.Status{Mode: repair.ModeOff, Problems: []repair.Problem{}})
		return
	}
	writeJSON(w, http.StatusOK, h.repairsSvc.Status(r.Context()))
}

// handleRepairApply : POST /api/repairs/{id}/apply, accepte l'action d'un incident (superadmin).
func (h *Handler) handleRepairApply(w http.ResponseWriter, r *http.Request) {
	id, ok := strings.CutSuffix(strings.TrimPrefix(r.URL.Path, "/api/repairs/"), "/apply")
	if !ok || id == "" || strings.Contains(id, "/") {
		writeError(w, http.StatusNotFound, "not_found")
		return
	}
	if !h.allowRepairs(w, r, http.MethodPost) {
		return
	}
	// Pourquoi WithoutCancel : une page fermée pendant l'envoi ne doit pas laisser une action sans trace.
	err := h.repairsSvc.Apply(context.WithoutCancel(r.Context()), id, deployAuthor(r))
	var unavailable *repair.UnavailableError
	switch {
	case err == nil, errors.Is(err, repair.ErrNoAnswer):
		writeJSON(w, http.StatusAccepted, map[string]string{"id": id})
	case errors.Is(err, repair.ErrExpired):
		writeError(w, http.StatusConflict, "expired")
	case errors.Is(err, repair.ErrAlreadyApplied):
		writeError(w, http.StatusConflict, "already_applied")
	case errors.Is(err, repair.ErrOff):
		writeError(w, http.StatusConflict, "repairs_off")
	case errors.Is(err, repair.ErrAlertOnly):
		writeError(w, http.StatusConflict, "alert_only")
	case errors.Is(err, repair.ErrBusy):
		writeError(w, http.StatusConflict, "busy")
	case errors.As(err, &unavailable):
		writeError(w, http.StatusConflict, unavailable.Reason)
	default:
		slog.Warn("repair failed", "err", err)
		writeError(w, http.StatusBadGateway, "repair_failed")
	}
}

// allowRepairs contrôle la méthode, le rôle et la présence du service ; elle répond elle-même en cas de refus.
func (h *Handler) allowRepairs(w http.ResponseWriter, r *http.Request, method string) bool {
	switch {
	case r.Method != method:
		w.Header().Set("Allow", method)
		writeError(w, http.StatusMethodNotAllowed, "method_not_allowed")
	case !h.groups(r)["superadmin"]:
		writeError(w, http.StatusForbidden, "forbidden")
	case h.repairsSvc == nil:
		writeError(w, http.StatusServiceUnavailable, "unavailable")
	default:
		return true
	}
	return false
}
