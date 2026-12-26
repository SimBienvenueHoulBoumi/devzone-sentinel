package api

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/clusters"
)

const (
	// registrationBodyLimit borne le corps de POST /api/clusters/registrations : nom, environnement et dépôt tiennent largement.
	registrationBodyLimit = 4 << 10
)

// registrationBody est le corps de POST /api/clusters/registrations.
type registrationBody struct {
	Name        string          `json:"name"`
	Environment string          `json:"environment"`
	ConfigRepo  *configRepoBody `json:"configRepo,omitempty"`
}

// WithClusters branche le registre des clusters et l'URL de la plateforme, incluse dans la commande d'installation.
// Sans registre, les routes du registre répondent 503 ; sans URL, la création d'enregistrement répond 503.
// Pourquoi un setter : même raison que WithMetrics et WithEvents.
func (h *Handler) WithClusters(reg *clusters.Registry, platformURL string) *Handler {
	h.registry = reg
	h.platformURL = strings.TrimRight(platformURL, "/")
	return h
}

// WithLocalCluster déclare connecté le cluster du kubeconfig : lancement local sans registre (#99).
// Pourquoi : sans namespace de pod, le registre répond 503 et l'interface garderait la console fermée.
func (h *Handler) WithLocalCluster() *Handler {
	h.localCluster = true
	return h
}

// handleClusterRegistrations crée un enregistrement de cluster et renvoie son jeton, une seule fois. Réservé au superadmin.
// Pourquoi le rôle d'abord : un appelant sans droit ne doit rien apprendre de la validité de sa demande.
func (h *Handler) handleClusterRegistrations(w http.ResponseWriter, r *http.Request) {
	if !h.groups(r)["superadmin"] {
		writeError(w, http.StatusForbidden, "forbidden")
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		writeError(w, http.StatusMethodNotAllowed, "method_not_allowed")
		return
	}
	if h.registry == nil || h.platformURL == "" {
		writeError(w, http.StatusServiceUnavailable, "unavailable")
		return
	}
	raw, ok := readLimitedBody(w, r, registrationBodyLimit)
	if !ok {
		return
	}
	var in registrationBody
	if err := json.Unmarshal(raw, &in); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request")
		return
	}
	// Dépôt refusé avant tout enregistrement : la commande générée doit être acceptée telle quelle par devzonectl.
	if in.ConfigRepo != nil && !validConfigRepo(*in.ConfigRepo) {
		writeError(w, http.StatusBadRequest, "bad_request")
		return
	}
	created, err := h.registry.CreateRegistration(r.Context(), deployAuthor(r), in.Name, in.Environment)
	if err != nil {
		h.writeClusterError(w, err)
		return
	}
	// Le jeton n'est renvoyé que dans cette réponse : il n'est ni journalisé ni relu ensuite.
	writeJSON(w, http.StatusCreated, map[string]string{
		"registrationId": created.RegistrationID,
		"token":          created.Token,
		"expiresAt":      created.ExpiresAt.UTC().Format(time.RFC3339),
		"command":        installCommand(h.platformURL, created.Token, h.caPin(), in.ConfigRepo),
	})
}

// handleSetup indique si au moins un cluster est connecté. Portail ou superadmin.
func (h *Handler) handleSetup(w http.ResponseWriter, r *http.Request) {
	if !hasAny(h.groups(r), "portail", "superadmin") {
		writeError(w, http.StatusForbidden, "forbidden")
		return
	}
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", "GET")
		writeError(w, http.StatusMethodNotAllowed, "method_not_allowed")
		return
	}
	connected, ready := h.localCluster, h.localCluster
	if !connected && h.registry != nil {
		ok, err := h.registry.Connected(r.Context())
		if err != nil {
			h.writeClusterError(w, err)
			return
		}
		connected = ok
		if ok {
			if ready, err = h.registry.BaseReady(r.Context()); err != nil {
				h.writeClusterError(w, err)
				return
			}
		}
	}
	// baseReady : la console ne s'ouvre qu'une fois le socle d'un cluster connecté installé (onboarding complet).
	writeJSON(w, http.StatusOK, map[string]bool{"clusterConnected": connected, "baseReady": ready})
}

// writeClusterError traduit les erreurs du registre en codes HTTP. Le détail reste dans les journaux.
// Pourquoi 401 sans détail pour l'échange : un jeton inconnu, expiré ou déjà utilisé ne doit pas se distinguer.
func (h *Handler) writeClusterError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, clusters.ErrUnauthorized):
		w.Header().Set("WWW-Authenticate", `Bearer realm="devzone-sentinel"`)
		writeError(w, http.StatusUnauthorized, "unauthorized")
	case errors.Is(err, clusters.ErrInvalid):
		writeError(w, http.StatusBadRequest, "bad_request")
	case errors.Is(err, clusters.ErrConflict):
		writeError(w, http.StatusConflict, "conflict")
	case errors.Is(err, clusters.ErrUnavailable):
		writeError(w, http.StatusServiceUnavailable, "unavailable")
	default:
		slog.Error("registre des clusters en échec", "err", err)
		writeError(w, http.StatusInternalServerError, "internal")
	}
}

// clientAddr renvoie l'hôte de la connexion, sans port.
func clientAddr(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}
