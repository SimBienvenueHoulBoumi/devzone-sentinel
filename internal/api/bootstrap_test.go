package api

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/audit"
	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/events"
)

const gi = int64(1) << 30

// bootstrapHeartbeat builds a heartbeat carrying a profile with memGi of allocatable memory (none when 0)
// and the base opt-in.
func bootstrapHeartbeat(memGi int64, allowed bool) string {
	profile := "null"
	if memGi > 0 {
		profile = fmt.Sprintf(`{"distribution":"minikube","architectures":["arm64"],"allocatable":{"cpuMillicores":4000,"memoryBytes":%d},"storageClasses":[],"ingressClasses":[],"tools":{}}`, memGi*gi)
	}
	return fmt.Sprintf(`{"type":"heartbeat","kubeVersion":"v1.31.0","agentVersion":"0.2.0","nodes":[{"name":"n1","ready":true}],"profile":%s,"base":{"allowed":%t,"modules":[]}}`, profile, allowed)
}

// clusterBase reads the base state exposed by GET /api/clusters for the only cluster.
func clusterBase(t *testing.T, env *clusterEnv) map[string]any {
	t.Helper()
	rec := env.do(http.MethodGet, "/api/clusters", "", "portail", "")
	var views []map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &views); err != nil || len(views) != 1 {
		t.Fatalf("GET /api/clusters: %s", rec.Body.String())
	}
	base, _ := views[0]["base"].(map[string]any)
	return base
}

func TestClusterBootstrapEndToEnd(t *testing.T) {
	env, _, bus, fixed := newAuditEnv(t)
	srv := httptest.NewServer(env.h)
	defer srv.Close()
	clusterID, agentToken, signingPublicKey := registerAgent(t, env)
	path := "/api/clusters/" + clusterID + "/bootstrap"
	pubBytes, _ := base64.RawURLEncoding.DecodeString(signingPublicKey)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, wsURL(srv), &websocket.DialOptions{
		HTTPHeader: http.Header{"Authorization": {"Bearer " + agentToken}},
	})
	if err != nil {
		t.Fatalf("WebSocket connection: %v", err)
	}
	defer conn.CloseNow()
	beat := func(hb string, check func() bool) {
		t.Helper()
		if err := conn.Write(ctx, websocket.MessageText, []byte(hb)); err != nil {
			t.Fatalf("heartbeat: %v", err)
		}
		deadline := time.Now().Add(3 * time.Second)
		for !check() {
			if time.Now().After(deadline) {
				t.Fatalf("heartbeat not applied: %s", hb)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	post := func(body string) *httptest.ResponseRecorder {
		return doAuditRequest(env, http.MethodPost, path, body, "superadmin", "alice")
	}

	// No profile yet: the platform cannot check the memory budget.
	beat(bootstrapHeartbeat(0, false), func() bool { return clusterBase(t, env) != nil })
	if rec := post(`{"modules":["traefik"]}`); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "profile_unknown") {
		t.Errorf("without profile: %d %s", rec.Code, rec.Body.String())
	}
	// Profile known but no opt-in on the cluster.
	beat(bootstrapHeartbeat(4, false), func() bool { return true })
	time.Sleep(50 * time.Millisecond)
	if rec := post(`{"modules":["traefik"]}`); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "bootstrap_not_allowed") {
		t.Errorf("without opt-in: %d %s", rec.Code, rec.Body.String())
	}

	beat(bootstrapHeartbeat(4, true), func() bool { return clusterBase(t, env)["allowed"] == true })
	for _, tc := range []struct{ body, code string }{
		{`{"modules":["traefik","evil"]}`, "invalid_modules"},
		{`{"modules":[]}`, "invalid_modules"},
		{`{"modules":["traefik"],"repo":"https://evil"}`, "bad_request"},
	} {
		if rec := post(tc.body); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), tc.code) {
			t.Errorf("%s: %d %s", tc.body, rec.Code, rec.Body.String())
		}
	}
	// Argo CD (1 Gi) + every module (4 Gi) exceeds the 4 Gi allocatable.
	if rec := post(`{"modules":["traefik","cert-manager","cloudnative-pg","kyverno","harbor"]}`); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "insufficient_memory") {
		t.Errorf("over budget: %d %s", rec.Code, rec.Body.String())
	}
	if rec := doAuditRequest(env, http.MethodPost, path, `{"modules":["traefik"]}`, "portail", "bob"); rec.Code != http.StatusForbidden {
		t.Errorf("portal POST: %d", rec.Code)
	}

	rec := post(`{"modules":["traefik","cert-manager"]}`)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("POST bootstrap: %d %s", rec.Code, rec.Body.String())
	}
	readCtx, readCancel := context.WithTimeout(ctx, 2*time.Second)
	_, data, err := conn.Read(readCtx)
	readCancel()
	if err != nil {
		t.Fatalf("read instruction: %v", err)
	}
	var ins audit.Instruction
	if err := json.Unmarshal(data, &ins); err != nil {
		t.Fatalf("instruction: %v", err)
	}
	if ins.Action != audit.ActionBootstrap || ins.Params != "modules=traefik,cert-manager" {
		t.Fatalf("instruction = %+v", ins)
	}
	if err := audit.VerifyInstruction(ed25519.PublicKey(pubBytes), ins, fixed); err != nil {
		t.Fatalf("signature: %v", err)
	}

	state := decodeBody(t, env.do(http.MethodGet, path, "", "portail", ""))
	if req, _ := state["request"].(map[string]any); req == nil || req["answered"] != false || req["actor"] != "alice" {
		t.Errorf("request before answer = %v", state["request"])
	}
	if catalog, _ := state["catalog"].([]any); len(catalog) != 5 {
		t.Errorf("catalog = %v", state["catalog"])
	}

	answer := `{"type":"bootstrap","nonce":"` + ins.Nonce + `","accepted":true}`
	if err := conn.Write(ctx, websocket.MessageText, []byte(answer)); err != nil {
		t.Fatalf("answer: %v", err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		state = decodeBody(t, env.do(http.MethodGet, path, "", "portail", ""))
		if req, _ := state["request"].(map[string]any); req != nil && req["answered"] == true {
			if req["accepted"] != true {
				t.Errorf("request = %v", req)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("answer never recorded: %v", state)
		}
		time.Sleep(10 * time.Millisecond)
	}
	found := false
	for _, e := range bus.Recent(20) {
		if e.Severity == events.SeverityInfo && strings.Contains(e.Message, "bootstrap started") && strings.Contains(e.Message, "traefik, cert-manager") {
			found = true
		}
	}
	if !found {
		t.Error("bootstrap start not recorded in Activity")
	}

	// A replayed answer is a protocol violation: the link is closed.
	if err := conn.Write(ctx, websocket.MessageText, []byte(answer)); err != nil {
		t.Fatalf("replay: %v", err)
	}
	readCtx, readCancel = context.WithTimeout(ctx, 2*time.Second)
	defer readCancel()
	if _, _, err := conn.Read(readCtx); websocket.CloseStatus(err) != websocket.StatusPolicyViolation {
		t.Errorf("replayed answer: err = %v, want policy violation", err)
	}
}

func TestClusterBootstrapRoles(t *testing.T) {
	env, _, _, _ := newAuditEnv(t)
	clusterID, _, _ := registerAgent(t, env)
	path := "/api/clusters/" + clusterID + "/bootstrap"
	for _, tc := range []struct {
		method, role string
		want         int
	}{
		{http.MethodGet, "", http.StatusForbidden},
		{http.MethodGet, "portail", http.StatusOK},
		{http.MethodPost, "portail", http.StatusForbidden},
		{http.MethodDelete, "superadmin", http.StatusMethodNotAllowed},
	} {
		if rec := env.do(tc.method, path, "", tc.role, ""); rec.Code != tc.want {
			t.Errorf("%s %q: %d, want %d", tc.method, tc.role, rec.Code, tc.want)
		}
	}
	if rec := env.do(http.MethodGet, "/api/clusters/unknown/bootstrap", "", "portail", ""); rec.Code != http.StatusNotFound {
		t.Errorf("unknown cluster: %d", rec.Code)
	}
	if rec := env.do(http.MethodGet, "/api/clusters/"+clusterID+"/other", "", "portail", ""); rec.Code != http.StatusNotFound {
		t.Errorf("unknown sub-resource: %d", rec.Code)
	}
	// Without a signing key the bootstrap routes are unavailable, like the audit ones.
	plain := newClusterEnv(t)
	if rec := plain.do(http.MethodGet, path, "", "portail", ""); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("without key: %d", rec.Code)
	}
}
