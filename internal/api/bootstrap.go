package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/audit"
)

// bootstrapBodyLimit borne le corps d'une demande de bootstrap : une liste courte de noms de modules.
const bootstrapBodyLimit = 4 << 10

// bootstrapState est la réponse de GET /api/clusters/{id}/bootstrap : catalogue, mémoire d'Argo CD
// et dernière demande. L'avancement (phase, modules) vient de la vue du cluster (champ base).
type bootstrapState struct {
	Catalog           []audit.Module          `json:"catalog"`
	ArgoCDMemoryBytes int64                   `json:"argocdMemoryBytes"`
	Request           *audit.BootstrapRequest `json:"request"`
}

// handleClusterBootstrap routes /api/clusters/{id}/bootstrap: GET (portal or superadmin) reads the catalog and
// the latest request, POST (superadmin) asks the connected agent to install the base.
func (h *Handler) handleClusterBootstrap(w http.ResponseWriter, r *http.Request, clusterID string) {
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

	if r.Method == http.MethodGet {
		exists, err := h.auditClusterExists(r.Context(), clusterID)
		if err != nil {
			h.writeClusterError(w, err)
			return
		}
		if !exists {
			writeError(w, http.StatusNotFound, "not_found")
			return
		}
		state := bootstrapState{Catalog: audit.Catalog(), ArgoCDMemoryBytes: audit.ArgoCDMemoryBytes}
		if req, ok := h.auditSvc.Bootstrap(clusterID); ok {
			state.Request = &req
		}
		writeJSON(w, http.StatusOK, state)
		return
	}

	raw, ok := readLimitedBody(w, r, bootstrapBodyLimit)
	if !ok {
		return
	}
	var body struct {
		Modules []string `json:"modules"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request")
		return
	}
	ins, err := h.auditSvc.RequestBootstrap(r.Context(), clusterID, deployAuthor(r), body.Modules)
	if err != nil {
		h.writeBootstrapError(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]string{
		"instructionId": ins.ID,
		"expiresAt":     ins.ExpiresAt,
	})
}

// writeBootstrapError translates the bootstrap refusals into status codes the console can explain.
func (h *Handler) writeBootstrapError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, audit.ErrUnknownModule), errors.Is(err, audit.ErrNoModules):
		writeError(w, http.StatusBadRequest, "invalid_modules")
	case errors.Is(err, audit.ErrNoProfile):
		writeError(w, http.StatusConflict, "profile_unknown")
	case errors.Is(err, audit.ErrBootstrapForbidden):
		writeError(w, http.StatusConflict, "bootstrap_not_allowed")
	case errors.Is(err, audit.ErrInsufficientMemory):
		writeError(w, http.StatusConflict, "insufficient_memory")
	default:
		h.writeAuditError(w, err)
	}
}
