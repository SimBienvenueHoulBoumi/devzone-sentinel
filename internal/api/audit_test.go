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

func auditBoolPtr(v bool) *bool    { return &v }
func auditInt64Ptr(v int64) *int64 { return &v }

// newAuditEnv branche un service d'audit réel (signer Ed25519, horloge figée) sur un environnement de clusters.
func newAuditEnv(t *testing.T) (*clusterEnv, *audit.Service, *events.Bus, time.Time) {
	t.Helper()
	seed := make([]byte, ed25519.SeedSize)
	for i := range seed {
		seed[i] = byte(i + 1)
	}
	signer, err := audit.NewSigner(seed)
	if err != nil {
		t.Fatalf("NewSigner : %v", err)
	}
	fixed := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	bus := events.NewBus(32, func() time.Time { return fixed })
	env := newClusterEnv(t)
	svc := audit.NewService(env.reg, signer, bus, nil, func() time.Time { return fixed })
	env.h.WithAudit(svc)
	return env, svc, bus, fixed
}

func doAuditRequest(env *clusterEnv, method, path, body, role, user string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if role != "" {
		req.Header.Set("X-Auth-Request-Groups", role)
	}
	if user != "" {
		req.Header.Set("X-Auth-Request-User", user)
	}
	rec := httptest.NewRecorder()
	env.h.ServeHTTP(rec, req)
	return rec
}

// registerAgent crée un cluster, échange le jeton d'enregistrement et renvoie l'identité et la clé publique reçue.
func registerAgent(t *testing.T, env *clusterEnv) (clusterID, agentToken, signingPublicKey string) {
	t.Helper()
	token := env.createRegistration(t, "lab-1")
	rec := env.do(http.MethodPost, "/api/agents/register", `{"token":"`+token+`","kubeVersion":"v1.31.0","nodes":[]}`, "", "")
	if rec.Code != http.StatusCreated {
		t.Fatalf("échange : statut %d, corps %s", rec.Code, rec.Body.String())
	}
	out := decodeBody(t, rec)
	clusterID, _ = out["clusterId"].(string)
	agentToken, _ = out["agentToken"].(string)
	signingPublicKey, _ = out["signingPublicKey"].(string)
	if clusterID == "" || agentToken == "" {
		t.Fatalf("identité incomplète : %v", out)
	}
	return clusterID, agentToken, signingPublicKey
}

func TestAgentRegisterExposesSigningPublicKeyOnlyWhenAuditEnabled(t *testing.T) {
	env := newClusterEnv(t)
	token := env.createRegistration(t, "lab-1")
	rec := env.do(http.MethodPost, "/api/agents/register", `{"token":"`+token+`"}`, "", "")
	if rec.Code != http.StatusCreated {
		t.Fatalf("statut %d, corps %s", rec.Code, rec.Body.String())
	}
	if _, present := decodeBody(t, rec)["signingPublicKey"]; present {
		t.Fatal("clé publique exposée sans service d'audit")
	}

	auditEnv, svc, _, _ := newAuditEnv(t)
	_, _, publicKey := registerAgent(t, auditEnv)
	if publicKey == "" || publicKey != svc.PublicKey() {
		t.Fatalf("clé publique %q, attendu %q", publicKey, svc.PublicKey())
	}
	if _, err := base64.RawURLEncoding.DecodeString(publicKey); err != nil {
		t.Fatalf("clé publique non base64url : %v", err)
	}
}

func TestClusterAuditUnavailableWithoutSigningKey(t *testing.T) {
	env := newClusterEnv(t)
	for _, method := range []string{http.MethodGet, http.MethodPost} {
		rec := env.do(method, "/api/clusters/7b2d9ff88844b6bd9e05d02a/audit", "", "superadmin", "")
		if rec.Code != http.StatusServiceUnavailable {
			t.Errorf("%s sans clé : statut %d, attendu 503", method, rec.Code)
		}
	}
}

func TestClusterAuditRequiresSuperadminForPostAndKnownCluster(t *testing.T) {
	env, _, _, _ := newAuditEnv(t)
	clusterID, _, _ := registerAgent(t, env)
	path := "/api/clusters/" + clusterID + "/audit"

	// Rôles : GET ouvert au portail, POST réservé au superadmin.
	for _, tc := range []struct {
		method, role string
		want         int
	}{
		{http.MethodGet, "", http.StatusForbidden},
		{http.MethodGet, "portail", http.StatusNotFound}, // pas encore de rapport
		{http.MethodPost, "", http.StatusForbidden},
		{http.MethodPost, "portail", http.StatusForbidden},
		{http.MethodPut, "superadmin", http.StatusMethodNotAllowed},
		{http.MethodGet, "superadmin", http.StatusNotFound},
	} {
		rec := env.do(tc.method, path, "", tc.role, "")
		if rec.Code != tc.want {
			t.Errorf("%s rôle %q : statut %d, attendu %d", tc.method, tc.role, rec.Code, tc.want)
		}
	}

	// Cluster inconnu : 404 ; cluster connu mais agent non connecté : 503.
	rec := env.do(http.MethodPost, "/api/clusters/inconnu/audit", "", "superadmin", "")
	if rec.Code != http.StatusNotFound {
		t.Errorf("cluster inconnu : statut %d, attendu 404", rec.Code)
	}
	rec = env.do(http.MethodGet, "/api/clusters/inconnu/audit", "", "portail", "")
	if rec.Code != http.StatusNotFound {
		t.Errorf("GET cluster inconnu : statut %d, attendu 404", rec.Code)
	}
	rec = env.do(http.MethodPost, path, "", "superadmin", "")
	if rec.Code != http.StatusServiceUnavailable {
		t.Errorf("agent non connecté : statut %d, attendu 503", rec.Code)
	}
}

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
		t.Fatalf("clé publique : %v", err)
	}
	pub := ed25519.PublicKey(pubBytes)

	conn, _, err := websocket.Dial(ctx, wsURL(srv), &websocket.DialOptions{
		HTTPHeader: http.Header{"Authorization": {"Bearer " + agentToken}},
	})
	if err != nil {
		t.Fatalf("connexion WebSocket : %v", err)
	}
	defer conn.CloseNow()

	// Un message de vie prouve que la liaison est installée avant de demander l'audit.
	hb := `{"type":"heartbeat","kubeVersion":"v1.31.0","agentVersion":"0.1.0","nodes":[{"name":"n1","ready":true}]}`
	if err := conn.Write(ctx, websocket.MessageText, []byte(hb)); err != nil {
		t.Fatalf("message de vie : %v", err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for !clusterConnected(t, env, "portail") {
		if time.Now().After(deadline) {
			t.Fatal("cluster jamais connecté")
		}
		time.Sleep(10 * time.Millisecond)
	}

	if rec := env.do(http.MethodGet, path, "", "portail", ""); rec.Code != http.StatusNotFound {
		t.Fatalf("GET avant audit : statut %d, attendu 404", rec.Code)
	}
	rec := doAuditRequest(env, http.MethodPost, path, "", "superadmin", "alice")
	if rec.Code != http.StatusAccepted {
		t.Fatalf("POST audit : statut %d, corps %s", rec.Code, rec.Body.String())
	}
	accepted := decodeBody(t, rec)
	instructionID, _ := accepted["instructionId"].(string)
	if instructionID == "" || accepted["expiresAt"] == "" {
		t.Fatalf("réponse 202 incomplète : %v", accepted)
	}

	readCtx, readCancel := context.WithTimeout(ctx, 2*time.Second)
	_, data, err := conn.Read(readCtx)
	readCancel()
	if err != nil {
		t.Fatalf("lecture de l'instruction : %v", err)
	}
	var ins audit.Instruction
	if err := json.Unmarshal(data, &ins); err != nil {
		t.Fatalf("instruction illisible : %v", err)
	}
	if ins.ID != instructionID || ins.Type != audit.InstructionType || ins.Action != audit.ActionInventory {
		t.Fatalf("instruction inattendue : %+v", ins)
	}
	if err := audit.VerifyInstruction(pub, ins, fixed); err != nil {
		t.Fatalf("signature de l'instruction : %v", err)
	}

	// Activité : un événement console/cluster horodaté, avec cluster, action et auteur.
	recent := bus.Recent(10)
	foundEvent := false
	for _, e := range recent {
		if e.Kind == events.KindCluster && e.Source == events.SourceConsole && e.Subject == "lab-1" &&
			strings.Contains(e.Message, "inventory") && strings.Contains(e.Message, "lab-1") &&
			strings.Contains(e.Message, "alice") {
			foundEvent = true
			if !e.Time.Equal(fixed) || e.Severity != events.SeverityInfo {
				t.Errorf("événement d'instruction mal daté ou gradé : %+v", e)
			}
		}
	}
	if !foundEvent {
		t.Fatalf("aucun événement d'instruction dans Activité : %+v", recent)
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
		t.Fatalf("inventaire : %v", err)
	}
	reply, err := json.Marshal(map[string]any{
		"type":      audit.InventoryType,
		"nonce":     ins.Nonce,
		"inventory": json.RawMessage(rawInv),
	})
	if err != nil {
		t.Fatalf("réponse : %v", err)
	}
	if err := conn.Write(ctx, websocket.MessageText, reply); err != nil {
		t.Fatalf("envoi de l'inventaire : %v", err)
	}

	var report audit.Report
	deadline = time.Now().Add(3 * time.Second)
	for {
		rec = env.do(http.MethodGet, path, "", "portail", "")
		if rec.Code == http.StatusOK {
			if err := json.Unmarshal(rec.Body.Bytes(), &report); err != nil {
				t.Fatalf("rapport illisible : %v", err)
			}
			break
		}
		if rec.Code != http.StatusNotFound {
			t.Fatalf("GET audit : statut %d, corps %s", rec.Code, rec.Body.String())
		}
		if time.Now().After(deadline) {
			t.Fatal("rapport d'audit jamais disponible")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if report.ClusterID != clusterID || !report.GeneratedAt.Equal(fixed) || len(report.Checks) != 4 {
		t.Fatalf("rapport inattendu : %+v", report)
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
			t.Errorf("contrôle %q : %+v, attendu une anomalie", want, c)
		}
		if len(c.Findings) == 1 && (c.Findings[0].Namespace != "default" || c.Findings[0].Message == "") {
			t.Errorf("constat incomplet pour %q : %+v", want, c.Findings[0])
		}
	}

	// Rejouer la réponse avec le même nonce ferme la liaison et ne modifie pas le rapport.
	if err := conn.Write(ctx, websocket.MessageText, reply); err == nil {
		replayCtx, replayCancel := context.WithTimeout(ctx, 2*time.Second)
		if _, _, err := conn.Read(replayCtx); err == nil {
			t.Fatal("liaison restée ouverte après un nonce rejoué")
		}
		replayCancel()
	}
	if rec := env.do(http.MethodGet, path, "", "portail", ""); rec.Code != http.StatusOK {
		t.Fatalf("rapport perdu après rejeu : statut %d", rec.Code)
	}
}
