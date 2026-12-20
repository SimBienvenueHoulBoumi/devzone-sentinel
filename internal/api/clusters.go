package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/coder/websocket"

	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/clusters"
)

const (
	// registrationBodyLimit borne le corps de POST /api/clusters/registrations : nom et environnement tiennent largement.
	registrationBodyLimit = 4 << 10
	// agentBodyLimit borne le corps de POST /api/agents/register : la liste des nœuds reste petite.
	agentBodyLimit = 16 << 10
	// agentMessageLimit borne un message WebSocket de l'agent : un inventaire de cluster tient dans 1 Mio.
	agentMessageLimit = 1 << 20
	// agentRatePerMinute est le débit maximal par adresse sur /api/agents/*.
	agentRatePerMinute = 30
	// bearerScheme préfixe le jeton d'agent dans l'en-tête Authorization.
	bearerScheme = "Bearer "
)

// registrationBody est le corps de POST /api/clusters/registrations.
type registrationBody struct {
	Name        string `json:"name"`
	Environment string `json:"environment"`
}

// agentRegisterBody est le corps de POST /api/agents/register, envoyé par l'agent au démarrage.
type agentRegisterBody struct {
	Token        string                `json:"token"`
	KubeVersion  string                `json:"kubeVersion"`
	AgentVersion string                `json:"agentVersion"`
	Nodes        []clusters.NodeStatus `json:"nodes"`
}

// heartbeatBody est un message de vie de l'agent : {type:"heartbeat", kubeVersion, nodes, agentVersion}.
type heartbeatBody struct {
	Type         string                `json:"type"`
	KubeVersion  string                `json:"kubeVersion"`
	AgentVersion string                `json:"agentVersion"`
	Nodes        []clusters.NodeStatus `json:"nodes"`
}

// WithClusters branche le registre des clusters et l'URL de la plateforme, incluse dans la commande d'installation.
// Sans registre, les routes du registre répondent 503 ; sans URL, la création d'enregistrement répond 503.
// Pourquoi un setter : même raison que WithMetrics et WithEvents.
func (h *Handler) WithClusters(reg *clusters.Registry, platformURL string) *Handler {
	h.registry = reg
	h.platformURL = strings.TrimRight(platformURL, "/")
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
		"command":        fmt.Sprintf("devzonectl agent install --platform %s --token %s", h.platformURL, created.Token),
	})
}

// handleAgentRegister échange un jeton d'enregistrement contre l'identité du cluster. Sans SSO : le jeton fait foi.
// Pourquoi le débit avant tout : il freine l'essai de jetons, qu'ils soient valides ou non.
func (h *Handler) handleAgentRegister(w http.ResponseWriter, r *http.Request) {
	if !h.allowAgent(w, r) {
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		writeError(w, http.StatusMethodNotAllowed, "method_not_allowed")
		return
	}
	if h.registry == nil {
		writeError(w, http.StatusServiceUnavailable, "unavailable")
		return
	}
	raw, ok := readLimitedBody(w, r, agentBodyLimit)
	if !ok {
		return
	}
	var in agentRegisterBody
	if err := json.Unmarshal(raw, &in); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request")
		return
	}
	info := clusters.AgentInfo{KubeVersion: in.KubeVersion, AgentVersion: in.AgentVersion, Nodes: in.Nodes}
	clusterID, agentToken, err := h.registry.Exchange(r.Context(), in.Token, info)
	if err != nil {
		h.writeClusterError(w, err)
		return
	}
	resp := map[string]string{"clusterId": clusterID, "agentToken": agentToken}
	if h.auditSvc != nil && h.auditSvc.Enabled() {
		resp["signingPublicKey"] = h.auditSvc.PublicKey()
	}
	writeJSON(w, http.StatusCreated, resp)
}

// handleAgentConnect ouvre la liaison WebSocket de l'agent. Authentifiée par le jeton d'agent, sans SSO.
// Pourquoi un seul contrôle au handshake : le jeton identifie le cluster pour toute la durée de la liaison.
func (h *Handler) handleAgentConnect(w http.ResponseWriter, r *http.Request) {
	if !h.allowAgent(w, r) {
		return
	}
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", "GET")
		writeError(w, http.StatusMethodNotAllowed, "method_not_allowed")
		return
	}
	if h.registry == nil {
		writeError(w, http.StatusServiceUnavailable, "unavailable")
		return
	}
	cluster, err := h.registry.Authenticate(r.Context(), bearerToken(r))
	if err != nil {
		h.writeClusterError(w, err)
		return
	}
	conn, err := websocket.Accept(w, r, nil)
	if err != nil {
		// websocket.Accept a déjà répondu à la requête : rien d'autre à écrire.
		slog.Debug("liaison d'agent refusée à la mise à niveau", "err", err)
		return
	}
	defer conn.CloseNow()
	conn.SetReadLimit(agentMessageLimit)
	if h.auditSvc != nil && h.auditSvc.Enabled() {
		detach := h.auditSvc.Attach(cluster.ID, conn)
		defer detach()
	}
	h.serveAgent(r.Context(), conn, cluster)
}

// serveAgent lit les messages de l'agent jusqu'à la fermeture de la liaison : messages de vie et réponses d'inventaire.
// Pourquoi une lecture bornée à OfflineAfter : un agent muet pendant ce délai est injoignable, la liaison est fermée.
func (h *Handler) serveAgent(ctx context.Context, conn *websocket.Conn, cluster clusters.Cluster) {
	for {
		readCtx, cancel := context.WithTimeout(ctx, clusters.OfflineAfter)
		_, data, err := conn.Read(readCtx)
		cancel()
		if err != nil {
			// Coupure, délai dépassé ou arrêt : l'état « injoignable » est publié par le balayage du registre.
			return
		}
		var envelope struct {
			Type string `json:"type"`
		}
		if err := json.Unmarshal(data, &envelope); err != nil {
			_ = conn.Close(websocket.StatusPolicyViolation, "message invalide")
			return
		}
		switch envelope.Type {
		case "heartbeat":
			var hb heartbeatBody
			if err := json.Unmarshal(data, &hb); err != nil || hb.Type != "heartbeat" {
				_ = conn.Close(websocket.StatusPolicyViolation, "message invalide")
				return
			}
			info := clusters.AgentInfo{KubeVersion: hb.KubeVersion, AgentVersion: hb.AgentVersion, Nodes: hb.Nodes}
			if err := h.registry.Heartbeat(cluster, info); err != nil {
				_ = conn.Close(websocket.StatusPolicyViolation, "message invalide")
				return
			}
		case "inventory":
			if h.auditSvc == nil || !h.auditSvc.Enabled() || h.auditSvc.HandleInventory(cluster.ID, data) != nil {
				_ = conn.Close(websocket.StatusPolicyViolation, "message invalide")
				return
			}
		default:
			_ = conn.Close(websocket.StatusPolicyViolation, "message invalide")
			return
		}
	}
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
	connected := false
	if h.registry != nil {
		ok, err := h.registry.Connected(r.Context())
		if err != nil {
			h.writeClusterError(w, err)
			return
		}
		connected = ok
	}
	writeJSON(w, http.StatusOK, map[string]bool{"clusterConnected": connected})
}

// allowAgent applique le débit par adresse aux routes /api/agents/*. Faux signifie que la réponse 429 est déjà écrite.
// Pourquoi l'adresse de la connexion : X-Forwarded-For serait falsifiable par un client qui atteint sentinel directement.
func (h *Handler) allowAgent(w http.ResponseWriter, r *http.Request) bool {
	if h.agentLimit == nil || h.agentLimit.allow(clientAddr(r)) {
		return true
	}
	writeError(w, http.StatusTooManyRequests, "rate_limited")
	return false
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

// bearerToken extrait le jeton « Bearer » de l'en-tête Authorization ; vide si absent ou mal formé.
func bearerToken(r *http.Request) string {
	auth := r.Header.Get("Authorization")
	if len(auth) <= len(bearerScheme) || !strings.EqualFold(auth[:len(bearerScheme)], bearerScheme) {
		return ""
	}
	return auth[len(bearerScheme):]
}

// clientAddr renvoie l'hôte de la connexion, sans port.
func clientAddr(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}
