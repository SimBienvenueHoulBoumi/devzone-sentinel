package api

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/audit"
	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/events"
)

func TestClusterAuditEndToEnd(t *testing.T) {
	env, _, bus, fixed := newAuditEnv(t)
	srv := httptest.NewServer(env.h)
	defer srv.Close()
	clusterID, agentToken, signingPublicKey := registerAgent(t, env)
	path := "/api/clusters/" + clusterID + "/audit"

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	pubBytes, err := base64.RawURLEncoding.DecodeString(signingPublicKey)
	if err != nil {
		t.Fatalf("public key: %v", err)
	}
	pub := ed25519.PublicKey(pubBytes)

	conn, _, err := websocket.Dial(ctx, wsURL(srv), &websocket.DialOptions{
		HTTPHeader: http.Header{"Authorization": {"Bearer " + agentToken}},
	})
	if err != nil {
		t.Fatalf("WebSocket connection: %v", err)
	}
	defer conn.CloseNow()

	// A heartbeat proves the link is attached before requesting the audit.
	hb := `{"type":"heartbeat","kubeVersion":"v1.31.0","agentVersion":"0.1.0","nodes":[{"name":"n1","ready":true}]}`
	if err := conn.Write(ctx, websocket.MessageText, []byte(hb)); err != nil {
		t.Fatalf("heartbeat: %v", err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for !clusterConnected(t, env, "portail") {
		if time.Now().After(deadline) {
			t.Fatal("cluster never connected")
		}
		time.Sleep(10 * time.Millisecond)
	}

	if rec := env.do(http.MethodGet, path, "", "portail", ""); rec.Code != http.StatusNotFound {
		t.Fatalf("GET before audit: status %d, want 404", rec.Code)
	}
	rec := doAuditRequest(env, http.MethodPost, path, "", "superadmin", "alice")
	if rec.Code != http.StatusAccepted {
		t.Fatalf("POST audit: status %d, body %s", rec.Code, rec.Body.String())
	}
	accepted := decodeBody(t, rec)
	instructionID, _ := accepted["instructionId"].(string)
	if instructionID == "" || accepted["expiresAt"] == "" {
		t.Fatalf("incomplete 202 response: %v", accepted)
	}

	readCtx, readCancel := context.WithTimeout(ctx, 2*time.Second)
	_, data, err := conn.Read(readCtx)
	readCancel()
	if err != nil {
		t.Fatalf("read instruction: %v", err)
	}
	var ins audit.Instruction
	if err := json.Unmarshal(data, &ins); err != nil {
		t.Fatalf("unreadable instruction: %v", err)
	}
	if ins.ID != instructionID || ins.Type != audit.InstructionType || ins.Action != audit.ActionInventory {
		t.Fatalf("unexpected instruction: %+v", ins)
	}
	if err := audit.VerifyInstruction(pub, ins, fixed); err != nil {
		t.Fatalf("instruction signature: %v", err)
	}

	// Activity: a timestamped console/cluster event with cluster, action and author.
	recent := bus.Recent(10)
	foundEvent := false
	for _, e := range recent {
		if e.Kind == events.KindCluster && e.Source == events.SourceConsole && e.Subject == "lab-1" &&
			strings.Contains(e.Message, "inventory") && strings.Contains(e.Message, "lab-1") &&
			strings.Contains(e.Message, "alice") {
			foundEvent = true
			if !e.Time.Equal(fixed) || e.Severity != events.SeverityInfo {
				t.Errorf("instruction event with wrong time or severity: %+v", e)
			}
		}
	}
	if !foundEvent {
		t.Fatalf("no instruction event in Activity: %+v", recent)
	}

	inv := audit.Inventory{
		Namespaces: []string{"default"},
		Pods: []audit.Pod{
			{
				Namespace: "default",
				Name:      "web-1",
				Phase:     "Running",
				SecurityContext: audit.SecurityContext{
					RunAsNonRoot: auditBoolPtr(true),
					RunAsUser:    auditInt64Ptr(1000),
				},
				Containers: []audit.Container{
					{
						Name:  "app",
						Image: "nginx",
						Resources: audit.Resources{Limits: audit.ResourceLimits{
							CPU: "500m", Memory: "256Mi",
						}},
					},
					{
						Name:  "worker",
						Image: "harbor.devzone.internal/app/worker:1.2.3",
						Resources: audit.Resources{Limits: audit.ResourceLimits{
							CPU: "500m", Memory: "256Mi",
						}},
					},
				},
			},
			{
				Namespace: "default",
				Name:      "db-1",
				Phase:     "Running",
				SecurityContext: audit.SecurityContext{
					RunAsNonRoot: auditBoolPtr(true),
				},
				Containers: []audit.Container{{
					Name:  "db",
					Image: "postgres:16",
					SecurityContext: audit.SecurityContext{
						RunAsNonRoot: auditBoolPtr(false),
					},
					Resources: audit.Resources{Limits: audit.ResourceLimits{CPU: "1"}},
				}},
			},
		},
		Ingresses: []audit.Ingress{{Namespace: "default", Name: "legacy"}},
	}
	rawInv, err := json.Marshal(inv)
	if err != nil {
		t.Fatalf("inventory: %v", err)
	}
	reply, err := json.Marshal(map[string]any{
		"type":      audit.InventoryType,
		"nonce":     ins.Nonce,
		"inventory": json.RawMessage(rawInv),
	})
	if err != nil {
		t.Fatalf("reply: %v", err)
	}
	if err := conn.Write(ctx, websocket.MessageText, reply); err != nil {
		t.Fatalf("send inventory: %v", err)
	}

	var report audit.Report
	deadline = time.Now().Add(3 * time.Second)
	for {
		rec = env.do(http.MethodGet, path, "", "portail", "")
		if rec.Code == http.StatusOK {
			if err := json.Unmarshal(rec.Body.Bytes(), &report); err != nil {
				t.Fatalf("unreadable report: %v", err)
			}
			break
		}
		if rec.Code != http.StatusNotFound {
			t.Fatalf("GET audit: status %d, body %s", rec.Code, rec.Body.String())
		}
		if time.Now().After(deadline) {
			t.Fatal("audit report never became available")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if report.ClusterID != clusterID || !report.GeneratedAt.Equal(fixed) || len(report.Checks) != 4 {
		t.Fatalf("unexpected report: %+v", report)
	}
	wantIDs := []string{
		audit.CheckImageWithoutTag,
		audit.CheckContainerRoot,
		audit.CheckMissingResourceLimits,
		audit.CheckIngressWithoutTLS,
	}
	for i, want := range wantIDs {
		c := report.Checks[i]
		if c.ID != want || c.OK || len(c.Findings) != 1 {
			t.Errorf("check %q: %+v, want one finding", want, c)
		}
		if len(c.Findings) == 1 && (c.Findings[0].Namespace != "default" || c.Findings[0].Message == "") {
			t.Errorf("incomplete finding for %q: %+v", want, c.Findings[0])
		}
	}

	// Replaying the response with the same nonce closes the link and leaves the report unchanged.
	if err := conn.Write(ctx, websocket.MessageText, reply); err == nil {
		replayCtx, replayCancel := context.WithTimeout(ctx, 2*time.Second)
		if _, _, err := conn.Read(replayCtx); err == nil {
			t.Fatal("link stayed open after a replayed nonce")
		}
		replayCancel()
	}
	if rec := env.do(http.MethodGet, path, "", "portail", ""); rec.Code != http.StatusOK {
		t.Fatalf("report lost after replay: status %d", rec.Code)
	}
}
