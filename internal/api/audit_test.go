package api

import (
	"crypto/ed25519"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/audit"
	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/events"
)

func auditBoolPtr(v bool) *bool    { return &v }
func auditInt64Ptr(v int64) *int64 { return &v }

// newAuditEnv wires a real audit service (Ed25519 signer, fixed clock) on a cluster environment.
func newAuditEnv(t *testing.T) (*clusterEnv, *audit.Service, *events.Bus, time.Time) {
	t.Helper()
	seed := make([]byte, ed25519.SeedSize)
	for i := range seed {
		seed[i] = byte(i + 1)
	}
	signer, err := audit.NewSigner(seed)
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	fixed := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	bus := events.NewBus(32, func() time.Time { return fixed })
	env := newClusterEnv(t)
	svc := audit.NewService(env.reg, signer, bus, nil, func() time.Time { return fixed })
	env.h.WithAudit(svc)
	return env, svc, bus, fixed
}

func doAuditRequest(env *clusterEnv, method, path, body, role, user string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if role != "" {
		req.Header.Set("X-Auth-Request-Groups", role)
	}
	if user != "" {
		req.Header.Set("X-Auth-Request-User", user)
	}
	rec := httptest.NewRecorder()
	env.h.ServeHTTP(rec, req)
	return rec
}

// registerAgent creates a cluster, exchanges the registration token and returns the identity and received public key.
func registerAgent(t *testing.T, env *clusterEnv) (clusterID, agentToken, signingPublicKey string) {
	t.Helper()
	token := env.createRegistration(t, "lab-1")
	rec := env.do(http.MethodPost, "/api/agents/register", `{"token":"`+token+`","kubeVersion":"v1.31.0","nodes":[]}`, "", "")
	if rec.Code != http.StatusCreated {
		t.Fatalf("exchange: status %d, body %s", rec.Code, rec.Body.String())
	}
	out := decodeBody(t, rec)
	clusterID, _ = out["clusterId"].(string)
	agentToken, _ = out["agentToken"].(string)
	signingPublicKey, _ = out["signingPublicKey"].(string)
	if clusterID == "" || agentToken == "" {
		t.Fatalf("incomplete identity: %v", out)
	}
	return clusterID, agentToken, signingPublicKey
}

func TestAgentRegisterExposesSigningPublicKeyOnlyWhenAuditEnabled(t *testing.T) {
	env := newClusterEnv(t)
	token := env.createRegistration(t, "lab-1")
	rec := env.do(http.MethodPost, "/api/agents/register", `{"token":"`+token+`"}`, "", "")
	if rec.Code != http.StatusCreated {
		t.Fatalf("status %d, body %s", rec.Code, rec.Body.String())
	}
	if _, present := decodeBody(t, rec)["signingPublicKey"]; present {
		t.Fatal("public key exposed without an audit service")
	}

	auditEnv, svc, _, _ := newAuditEnv(t)
	_, _, publicKey := registerAgent(t, auditEnv)
	if publicKey == "" || publicKey != svc.PublicKey() {
		t.Fatalf("public key %q, want %q", publicKey, svc.PublicKey())
	}
	if _, err := base64.RawURLEncoding.DecodeString(publicKey); err != nil {
		t.Fatalf("public key is not base64url: %v", err)
	}
}

func TestClusterAuditUnavailableWithoutSigningKey(t *testing.T) {
	env := newClusterEnv(t)
	for _, method := range []string{http.MethodGet, http.MethodPost} {
		rec := env.do(method, "/api/clusters/7b2d9ff88844b6bd9e05d02a/audit", "", "superadmin", "")
		if rec.Code != http.StatusServiceUnavailable {
			t.Errorf("%s without key: status %d, want 503", method, rec.Code)
		}
	}
}

func TestClusterAuditRequiresSuperadminForPostAndKnownCluster(t *testing.T) {
	env, _, _, _ := newAuditEnv(t)
	clusterID, _, _ := registerAgent(t, env)
	path := "/api/clusters/" + clusterID + "/audit"

	// Roles: GET open to portal, POST reserved to superadmin.
	for _, tc := range []struct {
		method, role string
		want         int
	}{
		{http.MethodGet, "", http.StatusForbidden},
		{http.MethodGet, "portail", http.StatusNotFound}, // no report yet
		{http.MethodPost, "", http.StatusForbidden},
		{http.MethodPost, "portail", http.StatusForbidden},
		{http.MethodPut, "superadmin", http.StatusMethodNotAllowed},
		{http.MethodGet, "superadmin", http.StatusNotFound},
	} {
		rec := env.do(tc.method, path, "", tc.role, "")
		if rec.Code != tc.want {
			t.Errorf("%s role %q: status %d, want %d", tc.method, tc.role, rec.Code, tc.want)
		}
	}

	// Unknown cluster: 404; known cluster but disconnected agent: 503.
	rec := env.do(http.MethodPost, "/api/clusters/unknown/audit", "", "superadmin", "")
	if rec.Code != http.StatusNotFound {
		t.Errorf("unknown cluster: status %d, want 404", rec.Code)
	}
	rec = env.do(http.MethodGet, "/api/clusters/unknown/audit", "", "portail", "")
	if rec.Code != http.StatusNotFound {
		t.Errorf("GET unknown cluster: status %d, want 404", rec.Code)
	}
	rec = env.do(http.MethodPost, path, "", "superadmin", "")
	if rec.Code != http.StatusServiceUnavailable {
		t.Errorf("disconnected agent: status %d, want 503", rec.Code)
	}
}
