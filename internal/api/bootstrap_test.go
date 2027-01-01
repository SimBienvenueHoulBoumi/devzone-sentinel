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
	rec := env.do(http.MethodGet, "/api/clusters", "", "portal", "")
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
		{`{"modules":["zitadel","traefik"],"domain":"example.org"}`, "invalid_modules"},
		{`{"modules":["traefik","nexus"]}`, "invalid_domain"},
		{`{"modules":["traefik"],"domain":"Not A Domain"}`, "invalid_domain"},
	} {
		if rec := post(tc.body); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), tc.code) {
			t.Errorf("%s: %d %s", tc.body, rec.Code, rec.Body.String())
		}
	}
	// Argo CD (1 Gi) + every module (4 Gi) exceeds the 4 Gi allocatable.
	if rec := post(`{"modules":["traefik","cert-manager","cloudnative-pg","kyverno","harbor"]}`); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "insufficient_memory") {
		t.Errorf("over budget: %d %s", rec.Code, rec.Body.String())
	}
	// A platform in place keeps its domain.
	beat(strings.Replace(bootstrapHeartbeat(4, true), `"modules":[]`, `"domain":"example.org","modules":[]`, 1), func() bool { return clusterBase(t, env)["domain"] == "example.org" })
	if rec := post(`{"modules":["traefik"],"domain":"other.org"}`); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "domain_locked") {
		t.Errorf("another domain: %d %s", rec.Code, rec.Body.String())
	}
	if rec := doAuditRequest(env, http.MethodPost, path, `{"modules":["traefik"]}`, "portal", "bob"); rec.Code != http.StatusForbidden {
		t.Errorf("portal POST: %d", rec.Code)
	}

	rec := post(`{"modules":["traefik","cert-manager"],"domain":"example.org","issuer":"selfsigned"}`)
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
	if ins.Action != audit.ActionBootstrap || ins.Params != "modules=traefik,cert-manager;domain=example.org;issuer=selfsigned" {
		t.Fatalf("instruction = %+v", ins)
	}
	if err := audit.VerifyInstruction(ed25519.PublicKey(pubBytes), ins, fixed); err != nil {
		t.Fatalf("signature: %v", err)
	}

	state := decodeBody(t, env.do(http.MethodGet, path, "", "portal", ""))
	if req, _ := state["request"].(map[string]any); req == nil || req["answered"] != false || req["actor"] != "alice" || req["domain"] != "example.org" {
		t.Errorf("request before answer = %v", state["request"])
	}
	if catalog, _ := state["catalog"].([]any); len(catalog) != 11 {
		t.Errorf("catalog = %v", state["catalog"])
	}

	answer := `{"type":"bootstrap","nonce":"` + ins.Nonce + `","accepted":true}`
	if err := conn.Write(ctx, websocket.MessageText, []byte(answer)); err != nil {
		t.Fatalf("answer: %v", err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		state = decodeBody(t, env.do(http.MethodGet, path, "", "portal", ""))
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
		{http.MethodGet, "portal", http.StatusOK},
		{http.MethodPost, "portal", http.StatusForbidden},
		{http.MethodDelete, "superadmin", http.StatusMethodNotAllowed},
	} {
		if rec := env.do(tc.method, path, "", tc.role, ""); rec.Code != tc.want {
			t.Errorf("%s %q: %d, want %d", tc.method, tc.role, rec.Code, tc.want)
		}
	}
	if rec := env.do(http.MethodGet, "/api/clusters/unknown/bootstrap", "", "portal", ""); rec.Code != http.StatusNotFound {
		t.Errorf("unknown cluster: %d", rec.Code)
	}
	if rec := env.do(http.MethodGet, "/api/clusters/"+clusterID+"/other", "", "portal", ""); rec.Code != http.StatusNotFound {
		t.Errorf("unknown sub-resource: %d", rec.Code)
	}
	// Without a signing key the bootstrap routes are unavailable, like the audit ones.
	plain := newClusterEnv(t)
	if rec := plain.do(http.MethodGet, path, "", "portal", ""); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("without key: %d", rec.Code)
	}
}

func TestBaseModuleRemovalEndToEnd(t *testing.T) {
	env, _, bus, fixed := newAuditEnv(t)
	srv := httptest.NewServer(env.h)
	defer srv.Close()
	clusterID, agentToken, signingPublicKey := registerAgent(t, env)
	path := "/api/clusters/" + clusterID + "/bootstrap/modules/"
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
	del := func(module, role string) *httptest.ResponseRecorder {
		return doAuditRequest(env, http.MethodDelete, path+module, "", role, "alice")
	}
	waitBase := func(check func(map[string]any) bool) {
		t.Helper()
		deadline := time.Now().Add(3 * time.Second)
		for !check(clusterBase(t, env)) {
			if time.Now().After(deadline) {
				t.Fatal("heartbeat not applied")
			}
			time.Sleep(10 * time.Millisecond)
		}
	}

	notAllowed := strings.Replace(bootstrapHeartbeat(4, false), `"modules":[]`, `"modules":[{"name":"harbor"}]`, 1)
	if err := conn.Write(ctx, websocket.MessageText, []byte(notAllowed)); err != nil {
		t.Fatal(err)
	}
	waitBase(func(b map[string]any) bool { return b != nil })
	if rec := del("harbor", "superadmin"); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "bootstrap_not_allowed") {
		t.Errorf("without opt-in: %d %s", rec.Code, rec.Body.String())
	}

	allowed := strings.Replace(bootstrapHeartbeat(4, true), `"modules":[]`, `"modules":[{"name":"harbor","sync":"Synced","health":"Healthy"}]`, 1)
	if err := conn.Write(ctx, websocket.MessageText, []byte(allowed)); err != nil {
		t.Fatal(err)
	}
	waitBase(func(b map[string]any) bool { return b["allowed"] == true })
	for _, tc := range []struct {
		module, role string
		code         int
		reason       string
	}{
		{"evil", "superadmin", http.StatusBadRequest, "invalid_modules"},
		{"kyverno", "superadmin", http.StatusConflict, "module_not_installed"},
		{"harbor", "portal", http.StatusForbidden, "forbidden"},
	} {
		if rec := del(tc.module, tc.role); rec.Code != tc.code || !strings.Contains(rec.Body.String(), tc.reason) {
			t.Errorf("%s as %q: %d %s", tc.module, tc.role, rec.Code, rec.Body.String())
		}
	}
	if rec := doAuditRequest(env, http.MethodPost, path+"harbor", "", "superadmin", "alice"); rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST on a module: %d", rec.Code)
	}

	for query, want := range map[string]struct {
		code   int
		reason string
	}{
		"harbor?data=erase":           {http.StatusConflict, "not_erasable"},
		"harbor?data=all":             {http.StatusBadRequest, "bad_request"},
		"harbor?data=":                {http.StatusBadRequest, "bad_request"},
		"harbor?data=keep&data=erase": {http.StatusBadRequest, "bad_request"},
	} {
		if rec := del(query, "superadmin"); rec.Code != want.code || !strings.Contains(rec.Body.String(), want.reason) {
			t.Errorf("%s: %d %s", query, rec.Code, rec.Body.String())
		}
	}
	if rec := del("harbor", "superadmin"); rec.Code != http.StatusAccepted {
		t.Fatalf("DELETE module: %d %s", rec.Code, rec.Body.String())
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
	if ins.Action != audit.ActionRemoveModule || ins.Params != "module=harbor" {
		t.Fatalf("instruction = %+v", ins)
	}
	if err := audit.VerifyInstruction(ed25519.PublicKey(pubBytes), ins, fixed); err != nil {
		t.Fatalf("signature: %v", err)
	}
	state := decodeBody(t, env.do(http.MethodGet, "/api/clusters/"+clusterID+"/bootstrap", "", "portal", ""))
	if rem, _ := state["removal"].(map[string]any); rem == nil || rem["module"] != "harbor" || rem["answered"] != false {
		t.Errorf("removal before answer = %v", state["removal"])
	}

	answer := `{"type":"remove-module","nonce":"` + ins.Nonce + `","accepted":false,"error":"busy"}`
	if err := conn.Write(ctx, websocket.MessageText, []byte(answer)); err != nil {
		t.Fatalf("answer: %v", err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		state = decodeBody(t, env.do(http.MethodGet, "/api/clusters/"+clusterID+"/bootstrap", "", "portal", ""))
		if rem, _ := state["removal"].(map[string]any); rem != nil && rem["answered"] == true {
			if rem["accepted"] != false || rem["error"] != "busy" {
				t.Errorf("removal = %v", rem)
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
		if e.Severity == events.SeverityWarning && strings.Contains(e.Message, "removal refused") && strings.Contains(e.Message, "busy") {
			found = true
		}
	}
	if !found {
		t.Error("removal refusal not recorded in Activity")
	}

	// A remove-module answer with the bootstrap type is refused: the link is closed.
	if rec := del("harbor", "superadmin"); rec.Code != http.StatusAccepted {
		t.Fatalf("second DELETE: %d", rec.Code)
	}
	readCtx, readCancel = context.WithTimeout(ctx, 2*time.Second)
	_, data, err = conn.Read(readCtx)
	readCancel()
	if err != nil || json.Unmarshal(data, &ins) != nil {
		t.Fatalf("second instruction: %v", err)
	}
	wrong := `{"type":"bootstrap","nonce":"` + ins.Nonce + `","accepted":true}`
	if err := conn.Write(ctx, websocket.MessageText, []byte(wrong)); err != nil {
		t.Fatal(err)
	}
	readCtx, readCancel = context.WithTimeout(ctx, 2*time.Second)
	defer readCancel()
	if _, _, err := conn.Read(readCtx); websocket.CloseStatus(err) != websocket.StatusPolicyViolation {
		t.Errorf("mismatched answer: err = %v, want policy violation", err)
	}
}
