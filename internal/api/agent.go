package api

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"strings"

	"github.com/coder/websocket"

	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/audit"
	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/clusters"
)

const (
	// agentBodyLimit bounds the body of POST /api/agents/register: the node list stays small.
	agentBodyLimit = 16 << 10
	// agentMessageLimit bounds an agent WebSocket message: a cluster inventory fits in 1 MiB.
	agentMessageLimit = 1 << 20
	// agentRatePerMinute is the maximum rate per address on /api/agents/*.
	agentRatePerMinute = 30
	// bearerScheme prefixes the agent token in the Authorization header.
	bearerScheme = "Bearer "
)

// agentRegisterBody is the body of POST /api/agents/register, sent by the agent at startup.
type agentRegisterBody struct {
	Token        string                `json:"token"`
	KubeVersion  string                `json:"kubeVersion"`
	AgentVersion string                `json:"agentVersion"`
	Nodes        []clusters.NodeStatus `json:"nodes"`
}

// heartbeatBody is an agent heartbeat message: {type:"heartbeat", kubeVersion, nodes, agentVersion, profile?}.
type heartbeatBody struct {
	Type         string                `json:"type"`
	KubeVersion  string                `json:"kubeVersion"`
	AgentVersion string                `json:"agentVersion"`
	Nodes        []clusters.NodeStatus `json:"nodes"`
	// Profile is the cluster profile, sent from the first heartbeat on (devzone-agent #28).
	Profile *clusters.Profile `json:"profile"`
	// Base is the state of the devzone base: opt-in, bootstrap phase, modules (devzone-agent #29).
	Base *clusters.Base `json:"base"`
	// Health is the node pressure, OOM kills and evictions of the cluster (devzone-agent #217).
	Health *clusters.Health `json:"health"`
	// RepairKinds are the repairs the agent can run, Repairs their checked results (devzone-agent #233).
	RepairKinds []string                `json:"repairKinds"`
	Repairs     []clusters.RepairResult `json:"repairs"`
	// Supervision: the agent answers the supervision instruction (devzone-agent #350).
	Supervision bool `json:"supervision"`
}

// handleAgentRegister exchanges a registration token for the cluster identity. Without SSO, the token is authoritative.
// Why rate limit first: it slows down token guessing, whether tokens are valid or not.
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

// handleAgentConnect opens the agent WebSocket link. Authenticated by the agent token, without SSO.
// Why a single check at handshake: the token identifies the cluster for the link's whole lifetime.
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
		// websocket.Accept already answered the request: nothing else to write.
		slog.Debug("agent link rejected at upgrade", "err", err)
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

// serveAgent reads agent messages until the link closes: heartbeats and inventory responses.
// Why reads bounded by OfflineAfter: an agent silent for that long is unreachable, so the link is closed.
func (h *Handler) serveAgent(ctx context.Context, conn *websocket.Conn, cluster clusters.Cluster) {
	for {
		readCtx, cancel := context.WithTimeout(ctx, clusters.OfflineAfter)
		_, data, err := conn.Read(readCtx)
		cancel()
		if err != nil {
			// Disconnect, timeout or shutdown: the registry sweep publishes the "unreachable" state.
			return
		}
		var envelope struct {
			Type string `json:"type"`
		}
		if err := json.Unmarshal(data, &envelope); err != nil {
			_ = conn.Close(websocket.StatusPolicyViolation, "invalid message")
			return
		}
		switch envelope.Type {
		case "heartbeat":
			var hb heartbeatBody
			if err := json.Unmarshal(data, &hb); err != nil || hb.Type != "heartbeat" {
				_ = conn.Close(websocket.StatusPolicyViolation, "invalid message")
				return
			}
			info := clusters.AgentInfo{KubeVersion: hb.KubeVersion, AgentVersion: hb.AgentVersion, Nodes: hb.Nodes, Profile: hb.Profile, Base: hb.Base, Health: hb.Health,
				RepairKinds: hb.RepairKinds, Repairs: hb.Repairs, Supervision: hb.Supervision}
			if err := h.registry.Heartbeat(cluster, info); err != nil {
				_ = conn.Close(websocket.StatusPolicyViolation, "invalid message")
				return
			}
		case "inventory":
			if h.auditSvc == nil || !h.auditSvc.Enabled() || h.auditSvc.HandleInventory(cluster.ID, data) != nil {
				_ = conn.Close(websocket.StatusPolicyViolation, "invalid message")
				return
			}
		case audit.SupervisionType:
			if h.auditSvc == nil || !h.auditSvc.Enabled() || h.auditSvc.HandleSupervision(cluster.ID, data) != nil {
				_ = conn.Close(websocket.StatusPolicyViolation, "invalid message")
				return
			}
		case "repair":
			if h.auditSvc == nil || !h.auditSvc.Enabled() || h.auditSvc.HandleRepair(cluster.ID, data) != nil {
				_ = conn.Close(websocket.StatusPolicyViolation, "invalid message")
				return
			}
		case "bootstrap":
			if h.auditSvc == nil || !h.auditSvc.Enabled() || h.auditSvc.HandleBootstrap(cluster.ID, cluster.Name, data) != nil {
				_ = conn.Close(websocket.StatusPolicyViolation, "invalid message")
				return
			}
		case "remove-module":
			if h.auditSvc == nil || !h.auditSvc.Enabled() || h.auditSvc.HandleRemoval(cluster.ID, cluster.Name, data) != nil {
				_ = conn.Close(websocket.StatusPolicyViolation, "invalid message")
				return
			}
		case audit.StandbyType:
			if h.auditSvc == nil || !h.auditSvc.Enabled() || h.auditSvc.HandleStandby(cluster.ID, cluster.Name, data) != nil {
				_ = conn.Close(websocket.StatusPolicyViolation, "invalid message")
				return
			}
		case audit.SettingsType:
			if h.auditSvc == nil || !h.auditSvc.Enabled() || h.auditSvc.HandleSettings(cluster.ID, cluster.Name, data) != nil {
				_ = conn.Close(websocket.StatusPolicyViolation, "invalid message")
				return
			}
		case audit.UpdateType:
			if h.auditSvc == nil || !h.auditSvc.Enabled() || h.auditSvc.HandleUpdate(cluster.ID, cluster.Name, data) != nil {
				_ = conn.Close(websocket.StatusPolicyViolation, "invalid message")
				return
			}
		case "upgrade":
			if h.auditSvc == nil || !h.auditSvc.Enabled() || h.auditSvc.HandleUpgrade(cluster.ID, cluster.Name, data) != nil {
				_ = conn.Close(websocket.StatusPolicyViolation, "invalid message")
				return
			}
		default:
			_ = conn.Close(websocket.StatusPolicyViolation, "invalid message")
			return
		}
	}
}

// allowAgent applies the per-address rate limit to /api/agents/* routes. False means the 429 response is already written.
// Why the connection address: X-Forwarded-For could be forged by a client reaching sentinel directly.
func (h *Handler) allowAgent(w http.ResponseWriter, r *http.Request) bool {
	if h.agentLimit == nil || h.agentLimit.allow(clientAddr(r)) {
		return true
	}
	writeError(w, http.StatusTooManyRequests, "rate_limited")
	return false
}

// bearerToken extracts the "Bearer" token from the Authorization header; empty if absent or malformed.
func bearerToken(r *http.Request) string {
	auth := r.Header.Get("Authorization")
	if len(auth) <= len(bearerScheme) || !strings.EqualFold(auth[:len(bearerScheme)], bearerScheme) {
		return ""
	}
	return auth[len(bearerScheme):]
}
