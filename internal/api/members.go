package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/members"
)

const (
	// membersBodyLimit : une invitation ou une modification tient largement dans 16 Kio.
	membersBodyLimit = 16 << 10
	// membersRatePerMinute : écritures de membres admises par minute, toutes confondues.
	membersRatePerMinute = 30
	// emailHeader : e-mail de l'utilisateur connecté, transmis par oauth2-proxy (garde contre l'auto-verrouillage).
	emailHeader = "X-Auth-Request-Email"
)

// WithMembers branche la gestion des membres. Sans elle, /api/members répond 503.
func (h *Handler) WithMembers(s *members.Service) *Handler {
	h.membersSvc = s
	h.membersLimit = newTokenBucket(membersRatePerMinute, time.Minute, h.Now)
	return h
}

// membersActor : utilisateur connecté, tel que le proxy d'authentification le transmet.
func membersActor(r *http.Request) members.Actor {
	return members.Actor{
		User:  strings.TrimSpace(r.Header.Get(deployAuthorHeader)),
		Email: strings.TrimSpace(r.Header.Get(emailHeader)),
	}
}

// membersGuard : superadmin, service branché, débit des écritures. Renvoie false si la réponse est déjà écrite.
func (h *Handler) membersGuard(w http.ResponseWriter, r *http.Request) bool {
	if !h.groups(r)["superadmin"] {
		writeError(w, http.StatusForbidden, "forbidden")
		return false
	}
	if h.membersSvc == nil {
		writeError(w, http.StatusServiceUnavailable, "unavailable")
		return false
	}
	if r.Method != http.MethodGet && !h.membersLimit.allow() {
		writeError(w, http.StatusTooManyRequests, "rate_limited")
		return false
	}
	return true
}

// handleMembers route GET (liste) et POST (invitation) /api/members.
func (h *Handler) handleMembers(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		w.Header().Set("Allow", "GET, POST")
		writeError(w, http.StatusMethodNotAllowed, "method_not_allowed")
		return
	}
	if !h.membersGuard(w, r) {
		return
	}
	if r.Method == http.MethodGet {
		overview, err := h.membersSvc.List(r.Context(), membersActor(r))
		if err != nil {
			writeMembersError(w, err)
			return
		}
		catalog, installed := h.modules(r.Context())
		members.Describe(overview.Roles, catalog, installed)
		writeJSON(w, http.StatusOK, overview)
		return
	}
	var inv members.Invitation
	if !decodeMembersBody(w, r, &inv) {
		return
	}
	m, err := h.membersSvc.Invite(r.Context(), inv)
	if err != nil {
		writeMembersError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, m)
}

// handleMemberItem route PATCH et DELETE /api/members/{id}.
func (h *Handler) handleMemberItem(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimPrefix(r.URL.Path, "/api/members/")
	if id == "" || strings.Contains(id, "/") {
		writeError(w, http.StatusNotFound, "not_found")
		return
	}
	if r.Method != http.MethodPatch && r.Method != http.MethodDelete {
		w.Header().Set("Allow", "PATCH, DELETE")
		writeError(w, http.StatusMethodNotAllowed, "method_not_allowed")
		return
	}
	if !h.membersGuard(w, r) {
		return
	}
	if r.Method == http.MethodDelete {
		if err := h.membersSvc.Remove(r.Context(), membersActor(r), id); err != nil {
			writeMembersError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}
	var ch members.Change
	if !decodeMembersBody(w, r, &ch) {
		return
	}
	m, err := h.membersSvc.Update(r.Context(), membersActor(r), id, ch)
	if err != nil {
		writeMembersError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, m)
}

// decodeMembersBody lit un corps JSON strict (champs inconnus refusés).
func decodeMembersBody(w http.ResponseWriter, r *http.Request, out any) bool {
	raw, ok := readLimitedBody(w, r, membersBodyLimit)
	if !ok {
		return false
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(out); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request")
		return false
	}
	return true
}

// writeMembersError traduit une erreur du service ; le détail de Zitadel ne sort que dans les journaux.
func writeMembersError(w http.ResponseWriter, err error) {
	var verr *members.ValidationError
	switch {
	case errors.As(err, &verr):
		// Même forme que les autres validations de l'API : {field, message}, message en code stable.
		fields := make([]map[string]string, 0, len(verr.Fields))
		for _, f := range verr.Fields {
			fields = append(fields, map[string]string{"field": f, "message": "invalid"})
		}
		writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"error": "validation", "fields": fields})
	case errors.Is(err, members.ErrNotFound):
		writeError(w, http.StatusNotFound, "not_found")
	case errors.Is(err, members.ErrSelfLockout):
		writeError(w, http.StatusConflict, "self_lockout")
	case errors.Is(err, members.ErrExists):
		writeError(w, http.StatusConflict, "member_exists")
	default:
		slog.Error("members: directory call failed", "err", err)
		writeError(w, http.StatusBadGateway, "directory_error")
	}
}
