package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strconv"

	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/settings"
)

// settingsBodyLimit borne le corps des écritures de réglages : une demande tient largement dans 8 Kio.
const settingsBodyLimit = 8 << 10

// gitopsPatch, registryPatch et repairPatch sont les champs modifiables de PUT /api/settings.
// Un champ absent (nil) n'est pas modifié : la mise à jour est partielle.
type gitopsPatch struct {
	URL     *string `json:"url"`
	Project *string `json:"project"`
	Branch  *string `json:"branch"`
}

type registryPatch struct {
	URL     *string `json:"url"`
	Project *string `json:"project"`
}

type repairPatch struct {
	Mode *string `json:"mode"`
}

// settingsPatch est le corps de PUT /api/settings.
// activityPatch porte le délai de conservation ; un entier JSON, converti en chaîne pour la ConfigMap.
type activityPatch struct {
	RetentionDays *int `json:"retentionDays"`
}

type settingsPatch struct {
	GitOps   *gitopsPatch   `json:"gitops"`
	Registry *registryPatch `json:"registry"`
	Repair   *repairPatch   `json:"repair"`
	Activity *activityPatch `json:"activity"`
}

// values convertit la mise à jour en clés du contrat (« gitops.url », …).
func (p settingsPatch) values() map[string]string {
	out := map[string]string{}
	set := func(key string, v *string) {
		if v != nil {
			out[key] = *v
		}
	}
	if p.GitOps != nil {
		set(settings.KeyGitOpsURL, p.GitOps.URL)
		set(settings.KeyGitOpsProject, p.GitOps.Project)
		set(settings.KeyGitOpsBranch, p.GitOps.Branch)
	}
	if p.Registry != nil {
		set(settings.KeyRegistryURL, p.Registry.URL)
		set(settings.KeyRegistryProj, p.Registry.Project)
	}
	if p.Repair != nil {
		set(settings.KeyRepairMode, p.Repair.Mode)
	}
	if p.Activity != nil && p.Activity.RetentionDays != nil {
		out[settings.KeyActivityRetention] = strconv.Itoa(*p.Activity.RetentionDays)
	}
	return out
}

// settingsTokenBody est le corps de PUT /api/settings/secrets/gitlab-token.
// Pourquoi une structure dédiée : la valeur ne doit être ni journalisée ni renvoyée.
type settingsTokenBody struct {
	Value string `json:"value"`
}

// WithSettings branche le service des réglages. Sans lui, les routes /api/settings répondent 503.
// Pourquoi un setter : NewHandler garde sa signature, utilisée par tous les tests existants.
func (h *Handler) WithSettings(s *settings.Service) *Handler {
	h.settingsSvc = s
	return h
}

// handleSettings route GET et PUT /api/settings. Réservé au superadmin.
func (h *Handler) handleSettings(w http.ResponseWriter, r *http.Request) {
	if !h.groups(r)["superadmin"] {
		writeError(w, http.StatusForbidden, "forbidden")
		return
	}
	if h.settingsSvc == nil {
		writeError(w, http.StatusServiceUnavailable, "unavailable")
		return
	}
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, h.settingsSvc.View())
	case http.MethodPut:
		h.putSettings(w, r)
	default:
		w.Header().Set("Allow", "GET, PUT")
		writeError(w, http.StatusMethodNotAllowed, "method_not_allowed")
	}
}

// putSettings applique une mise à jour partielle. Un champ inconnu ou un JSON mal formé donne 400, sans détail.
func (h *Handler) putSettings(w http.ResponseWriter, r *http.Request) {
	raw, ok := readLimitedBody(w, r, settingsBodyLimit)
	if !ok {
		return
	}
	var p settingsPatch
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&p); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request")
		return
	}
	fields, err := h.settingsSvc.Update(r.Context(), deployAuthor(r), p.values())
	if len(fields) > 0 {
		writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"error": "validation", "fields": fields})
		return
	}
	if err != nil {
		h.writeSettingsError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, h.settingsSvc.View())
}

// handleSettingsStatus renvoie l'état réel des dépendances (GET /api/settings/status). Réservé au superadmin.
func (h *Handler) handleSettingsStatus(w http.ResponseWriter, r *http.Request) {
	if !h.groups(r)["superadmin"] {
		writeError(w, http.StatusForbidden, "forbidden")
		return
	}
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", "GET")
		writeError(w, http.StatusMethodNotAllowed, "method_not_allowed")
		return
	}
	if h.settingsSvc == nil {
		writeError(w, http.StatusServiceUnavailable, "unavailable")
		return
	}
	writeJSON(w, http.StatusOK, h.settingsSvc.Status(r.Context()))
}

// handleSettingsToken écrit le jeton GitLab (PUT /api/settings/secrets/gitlab-token). Réservé au superadmin.
// La réponse ne contient que la présence et l'expiration du jeton, jamais sa valeur.
func (h *Handler) handleSettingsToken(w http.ResponseWriter, r *http.Request) {
	if !h.groups(r)["superadmin"] {
		writeError(w, http.StatusForbidden, "forbidden")
		return
	}
	if r.Method != http.MethodPut {
		w.Header().Set("Allow", "PUT")
		writeError(w, http.StatusMethodNotAllowed, "method_not_allowed")
		return
	}
	if h.settingsSvc == nil {
		writeError(w, http.StatusServiceUnavailable, "unavailable")
		return
	}
	raw, ok := readLimitedBody(w, r, settingsBodyLimit)
	if !ok {
		return
	}
	var body settingsTokenBody
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	// Pas de détail d'erreur : un message de décodage peut citer un fragment du corps, donc le jeton.
	if err := dec.Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request")
		return
	}
	status, fields, err := h.settingsSvc.SetToken(r.Context(), deployAuthor(r), body.Value)
	if len(fields) > 0 {
		writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"error": "validation", "fields": fields})
		return
	}
	if err != nil {
		h.writeSettingsError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, status)
}

// writeSettingsError traduit une erreur du service. Le détail reste dans les journaux.
func (h *Handler) writeSettingsError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, settings.ErrConflict):
		writeError(w, http.StatusConflict, "conflict")
	case errors.Is(err, settings.ErrUnavailable):
		writeError(w, http.StatusServiceUnavailable, "unavailable")
	default:
		slog.Error("écriture des réglages échouée", "err", err)
		writeError(w, http.StatusInternalServerError, "internal")
	}
}

// readLimitedBody lit le corps borné par limit. En cas de dépassement il répond 413, en cas d'erreur 400 ; ok vaut faux.
func readLimitedBody(w http.ResponseWriter, r *http.Request, limit int64) ([]byte, bool) {
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, limit))
	if err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			writeError(w, http.StatusRequestEntityTooLarge, "payload_too_large")
			return nil, false
		}
		writeError(w, http.StatusBadRequest, "bad_request")
		return nil, false
	}
	return raw, true
}
