package api

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"

	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/audit"
	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/clusters"
)

// WithAudit branche le service d'audit (instructions signées, rapports). Sans lui ou sans clé, ses routes répondent 503.
// Pourquoi un setter : même raison que WithMetrics et WithEvents.
func (h *Handler) WithAudit(svc *audit.Service) *Handler {
	h.auditSvc = svc
	return h
}

// handleClusterAudit route /api/clusters/{id}/audit : GET (portail ou superadmin) lit le dernier rapport,
// POST (superadmin) demande un nouvel inventaire à l'agent connecté.
func (h *Handler) handleClusterAudit(w http.ResponseWriter, r *http.Request) {
	rest := strings.TrimPrefix(r.URL.Path, "/api/clusters/")
	parts := strings.Split(rest, "/")
	if len(parts) != 2 || parts[0] == "" || parts[1] != "audit" {
		writeError(w, http.StatusNotFound, "not_found")
		return
	}
	clusterID := parts[0]

	groups := h.groups(r)
	switch r.Method {
	case http.MethodGet:
		if !hasAny(groups, "portail", "superadmin") {
			writeError(w, http.StatusForbidden, "forbidden")
			return
		}
	case http.MethodPost:
		if !groups["superadmin"] {
			writeError(w, http.StatusForbidden, "forbidden")
			return
		}
	default:
		w.Header().Set("Allow", "GET, POST")
		writeError(w, http.StatusMethodNotAllowed, "method_not_allowed")
		return
	}

	if h.registry == nil || h.auditSvc == nil || !h.auditSvc.Enabled() {
		writeError(w, http.StatusServiceUnavailable, "unavailable")
		return
	}

	switch r.Method {
	case http.MethodGet:
		exists, err := h.auditClusterExists(r.Context(), clusterID)
		if err != nil {
			h.writeClusterError(w, err)
			return
		}
		if !exists {
			writeError(w, http.StatusNotFound, "not_found")
			return
		}
		report, ok := h.auditSvc.Report(clusterID)
		if !ok {
			writeError(w, http.StatusNotFound, "not_found")
			return
		}
		writeJSON(w, http.StatusOK, report)
	case http.MethodPost:
		ins, err := h.auditSvc.Request(r.Context(), clusterID, deployAuthor(r))
		if err != nil {
			h.writeAuditError(w, err)
			return
		}
		writeJSON(w, http.StatusAccepted, map[string]string{
			"instructionId": ins.ID,
			"expiresAt":     ins.ExpiresAt,
		})
	}
}

// auditClusterExists vérifie que le cluster appartient au registre avant de lire ou d'écrire son audit.
func (h *Handler) auditClusterExists(ctx context.Context, clusterID string) (bool, error) {
	views, err := h.registry.List(ctx)
	if err != nil {
		return false, err
	}
	for _, v := range views {
		if v.ID == clusterID {
			return true, nil
		}
	}
	return false, nil
}

// writeAuditError traduit les erreurs du service d'audit en codes HTTP, sans détail interne.
func (h *Handler) writeAuditError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, audit.ErrClusterNotFound):
		writeError(w, http.StatusNotFound, "not_found")
	case errors.Is(err, audit.ErrNotConnected), errors.Is(err, audit.ErrUnavailable), errors.Is(err, clusters.ErrUnavailable):
		writeError(w, http.StatusServiceUnavailable, "unavailable")
	default:
		slog.Error("audit de cluster en échec", "err", err)
		writeError(w, http.StatusInternalServerError, "internal")
	}
}
