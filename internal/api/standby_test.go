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

func TestModuleStandbyEndToEnd(t *testing.T) {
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
		return doAuditRequest(env, http.MethodPut, base+"/modules/"+module+"/standby", body, role, "alice")
	}
	eventually := func(what string, check func() bool) {
		t.Helper()
		for deadline := time.Now().Add(3 * time.Second); !check(); time.Sleep(10 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatal(what)
			}
		}
	}

	heartbeat := strings.Replace(bootstrapHeartbeat(4, true), `"modules":[]`,
		`"modules":[{"name":"gitlab","sync":"Synced","health":"Healthy","canSleep":true},{"name":"traefik"}]`, 1)
	if err := conn.Write(ctx, websocket.MessageText, []byte(heartbeat)); err != nil {
		t.Fatal(err)
	}
	eventually("heartbeat not applied", func() bool { return clusterBase(t, env)["allowed"] == true })

	const sleep = `{"asleep":true}`
	for _, tc := range []struct {
		module, role, body string
		code               int
		reason             string
	}{
		{"gitlab", "portal", sleep, http.StatusForbidden, "forbidden"},
		{"evil", "superadmin", sleep, http.StatusBadRequest, "invalid_modules"},
		{"nexus", "superadmin", sleep, http.StatusConflict, "module_not_installed"},
		{"traefik", "superadmin", sleep, http.StatusConflict, "standby_unsupported"},
		{"gitlab", "superadmin", `{}`, http.StatusBadRequest, "bad_request"},
		{"gitlab", "superadmin", `{"asleep":true,"x":1}`, http.StatusBadRequest, "bad_request"},
	} {
		if rec := put(tc.module, tc.role, tc.body); rec.Code != tc.code || !strings.Contains(rec.Body.String(), tc.reason) {
			t.Errorf("%s as %q with %s: %d %s", tc.module, tc.role, tc.body, rec.Code, rec.Body.String())
		}
	}
	if rec := doAuditRequest(env, http.MethodGet, base+"/modules/gitlab/standby", "", "superadmin", "alice"); rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET: %d", rec.Code)
	}

	for _, tc := range []struct {
		body, params, answer, event string
		accepted                    bool
	}{
		{sleep, "module=gitlab;state=asleep", `"accepted":true`, `"gitlab" put to sleep`, true},
		{`{"asleep":false}`, "module=gitlab;state=awake", `"accepted":true`, `"gitlab" woken up`, true},
		{sleep, "module=gitlab;state=asleep", `"accepted":false,"error":"not_installed"`, "refused by cluster", false},
	} {
		if rec := put("gitlab", "superadmin", tc.body); rec.Code != http.StatusAccepted {
			t.Fatalf("PUT %s: %d %s", tc.body, rec.Code, rec.Body.String())
		}
		_, data, err := conn.Read(ctx)
		var ins audit.Instruction
		if err != nil || json.Unmarshal(data, &ins) != nil {
			t.Fatalf("read instruction: %v", err)
		}
		if ins.Action != audit.ActionStandby || ins.Params != tc.params {
			t.Fatalf("instruction = %+v", ins)
		}
		if err := conn.Write(ctx, websocket.MessageText, []byte(`{"type":"standby","nonce":"`+ins.Nonce+`",`+tc.answer+`}`)); err != nil {
			t.Fatal(err)
		}
		eventually("answer never recorded", func() bool {
			state := decodeBody(t, env.do(http.MethodGet, base, "", "portal", ""))
			req, _ := state["standby"].(map[string]any)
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

	// The heartbeat says it sleeps: the view carries it.
	asleep := strings.Replace(heartbeat, `"canSleep":true`, `"canSleep":true,"asleep":true`, 1)
	if err := conn.Write(ctx, websocket.MessageText, []byte(asleep)); err != nil {
		t.Fatal(err)
	}
	eventually("asleep not in the view", func() bool {
		modules, _ := clusterBase(t, env)["modules"].([]any)
		first, _ := modules[0].(map[string]any)
		return first["asleep"] == true && first["canSleep"] == true
	})
}
