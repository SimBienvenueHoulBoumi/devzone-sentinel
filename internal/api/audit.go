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

// WithAudit wires the audit service (signed instructions, reports). Without it or without a key, its routes return 503.
// Why a setter: same reason as WithMetrics and WithEvents.
func (h *Handler) WithAudit(svc *audit.Service) *Handler {
	h.auditSvc = svc
	return h
}

// handleClusterAudit routes /api/clusters/{id}/audit (and /bootstrap, /bootstrap/modules/{name}, /memory, see bootstrap.go): GET (portal or superadmin) reads the latest report,
// POST (superadmin) asks the connected agent for a fresh inventory.
func (h *Handler) handleClusterAudit(w http.ResponseWriter, r *http.Request) {
	rest := strings.TrimPrefix(r.URL.Path, "/api/clusters/")
	parts := strings.Split(rest, "/")
	if len(parts) == 5 && parts[0] != "" && parts[1] == "bootstrap" && parts[2] == "modules" && parts[3] != "" && parts[4] == "standby" {
		h.handleModuleStandby(w, r, parts[0], parts[3])
		return
	}
	if len(parts) == 5 && parts[0] != "" && parts[1] == "bootstrap" && parts[2] == "modules" && parts[3] != "" && parts[4] == "version" {
		h.handleModuleVersion(w, r, parts[0], parts[3])
		return
	}
	if len(parts) == 5 && parts[0] != "" && parts[1] == "bootstrap" && parts[2] == "modules" && parts[3] != "" && parts[4] == "settings" {
		h.handleModuleSettings(w, r, parts[0], parts[3])
		return
	}
	if len(parts) == 4 && parts[0] != "" && parts[1] == "bootstrap" && parts[2] == "modules" && parts[3] != "" {
		h.handleBootstrapModule(w, r, parts[0], parts[3])
		return
	}
	if len(parts) == 2 && parts[0] != "" && parts[1] == "memory" {
		h.handleClusterMemory(w, r, parts[0])
		return
	}
	if len(parts) != 2 || parts[0] == "" || (parts[1] != "audit" && parts[1] != "bootstrap") {
		writeError(w, http.StatusNotFound, "not_found")
		return
	}
	clusterID := parts[0]
	if parts[1] == "bootstrap" {
		h.handleClusterBootstrap(w, r, clusterID)
		return
	}

	groups := h.groups(r)
	switch r.Method {
	case http.MethodGet:
		if !canPortalOrSupervise(groups) {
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
		view, err := h.auditCluster(r.Context(), clusterID)
		if err != nil {
			h.writeClusterError(w, err)
			return
		}
		if view == nil {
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

// auditCluster returns the registered cluster before its audit or base is read or written; nil when it is unknown.
func (h *Handler) auditCluster(ctx context.Context, clusterID string) (*clusters.View, error) {
	views, err := h.registry.List(ctx)
	if err != nil {
		return nil, err
	}
	for i := range views {
		if views[i].ID == clusterID {
			return &views[i], nil
		}
	}
	return nil, nil
}

// writeAuditError translates audit service errors into HTTP status codes without internal detail.
func (h *Handler) writeAuditError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, audit.ErrClusterNotFound):
		writeError(w, http.StatusNotFound, "not_found")
	case errors.Is(err, audit.ErrNotConnected), errors.Is(err, audit.ErrUnavailable), errors.Is(err, clusters.ErrUnavailable):
		writeError(w, http.StatusServiceUnavailable, "unavailable")
	default:
		slog.Error("cluster audit failed", "err", err)
		writeError(w, http.StatusInternalServerError, "internal")
	}
}
