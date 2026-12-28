package api

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/audit"
	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/repair"
)

// Lien réel avec un agent simulé : annonce, instruction signée, réponse, puis résultat dans un message de vie.
func TestRepairThroughTheAgentLink(t *testing.T) {
	env, svc, _, fixed := newAuditEnv(t)
	srv := httptest.NewServer(env.h)
	defer srv.Close()
	_, agentToken, key := registerAgent(t, env)
	pub, err := base64.RawURLEncoding.DecodeString(key)
	if err != nil {
		t.Fatal(err)
	}
	agent := audit.NewLocalAgent(svc, env.reg, "lab-1")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := agent.Repair(ctx, "kind=resync;module=gitlab", "ada"); !errors.Is(err, repair.ErrBusy) {
		t.Errorf("without a link: %v", err)
	}
	conn, _, err := websocket.Dial(ctx, wsURL(srv), &websocket.DialOptions{HTTPHeader: http.Header{"Authorization": {"Bearer " + agentToken}}})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.CloseNow()
	send := func(v any) {
		t.Helper()
		data, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		if err := conn.Write(ctx, websocket.MessageText, data); err != nil {
			t.Fatal(err)
		}
	}
	state := func(ready func(repair.AgentState) bool) repair.AgentState {
		t.Helper()
		for {
			st, err := agent.State(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if ready(st) {
				return st
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	type obj = map[string]any
	beat := obj{"type": "heartbeat", "kubeVersion": "v1.33.1", "agentVersion": "v0.32.0", "repairKinds": []string{"restart", "resync"},
		"nodes":  []obj{{"name": "n1", "ready": true}, {"name": "n2", "ready": false}},
		"base":   obj{"allowed": true, "phase": "done", "modules": []obj{{"name": "gitlab", "sync": "OutOfSync"}}},
		"health": obj{"pressure": []obj{{"node": "n1", "condition": "DiskPressure"}, {"node": "n2", "condition": "MemoryPressure"}}}}
	send(beat)
	st := state(func(s repair.AgentState) bool { return s.Connected })
	if !st.Allowed || len(st.Kinds) != 2 || len(st.Modules) != 1 || len(st.NodesNotReady) != 1 || st.NodesNotReady[0] != "n2" ||
		len(st.DisksFull) != 1 || st.DisksFull[0] != "n1" {
		t.Errorf("state = %+v", st)
	}

	for refusal, want := range map[string]error{"": nil, "busy": repair.ErrBusy, "invalid_target": repair.ErrInvalidTarget} {
		done := make(chan error, 1)
		go func() {
			_, data, err := conn.Read(ctx)
			if err != nil {
				done <- err
				return
			}
			var ins audit.Instruction
			if err := json.Unmarshal(data, &ins); err != nil {
				done <- err
				return
			}
			if ins.Action != "repair" || ins.Params != "kind=resync;module=gitlab" {
				done <- errors.New("instruction " + ins.Action + " " + ins.Params)
				return
			}
			if err := audit.VerifyInstruction(ed25519.PublicKey(pub), ins, fixed); err != nil {
				done <- err
				return
			}
			answer, _ := json.Marshal(obj{"type": "repair", "nonce": ins.Nonce, "accepted": refusal == "", "error": refusal})
			done <- conn.Write(ctx, websocket.MessageText, answer)
		}()
		id, err := agent.Repair(ctx, "kind=resync;module=gitlab", "ada")
		if !errors.Is(err, want) || (id == "") != (want != nil) {
			t.Errorf("%q: id %q, err %v", refusal, id, err)
		}
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}

	beat["repairs"] = []obj{{"id": "i1", "kind": "resync", "target": "module/gitlab", "state": "not_repaired", "reason": "bad chart", "startedAt": fixed}}
	send(beat)
	st = state(func(s repair.AgentState) bool { return len(s.Repairs) == 1 })
	if st.Repairs[0] != (repair.AgentRepair{ID: "i1", State: repair.AttemptNotRepaired, Reason: "bad chart"}) {
		t.Errorf("repairs = %+v", st.Repairs)
	}
}
