package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/audit"
	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/remote"
)

// A remote cluster is supervised through its agent, and only the routes that name it show it.
func TestRemoteClusterEndToEnd(t *testing.T) {
	env, svc, bus, _ := newAuditEnv(t)
	env.h.WithEvents(bus, "")
	sup := remote.New(env.reg, svc, remote.Options{NotReadyAfter: time.Minute, Retention: time.Hour, SaturationPercent: 90, SaturationSamples: 3}, nil, env.h.Now)
	svc.WithSupervision(sup.Handle)
	env.h.WithRemote(sup)
	srv := httptest.NewServer(env.h)
	defer srv.Close()
	id, token, _ := registerAgent(t, env)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, wsURL(srv), &websocket.DialOptions{HTTPHeader: http.Header{"Authorization": {"Bearer " + token}}})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.CloseNow()
	write := func(msg string) {
		t.Helper()
		if err := conn.Write(ctx, websocket.MessageText, []byte(msg)); err != nil {
			t.Fatal(err)
		}
	}
	get := func(path string) *httptest.ResponseRecorder {
		return env.do(http.MethodGet, path, "", "superadmin", "")
	}
	wait := func(path string, code int) *httptest.ResponseRecorder {
		t.Helper()
		for end := time.Now().Add(3 * time.Second); ; time.Sleep(5 * time.Millisecond) {
			rec := get(path)
			if rec.Code == code {
				return rec
			}
			if time.Now().After(end) {
				t.Fatalf("%s: %d %s, want %d", path, rec.Code, rec.Body, code)
			}
		}
	}
	apps := "/api/apps?cluster=" + id
	heartbeat := `{"type":"heartbeat","kubeVersion":"v1.33.1","agentVersion":"1","nodes":[]%s}`

	if rec := env.do(http.MethodGet, "/api/apps?cluster=nobody", "", "portal", ""); rec.Code != http.StatusForbidden {
		t.Fatalf("a member learns whether a cluster exists: %d", rec.Code)
	}
	wait("/api/apps?cluster=nobody", http.StatusNotFound)
	write(fmt.Sprintf(heartbeat, ""))
	if rec := wait(apps, http.StatusConflict); !strings.Contains(rec.Body.String(), "agent_too_old") {
		t.Fatalf("body %s", rec.Body)
	}
	write(fmt.Sprintf(heartbeat, `,"supervision":true`))
	wait(apps, http.StatusServiceUnavailable)

	before := len(bus.Snapshot())
	sup.Ask(ctx)
	_, data, err := conn.Read(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var ins audit.Instruction
	if err := json.Unmarshal(data, &ins); err != nil || ins.Action != audit.ActionSupervision {
		t.Fatalf("instruction %s, %v", data, err)
	}
	if n := len(bus.Snapshot()); n != before {
		t.Fatalf("a routine read was written in Activity (%d then %d)", before, n)
	}
	// An answer to nothing is dropped and the link stays open.
	write(`{"type":"supervision","nonce":"unknown","report":{}}`)
	write(`{"type":"supervision","nonce":"` + ins.Nonce + `","report":{"workloads":[
		{"kind":"StatefulSet","namespace":"shop","name":"db","desired":1,"ready":0,"reason":"CrashLoopBackOff"}],
		"nodes":[{"name":"n1","cpu":500,"cpuAllocatable":1000,"memory":1,"memoryAllocatable":4}]}}`)

	rec := wait(apps, http.StatusOK)
	if !strings.Contains(rec.Body.String(), `"name":"db"`) || !strings.Contains(rec.Body.String(), `"healthy":false`) {
		t.Fatalf("apps %s", rec.Body)
	}
	if rec := get("/api/apps"); strings.Contains(rec.Body.String(), `"db"`) {
		t.Fatal("the cluster of the console shows the applications of another one")
	}
	if rec := get("/api/metrics?metric=cpu&scope=node&cluster=" + id); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `,50]`) {
		t.Fatalf("metrics %d %s", rec.Code, rec.Body)
	}
	if rec := get("/api/events?cluster=" + id); !strings.Contains(rec.Body.String(), "shop/db") {
		t.Fatalf("events %s", rec.Body)
	}
	if rec := get("/api/events"); strings.Contains(rec.Body.String(), "shop/db") {
		t.Fatal("the alert of a remote cluster is in the journal of the console")
	}
	if rec := get("/api/history?cluster=" + id); strings.TrimSpace(rec.Body.String()) != "[]" {
		t.Fatalf("history %s", rec.Body)
	}
}
