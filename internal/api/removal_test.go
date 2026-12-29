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

// The choice about the data is signed, shown while the agent answers, and written in the activity.
func TestRemovalCarriesTheChoiceAboutTheData(t *testing.T) {
	env, _, bus, _ := newAuditEnv(t)
	srv := httptest.NewServer(env.h)
	defer srv.Close()
	clusterID, agentToken, _ := registerAgent(t, env)
	base := "/api/clusters/" + clusterID + "/bootstrap"
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, wsURL(srv), &websocket.DialOptions{HTTPHeader: http.Header{"Authorization": {"Bearer " + agentToken}}})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.CloseNow()
	eventually := func(what string, check func() bool) {
		t.Helper()
		for deadline := time.Now().Add(3 * time.Second); !check(); time.Sleep(10 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatal(what)
			}
		}
	}
	send := func(modules string) {
		t.Helper()
		beat := strings.Replace(bootstrapHeartbeat(4, true), `"modules":[]`, `"modules":[`+modules+`]`, 1)
		if err := conn.Write(ctx, websocket.MessageText, []byte(beat)); err != nil {
			t.Fatal(err)
		}
	}
	send(`{"name":"gitlab","sync":"Synced","health":"Healthy","erasable":true}`)
	eventually("heartbeat not applied", func() bool { return clusterBase(t, env)["allowed"] == true })

	for _, tc := range []struct {
		query, params, event string
		erase                bool
	}{
		{"", "module=gitlab", "data kept", false},
		{"?data=keep", "module=gitlab", "data kept", false},
		{"?data=erase", "module=gitlab;data=erase", "data being erased", true},
	} {
		if rec := doAuditRequest(env, http.MethodDelete, base+"/modules/gitlab"+tc.query, "", "superadmin", "alice"); rec.Code != http.StatusAccepted {
			t.Fatalf("%q: %d %s", tc.query, rec.Code, rec.Body.String())
		}
		_, data, err := conn.Read(ctx)
		var ins audit.Instruction
		if err != nil || json.Unmarshal(data, &ins) != nil || ins.Params != tc.params {
			t.Fatalf("%q: instruction = %+v, err = %v", tc.query, ins, err)
		}
		removal := func() map[string]any {
			state := decodeBody(t, env.do(http.MethodGet, base, "", "portal", ""))
			rem, _ := state["removal"].(map[string]any)
			return rem
		}
		if rem := removal(); rem["eraseData"] != tc.erase || rem["answered"] != false {
			t.Errorf("%q: removal = %v", tc.query, rem)
		}
		if err := conn.Write(ctx, websocket.MessageText, []byte(`{"type":"remove-module","nonce":"`+ins.Nonce+`","accepted":true}`)); err != nil {
			t.Fatal(err)
		}
		eventually("answer never recorded", func() bool { return removal()["accepted"] == true })
		if last := bus.Recent(1); len(last) != 1 || !strings.Contains(last[0].Message, tc.event) || !strings.Contains(last[0].Message, "alice") {
			t.Errorf("%q: activity = %+v", tc.query, last)
		}
	}

	send(`{"name":"gitlab","removing":true,"erasable":true}`)
	eventually("removal not applied", func() bool {
		modules, _ := clusterBase(t, env)["modules"].([]any)
		return len(modules) == 1 && modules[0].(map[string]any)["removing"] == true
	})
	if rec := doAuditRequest(env, http.MethodDelete, base+"/modules/gitlab", "", "superadmin", "alice"); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "module_removing") {
		t.Errorf("removal of a module being removed: %d %s", rec.Code, rec.Body.String())
	}
}
