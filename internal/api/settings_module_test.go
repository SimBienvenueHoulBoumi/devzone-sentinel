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

func TestModuleSettingsEndToEnd(t *testing.T) {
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
		return doAuditRequest(env, http.MethodPut, base+"/modules/"+module+"/settings", body, role, "alice")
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
		`"modules":[{"name":"gitlab","sync":"Synced","health":"Healthy","canSleep":true,"idleAfter":0,"canEconomize":true},{"name":"nexus","canSleep":true,"idleAfter":0},{"name":"monitoring"}]`, 1)
	if err := conn.Write(ctx, websocket.MessageText, []byte(heartbeat)); err != nil {
		t.Fatal(err)
	}
	eventually("heartbeat not applied", func() bool { return clusterBase(t, env)["allowed"] == true })

	const two = `{"idleAfter":7200,"economy":true}`
	for _, tc := range []struct {
		module, role, body string
		code               int
		reason             string
	}{
		{"gitlab", "portal", two, http.StatusForbidden, "forbidden"},
		{"evil", "superadmin", two, http.StatusBadRequest, "invalid_modules"},
		{"traefik", "superadmin", two, http.StatusConflict, "module_not_installed"},
		{"monitoring", "superadmin", two, http.StatusConflict, "settings_unsupported"},
		{"nexus", "superadmin", two, http.StatusConflict, "settings_unsupported"},
		{"gitlab", "superadmin", `{"idleAfter":7200}`, http.StatusBadRequest, "bad_request"},
		{"gitlab", "superadmin", `{"automatic":true,"economy":true}`, http.StatusBadRequest, "bad_request"},
		{"gitlab", "superadmin", `{"automatic":true}`, http.StatusConflict, "settings_unsupported"}, // older agent.
		{"gitlab", "superadmin", `{"idleAfter":60,"economy":false}`, http.StatusBadRequest, "bad_request"},
	} {
		if rec := put(tc.module, tc.role, tc.body); rec.Code != tc.code || !strings.Contains(rec.Body.String(), tc.reason) {
			t.Errorf("%s as %q with %s: %d %s", tc.module, tc.role, tc.body, rec.Code, rec.Body.String())
		}
	}
	if rec := doAuditRequest(env, http.MethodGet, base+"/modules/gitlab/settings", "", "superadmin", "alice"); rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET: %d", rec.Code)
	}

	for _, tc := range []struct {
		body, params, answer, event string
		accepted                    bool
	}{
		{two, "module=gitlab;idle=7200;economy=on", `"accepted":true`, "automatic sleep after 2h0m0s without activity, economical mode, asked by alice", true},
		{`{"idleAfter":0,"economy":false}`, "module=gitlab;idle=0;economy=off", `"accepted":true`, "no automatic sleep, asked by alice", true},
		{two, "module=gitlab;idle=7200;economy=on", `"accepted":false,"error":"busy"`, "refused by cluster", false},
	} {
		if rec := put("gitlab", "superadmin", tc.body); rec.Code != http.StatusAccepted {
			t.Fatalf("PUT %s: %d %s", tc.body, rec.Code, rec.Body.String())
		}
		_, data, err := conn.Read(ctx)
		var ins audit.Instruction
		if err != nil || json.Unmarshal(data, &ins) != nil {
			t.Fatalf("read instruction: %v", err)
		}
		if ins.Action != audit.ActionSettings || ins.Params != tc.params {
			t.Fatalf("instruction = %+v", ins)
		}
		if err := conn.Write(ctx, websocket.MessageText, []byte(`{"type":"settings","nonce":"`+ins.Nonce+`",`+tc.answer+`}`)); err != nil {
			t.Fatal(err)
		}
		eventually("answer never recorded", func() bool {
			state := decodeBody(t, env.do(http.MethodGet, base, "", "portal", ""))
			req, _ := state["settings"].(map[string]any)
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

	// The automatic management: unknown to an older agent, then asked for.
	memory := func(role, body string) *httptest.ResponseRecorder {
		return doAuditRequest(env, http.MethodPut, "/api/clusters/"+clusterID+"/memory", body, role, "alice")
	}
	const off = `{"automatic":false,"limit":80}`
	if rec := memory("superadmin", off); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "settings_unsupported") {
		t.Errorf("older agent: %d %s", rec.Code, rec.Body.String())
	}
	heartbeat = strings.Replace(heartbeat, `"modules":[`, `"memory":{"automatic":true,"limit":70,"used":800,"total":1000},"modules":[`, 1)
	if err := conn.Write(ctx, websocket.MessageText, []byte(heartbeat)); err != nil {
		t.Fatal(err)
	}
	eventually("memory not in the view", func() bool {
		m, _ := clusterBase(t, env)["memory"].(map[string]any)
		return m["automatic"] == true && m["limit"] == 70.0 && m["used"] == 800.0 && m["total"] == 1000.0
	})
	for _, tc := range []struct {
		role, body string
		code       int
	}{{"portal", off, http.StatusForbidden}, {"superadmin", `{"limit":80}`, http.StatusBadRequest}, {"superadmin", `{"automatic":true,"limit":10}`, http.StatusBadRequest}} {
		if rec := memory(tc.role, tc.body); rec.Code != tc.code {
			t.Errorf("%s as %q: %d", tc.body, tc.role, rec.Code)
		}
	}
	for _, tc := range []struct {
		ask           func() *httptest.ResponseRecorder
		params, event string
	}{
		{func() *httptest.ResponseRecorder { return memory("superadmin", off) }, "memory=off;limit=80", "memory: automatic management off, asked by alice"},
		{func() *httptest.ResponseRecorder { return memory("superadmin", `{"automatic":true,"limit":60}`) }, "memory=on;limit=60", "automatic management, limit 60%, asked by alice"},
		{func() *httptest.ResponseRecorder { return put("gitlab", "superadmin", `{"automatic":true}`) }, "module=gitlab;idle=auto;economy=auto", "follows the automatic management, asked by alice"},
	} {
		if rec := tc.ask(); rec.Code != http.StatusAccepted {
			t.Fatalf("%s: %d %s", tc.params, rec.Code, rec.Body.String())
		}
		_, data, err := conn.Read(ctx)
		var ins audit.Instruction
		if err != nil || json.Unmarshal(data, &ins) != nil || ins.Params != tc.params {
			t.Fatalf("instruction = %+v, %v, want %s", ins, err, tc.params)
		}
		if err := conn.Write(ctx, websocket.MessageText, []byte(`{"type":"settings","nonce":"`+ins.Nonce+`","accepted":true}`)); err != nil {
			t.Fatal(err)
		}
		eventually("no event: "+tc.event, func() bool {
			for _, e := range bus.Recent(20) {
				if strings.Contains(e.Message, tc.event) {
					return true
				}
			}
			return false
		})
	}

	// The heartbeat carries the measures, then the sleep.
	set := strings.Replace(heartbeat, `"idleAfter":0,"canEconomize":true`, `"idleAfter":7200,"memory":3221225472,"idleSince":"2027-01-01T10:00:00Z","canEconomize":true`, 1)
	for _, msg := range []string{set, strings.Replace(set, `"canSleep":true`, `"canSleep":true,"asleep":true,"wakesOnVisit":true`, 1)} {
		if err := conn.Write(ctx, websocket.MessageText, []byte(msg)); err != nil {
			t.Fatal(err)
		}
	}
	eventually("settings not in the view", func() bool {
		modules, _ := clusterBase(t, env)["modules"].([]any)
		first, _ := modules[0].(map[string]any)
		return first["asleep"] == true && first["wakesOnVisit"] == true && first["idleAfter"] == 7200.0 && first["memory"] == 3221225472.0 && first["idleSince"] == "2027-01-01T10:00:00Z"
	})
}
