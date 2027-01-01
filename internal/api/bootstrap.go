package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/audit"
	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/clusters"
)

// bootstrapBodyLimit borne le corps d'une demande de bootstrap : une liste courte de noms de modules.
const bootstrapBodyLimit = 4 << 10

// bootstrapState est la réponse de GET /api/clusters/{id}/bootstrap : catalogue, mémoire d'Argo CD
// dernière demande, dernier retrait et dernière mise en veille de module. L'avancement (phase, modules) vient de la vue du cluster (champ base).
type bootstrapState struct {
	Catalog           []clusters.Module       `json:"catalog"`
	ArgoCDMemoryBytes int64                   `json:"argocdMemoryBytes"`
	Request           *audit.BootstrapRequest `json:"request"`
	Removal           *audit.RemovalRequest   `json:"removal"`
	Standby           *audit.StandbyRequest   `json:"standby"`
	Version           *audit.VersionRequest   `json:"version"`
	Settings          *audit.SettingsRequest  `json:"settings"`
}

// handleClusterBootstrap routes /api/clusters/{id}/bootstrap: GET (portal or superadmin) reads the catalog and
// the latest request, POST (superadmin) asks the connected agent to install the base.
func (h *Handler) handleClusterBootstrap(w http.ResponseWriter, r *http.Request, clusterID string) {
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

	if r.Method == http.MethodGet {
		view, err := h.auditCluster(r.Context(), clusterID)
		if err != nil {
			h.writeClusterError(w, err)
			return
		}
		if view == nil {
			writeError(w, http.StatusNotFound, "not_found")
			return
		}
		state := bootstrapState{Catalog: view.Base.CatalogOrLegacy(), ArgoCDMemoryBytes: audit.ArgoCDMemoryBytes}
		if req, ok := h.auditSvc.Bootstrap(clusterID); ok {
			state.Request = &req
		}
		if rem, ok := h.auditSvc.Removal(clusterID); ok {
			state.Removal = &rem
		}
		if req, ok := h.auditSvc.Standby(clusterID); ok {
			state.Standby = &req
		}
		if req, ok := h.auditSvc.Version(clusterID); ok {
			state.Version = &req
		}
		if req, ok := h.auditSvc.Settings(clusterID); ok {
			state.Settings = &req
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
		Domain  string   `json:"domain"`
		Issuer  string   `json:"issuer"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request")
		return
	}
	ins, err := h.auditSvc.RequestBootstrap(r.Context(), clusterID, deployAuthor(r), audit.BootstrapInput{
		Modules: body.Modules, Domain: body.Domain, Issuer: body.Issuer,
	})
	if err != nil {
		h.writeBootstrapError(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]string{
		"instructionId": ins.ID,
		"expiresAt":     ins.ExpiresAt,
	})
}

// handleBootstrapModule routes DELETE /api/clusters/{id}/bootstrap/modules/{name} (superadmin): asks the
// connected agent to remove the module; its data stays unless ?data=erase.
func (h *Handler) handleBootstrapModule(w http.ResponseWriter, r *http.Request, clusterID, module string) {
	if r.Method != http.MethodDelete {
		w.Header().Set("Allow", "DELETE")
		writeError(w, http.StatusMethodNotAllowed, "method_not_allowed")
		return
	}
	if !h.groups(r)["superadmin"] {
		writeError(w, http.StatusForbidden, "forbidden")
		return
	}
	if h.registry == nil || h.auditSvc == nil || !h.auditSvc.Enabled() {
		writeError(w, http.StatusServiceUnavailable, "unavailable")
		return
	}
	// Sans choix, les données restent. Une valeur inconnue est refusée : elle ne doit pas passer pour l'un des deux.
	choice := r.URL.Query()["data"]
	if len(choice) > 1 || (len(choice) == 1 && choice[0] != "keep" && choice[0] != "erase") {
		writeError(w, http.StatusBadRequest, "bad_request")
		return
	}
	erase := len(choice) == 1 && choice[0] == "erase"
	ins, err := h.auditSvc.RequestRemoval(r.Context(), clusterID, deployAuthor(r), module, erase)
	if err != nil {
		h.writeBootstrapError(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]string{
		"instructionId": ins.ID,
		"expiresAt":     ins.ExpiresAt,
	})
}

// handleModuleStandby routes PUT /api/clusters/{id}/bootstrap/modules/{name}/standby (superadmin): asks the
// connected agent to put the module to sleep or to wake it up.
func (h *Handler) handleModuleStandby(w http.ResponseWriter, r *http.Request, clusterID, module string) {
	if r.Method != http.MethodPut {
		w.Header().Set("Allow", "PUT")
		writeError(w, http.StatusMethodNotAllowed, "method_not_allowed")
		return
	}
	if !h.groups(r)["superadmin"] {
		writeError(w, http.StatusForbidden, "forbidden")
		return
	}
	if h.registry == nil || h.auditSvc == nil || !h.auditSvc.Enabled() {
		writeError(w, http.StatusServiceUnavailable, "unavailable")
		return
	}
	raw, ok := readLimitedBody(w, r, bootstrapBodyLimit)
	if !ok {
		return
	}
	var body struct {
		Asleep *bool `json:"asleep"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&body); err != nil || body.Asleep == nil {
		writeError(w, http.StatusBadRequest, "bad_request")
		return
	}
	ins, err := h.auditSvc.RequestStandby(r.Context(), clusterID, deployAuthor(r), module, *body.Asleep)
	if err != nil {
		h.writeBootstrapError(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]string{
		"instructionId": ins.ID,
		"expiresAt":     ins.ExpiresAt,
	})
}

// handleModuleSettings routes PUT /api/clusters/{id}/bootstrap/modules/{name}/settings (superadmin): asks the connected
// agent to change the automatic sleep and the economical mode of the service.
func (h *Handler) handleModuleSettings(w http.ResponseWriter, r *http.Request, clusterID, module string) {
	if r.Method != http.MethodPut {
		w.Header().Set("Allow", "PUT")
		writeError(w, http.StatusMethodNotAllowed, "method_not_allowed")
		return
	}
	if !h.groups(r)["superadmin"] {
		writeError(w, http.StatusForbidden, "forbidden")
		return
	}
	if h.registry == nil || h.auditSvc == nil || !h.auditSvc.Enabled() {
		writeError(w, http.StatusServiceUnavailable, "unavailable")
		return
	}
	raw, ok := readLimitedBody(w, r, bootstrapBodyLimit)
	if !ok {
		return
	}
	var body struct {
		IdleAfter *int64 `json:"idleAfter"`
		Economy   *bool  `json:"economy"`
		Automatic bool   `json:"automatic"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&body); err != nil || body.Automatic != (body.IdleAfter == nil && body.Economy == nil) ||
		!body.Automatic && (body.IdleAfter == nil || body.Economy == nil || !clusters.ValidIdle(*body.IdleAfter)) {
		writeError(w, http.StatusBadRequest, "bad_request")
		return
	}
	wanted := audit.ServiceSettings{Automatic: body.Automatic}
	if !body.Automatic {
		wanted.IdleAfter, wanted.Economy = *body.IdleAfter, *body.Economy
	}
	ins, err := h.auditSvc.RequestSettings(r.Context(), clusterID, deployAuthor(r), module, wanted)
	if err != nil {
		h.writeBootstrapError(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]string{
		"instructionId": ins.ID,
		"expiresAt":     ins.ExpiresAt,
	})
}

// handleClusterMemory routes PUT /api/clusters/{id}/memory (superadmin): asks the connected agent to turn the automatic
// memory management on or off, or to change its limit.
func (h *Handler) handleClusterMemory(w http.ResponseWriter, r *http.Request, clusterID string) {
	if r.Method != http.MethodPut {
		w.Header().Set("Allow", "PUT")
		writeError(w, http.StatusMethodNotAllowed, "method_not_allowed")
		return
	}
	if !h.groups(r)["superadmin"] {
		writeError(w, http.StatusForbidden, "forbidden")
		return
	}
	if h.registry == nil || h.auditSvc == nil || !h.auditSvc.Enabled() {
		writeError(w, http.StatusServiceUnavailable, "unavailable")
		return
	}
	raw, ok := readLimitedBody(w, r, bootstrapBodyLimit)
	if !ok {
		return
	}
	var body struct {
		Automatic *bool `json:"automatic"`
		Limit     int   `json:"limit"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&body); err != nil || body.Automatic == nil || !clusters.ValidLimit(body.Limit) {
		writeError(w, http.StatusBadRequest, "bad_request")
		return
	}
	ins, err := h.auditSvc.RequestMemoryPolicy(r.Context(), clusterID, deployAuthor(r), audit.MemoryPolicy{Automatic: *body.Automatic, Limit: body.Limit})
	if err != nil {
		h.writeBootstrapError(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]string{
		"instructionId": ins.ID,
		"expiresAt":     ins.ExpiresAt,
	})
}

// handleModuleVersion routes PUT /api/clusters/{id}/bootstrap/modules/{name}/version (superadmin): asks the connected
// agent to move the service to the version it knows, or back to the previous one.
func (h *Handler) handleModuleVersion(w http.ResponseWriter, r *http.Request, clusterID, module string) {
	if r.Method != http.MethodPut {
		w.Header().Set("Allow", "PUT")
		writeError(w, http.StatusMethodNotAllowed, "method_not_allowed")
		return
	}
	if !h.groups(r)["superadmin"] {
		writeError(w, http.StatusForbidden, "forbidden")
		return
	}
	if h.registry == nil || h.auditSvc == nil || !h.auditSvc.Enabled() {
		writeError(w, http.StatusServiceUnavailable, "unavailable")
		return
	}
	raw, ok := readLimitedBody(w, r, bootstrapBodyLimit)
	if !ok {
		return
	}
	var body struct {
		To string `json:"to"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&body); err != nil || (body.To != audit.ToNew && body.To != audit.ToPrevious && !clusters.ValidVersion(body.To)) {
		writeError(w, http.StatusBadRequest, "bad_request")
		return
	}
	ins, err := h.auditSvc.RequestVersion(r.Context(), clusterID, deployAuthor(r), module, body.To)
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
	case errors.Is(err, audit.ErrUnknownModule), errors.Is(err, audit.ErrNoModules), errors.Is(err, audit.ErrMissingDependency):
		writeError(w, http.StatusBadRequest, "invalid_modules")
	case errors.Is(err, audit.ErrInvalidDomain):
		writeError(w, http.StatusBadRequest, "invalid_domain")
	case errors.Is(err, audit.ErrDomainLocked):
		writeError(w, http.StatusConflict, "domain_locked")
	case errors.Is(err, audit.ErrNoProfile):
		writeError(w, http.StatusConflict, "profile_unknown")
	case errors.Is(err, audit.ErrBootstrapForbidden):
		writeError(w, http.StatusConflict, "bootstrap_not_allowed")
	case errors.Is(err, audit.ErrModuleNotInstalled):
		writeError(w, http.StatusConflict, "module_not_installed")
	case errors.Is(err, audit.ErrStandbyUnsupported):
		writeError(w, http.StatusConflict, "standby_unsupported")
	case errors.Is(err, audit.ErrSettingsUnsupported):
		writeError(w, http.StatusConflict, "settings_unsupported")
	case errors.Is(err, audit.ErrNoVersion):
		writeError(w, http.StatusConflict, "no_version")
	case errors.Is(err, audit.ErrModuleAsleep):
		writeError(w, http.StatusConflict, "module_asleep")
	case errors.Is(err, audit.ErrModuleMoving):
		writeError(w, http.StatusConflict, "module_updating")
	case errors.Is(err, audit.ErrNotErasable):
		writeError(w, http.StatusConflict, "not_erasable")
	case errors.Is(err, audit.ErrModuleRemoving):
		writeError(w, http.StatusConflict, "module_removing")
	case errors.Is(err, audit.ErrInsufficientMemory):
		writeError(w, http.StatusConflict, "insufficient_memory")
	default:
		h.writeAuditError(w, err)
	}
}
