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

	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/members"
)

type serviceRoles struct{ memoryDirectory }

func (*serviceRoles) Roles(context.Context) ([]members.Role, error) {
	return []members.Role{{Key: "wiki-user"}, {Key: "chat-user"}}, nil
}

// A service the server has never heard of is described, offered and opened from what the agent says alone.
func TestTheCatalogComesFromTheAgent(t *testing.T) {
	env, _, _, _ := newAuditEnv(t)
	h := env.h.WithMembers(members.NewService(&serviceRoles{}))
	srv := httptest.NewServer(h)
	defer srv.Close()
	clusterID, agentToken, _ := registerAgent(t, env)
	installed := func() map[string]any {
		var got struct{ Roles []map[string]any }
		rec := membersRequest(h, http.MethodGet, "/api/members", "", "superadmin")
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		out := map[string]any{}
		for _, r := range got.Roles {
			out[r["key"].(string)] = r["installed"]
		}
		return out
	}
	if got := installed(); got["wiki-user"] != nil {
		t.Errorf("before any agent: %v", got)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, wsURL(srv), &websocket.DialOptions{HTTPHeader: http.Header{"Authorization": {"Bearer " + agentToken}}})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.CloseNow()
	module := func(name string) string {
		return `{"name":"` + name + `","namespace":"` + name + `","service":true,"offered":true,"title":{"fr":"T","en":"T"},
			"about":{"fr":"a","en":"a"},"requires":[],"roles":[{"key":"` + name + `-user","level":"use"}]}`
	}
	heartbeat := strings.Replace(bootstrapHeartbeat(4, true), `"modules":[]`,
		`"modules":[{"name":"wiki"}],"catalog":[`+module("wiki")+`,`+module("chat")+`]`, 1)
	if err := conn.Write(ctx, websocket.MessageText, []byte(heartbeat)); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(3 * time.Second); clusterBase(t, env)["allowed"] != true; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("heartbeat not applied")
		}
	}
	if got := installed(); got["wiki-user"] != true || got["chat-user"] != false {
		t.Errorf("installed = %v", got)
	}
	var state struct{ Catalog []struct{ Name string } }
	rec := doAuditRequest(env, http.MethodGet, "/api/clusters/"+clusterID+"/bootstrap", "", "portal", "alice")
	if err := json.Unmarshal(rec.Body.Bytes(), &state); err != nil || len(state.Catalog) != 2 || state.Catalog[0].Name != "wiki" {
		t.Errorf("catalog = %+v, %v", state, err)
	}
	rec = doAuditRequest(env, http.MethodPost, "/api/clusters/"+clusterID+"/bootstrap", `{"modules":["gitlab"]}`, "superadmin", "alice")
	if rec.Code != http.StatusBadRequest {
		t.Errorf("a module the agent does not have: %d %s", rec.Code, rec.Body.String())
	}
}
