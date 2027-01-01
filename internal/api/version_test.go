package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/audit"
)

func TestModuleVersionEndToEnd(t *testing.T) {
	env, _, bus, _ := newAuditEnv(t)
	srv := httptest.NewServer(env.h)
	defer srv.Close()
	clusterID, agentToken, _ := registerAgent(t, env)
	base := "/api/clusters/" + clusterID + "/bootstrap"

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, wsURL(srv), &websocket.DialOptions{
		HTTPHeader: http.Header{"Authorization": {"Bearer " + agentToken}},
	})
	if err != nil {
		t.Fatalf("WebSocket connection: %v", err)
	}
	defer conn.CloseNow()
	put := func(module, role, body string) *httptest.ResponseRecorder {
		return doAuditRequest(env, http.MethodPut, base+"/modules/"+module+"/version", body, role, "alice")
	}
	eventually := func(what string, check func() bool) {
		t.Helper()
		for deadline := time.Now().Add(3 * time.Second); !check(); time.Sleep(10 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatal(what)
			}
		}
	}

	heartbeat := strings.Replace(bootstrapHeartbeat(4, true), `"modules":[]`, `"modules":[
		{"name":"gitlab","version":"19.6.1","available":"19.6.4","choices":["19.6.4","19.6.3"],"security":true,"previous":"19.6.2"},
		{"name":"nexus","asleep":true,"available":"3.99.3"},{"name":"traefik"}]`, 1)
	if err := conn.Write(ctx, websocket.MessageText, []byte(heartbeat)); err != nil {
		t.Fatal(err)
	}
	eventually("heartbeat not applied", func() bool { return clusterBase(t, env)["allowed"] == true })

	const forward, back = `{"to":"new"}`, `{"to":"previous"}`
	for _, tc := range []struct {
		module, role, body string
		code               int
		reason             string
	}{
		{"gitlab", "portal", forward, http.StatusForbidden, "forbidden"},
		{"evil", "superadmin", forward, http.StatusBadRequest, "invalid_modules"},
		{"monitoring", "superadmin", forward, http.StatusConflict, "module_not_installed"},
		{"traefik", "superadmin", forward, http.StatusConflict, "no_version"},
		{"nexus", "superadmin", forward, http.StatusConflict, "module_asleep"},
		{"nexus", "superadmin", back, http.StatusConflict, "no_version"},
		{"gitlab", "superadmin", `{}`, http.StatusBadRequest, "bad_request"},
		{"gitlab", "superadmin", `{"to":"18.0.0"}`, http.StatusConflict, "no_version"},
		{"nexus", "superadmin", `{"to":"3.99.3"}`, http.StatusConflict, "no_version"},
		{"gitlab", "superadmin", `{"to":"latest"}`, http.StatusBadRequest, "bad_request"},
		{"gitlab", "superadmin", `{"to":"19.6.3;to=previous"}`, http.StatusBadRequest, "bad_request"},
	} {
		if rec := put(tc.module, tc.role, tc.body); rec.Code != tc.code || !strings.Contains(rec.Body.String(), tc.reason) {
			t.Errorf("%s as %q with %s: %d %s", tc.module, tc.role, tc.body, rec.Code, rec.Body.String())
		}
	}
	if rec := doAuditRequest(env, http.MethodGet, base+"/modules/gitlab/version", "", "superadmin", "alice"); rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET: %d", rec.Code)
	}

	for _, tc := range []struct {
		body, params, answer, event string
		accepted                    bool
	}{
		{forward, "module=gitlab;to=new", `"accepted":true`, `"gitlab": move to version 19.6.4 asked by alice`, true},
		{`{"to":"19.6.3"}`, "module=gitlab;to=19.6.3", `"accepted":true`, `"gitlab": move to version 19.6.3 asked by alice`, true},
		{back, "module=gitlab;to=previous", `"accepted":true`, `"gitlab": move to version 19.6.2 asked by alice`, true},
		{forward, "module=gitlab;to=new", `"accepted":false,"error":"no_version"`, "refused by cluster", false},
	} {
		if rec := put("gitlab", "superadmin", tc.body); rec.Code != http.StatusAccepted {
			t.Fatalf("PUT %s: %d %s", tc.body, rec.Code, rec.Body.String())
		}
		_, data, err := conn.Read(ctx)
		var ins audit.Instruction
		if err != nil || json.Unmarshal(data, &ins) != nil {
			t.Fatalf("read instruction: %v", err)
		}
		if ins.Action != audit.ActionUpdate || ins.Params != tc.params {
			t.Fatalf("instruction = %+v", ins)
		}
		if err := conn.Write(ctx, websocket.MessageText, []byte(`{"type":"update","nonce":"`+ins.Nonce+`",`+tc.answer+`}`)); err != nil {
			t.Fatal(err)
		}
		eventually("answer never recorded", func() bool {
			state := decodeBody(t, env.do(http.MethodGet, base, "", "portal", ""))
			req, _ := state["version"].(map[string]any)
			return req != nil && req["answered"] == true && req["module"] == "gitlab" && req["accepted"] == tc.accepted
		})
		eventually("no event: "+tc.event, func() bool {
			for _, e := range bus.Recent(20) {
				if strings.Contains(e.Message, tc.event) {
					return true
				}
			}
			return false
		})
	}

	// The heartbeat tells the step: the view carries it, and no other update starts meanwhile.
	moving := strings.Replace(heartbeat, `"security":true`, `"security":true,"update":{"step":"copying","from":"19.6.3","to":"19.6.4"}`, 1)
	if err := conn.Write(ctx, websocket.MessageText, []byte(moving)); err != nil {
		t.Fatal(err)
	}
	eventually("step not in the view", func() bool {
		modules, _ := clusterBase(t, env)["modules"].([]any)
		first, _ := modules[0].(map[string]any)
		update, _ := first["update"].(map[string]any)
		return update["step"] == "copying" && first["security"] == true
	})
	if rec := put("gitlab", "superadmin", forward); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "module_updating") {
		t.Errorf("during an update: %d %s", rec.Code, rec.Body.String())
	}
}
