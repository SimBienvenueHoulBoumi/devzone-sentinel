package api

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/clusters"
)

const testPlatformURL = "https://devzone.internal"

// clusterEnv regroupe un handler branché sur un registre réel adossé à une ConfigMap de test.
type clusterEnv struct {
	h    *Handler
	reg  *clusters.Registry
	kube *fake.Clientset
}

// newClusterEnv crée le handler avec le registre des clusters ; l'horloge est celle du système, les journaux sont muets.
func newClusterEnv(t *testing.T) *clusterEnv {
	t.Helper()
	return newClusterEnvLog(t, slog.New(slog.NewTextHandler(io.Discard, nil)))
}

// newClusterEnvLog est newClusterEnv avec un journal donné, pour capturer les traces du registre.
func newClusterEnvLog(t *testing.T, log *slog.Logger) *clusterEnv {
	t.Helper()
	kube := fake.NewSimpleClientset(&corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: clusters.DefaultConfigMapName, Namespace: "devzone"},
	})
	store := clusters.NewStore(kube, "devzone", "", log)
	reg := clusters.NewRegistry(store, nil, log, nil)
	h := NewHandler(nil, nil, nil, "X-Auth-Request-Groups").WithClusters(reg, testPlatformURL)
	return &clusterEnv{h: h, reg: reg, kube: kube}
}

// do envoie une requête avec le rôle donné dans l'en-tête des groupes ; role vide, aucun groupe.
func (e *clusterEnv) do(method, path, body, role, bearer string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if role != "" {
		req.Header.Set("X-Auth-Request-Groups", role)
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	return rec
}

// createRegistration crée un enregistrement en superadmin et renvoie son jeton.
func (e *clusterEnv) createRegistration(t *testing.T, name string) string {
	t.Helper()
	rec := e.do(http.MethodPost, "/api/clusters/registrations", `{"name":"`+name+`","environment":"dev"}`, "superadmin", "")
	if rec.Code != http.StatusCreated {
		t.Fatalf("create registration: status %d, body %s", rec.Code, rec.Body.String())
	}
	return decodeBody(t, rec)["token"].(string)
}

// exchange échange un jeton d'enregistrement et renvoie le jeton d'agent.
func (e *clusterEnv) exchange(t *testing.T, token string) string {
	t.Helper()
	rec := e.do(http.MethodPost, "/api/agents/register", `{"token":"`+token+`","kubeVersion":"v1.31.0","nodes":[]}`, "", "")
	if rec.Code != http.StatusCreated {
		t.Fatalf("exchange: status %d, body %s", rec.Code, rec.Body.String())
	}
	return decodeBody(t, rec)["agentToken"].(string)
}

func TestRegistrationRequiresSuperadmin(t *testing.T) {
	env := newClusterEnv(t)
	for _, role := range []string{"", "portal"} {
		rec := env.do(http.MethodPost, "/api/clusters/registrations", `{"name":"lab-1","environment":"dev"}`, role, "")
		if rec.Code != http.StatusForbidden {
			t.Errorf("role %q: status %d, want 403", role, rec.Code)
		}
	}
	rec := env.do(http.MethodGet, "/api/setup", "", "", "")
	if rec.Code != http.StatusForbidden {
		t.Errorf("GET /api/setup without role: status %d, want 403", rec.Code)
	}
	rec = env.do(http.MethodGet, "/api/clusters", "", "", "")
	if rec.Code != http.StatusForbidden {
		t.Errorf("GET /api/clusters without role: status %d, want 403", rec.Code)
	}
}

func TestRegistrationReturnsTokenOnceAndCommand(t *testing.T) {
	env := newClusterEnv(t)
	rec := env.do(http.MethodPost, "/api/clusters/registrations", `{"name":"lab-1","environment":"dev"}`, "superadmin", "")
	if rec.Code != http.StatusCreated {
		t.Fatalf("statut %d, corps %s", rec.Code, rec.Body.String())
	}
	out := decodeBody(t, rec)
	token, _ := out["token"].(string)
	if token == "" || out["registrationId"] == "" || out["expiresAt"] == "" {
		t.Fatalf("incomplete answer: %v", out)
	}
	want := "devzonectl agent install --platform " + testPlatformURL + " --token " + token + " --allow-bootstrap"
	if out["command"] != want {
		t.Fatalf("command %q, want %q", out["command"], want)
	}
	// Le jeton n'est ni dans la ConfigMap, ni dans les listes suivantes.
	cm, _ := env.kube.CoreV1().ConfigMaps("devzone").Get(context.Background(), clusters.DefaultConfigMapName, metav1.GetOptions{})
	for _, v := range cm.Data {
		if strings.Contains(v, token) {
			t.Fatal("the plain token is in the ConfigMap")
		}
	}
	list := env.do(http.MethodGet, "/api/clusters", "", "superadmin", "")
	if strings.Contains(list.Body.String(), token) {
		t.Fatal("the token appears in GET /api/clusters")
	}
}

func TestRegistrationUnavailableWithoutPlatform(t *testing.T) {
	env := newClusterEnv(t)
	env.h.WithClusters(env.reg, "")
	rec := env.do(http.MethodPost, "/api/clusters/registrations", `{"name":"lab-1","environment":"dev"}`, "superadmin", "")
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status %d, want 503", rec.Code)
	}
}

func TestRegistrationRejectsBadBody(t *testing.T) {
	env := newClusterEnv(t)
	rec := env.do(http.MethodPost, "/api/clusters/registrations", `{"name":"Lab 1","environment":"staging"}`, "superadmin", "")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status %d, want 400", rec.Code)
	}
}

func TestAgentRegisterSingleUseThenUnauthorized(t *testing.T) {
	env := newClusterEnv(t)
	token := env.createRegistration(t, "lab-1")
	agentToken := env.exchange(t, token)
	if agentToken == "" {
		t.Fatal("empty agent token")
	}
	rec := env.do(http.MethodPost, "/api/agents/register", `{"token":"`+token+`"}`, "", "")
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("second use: status %d, want 401", rec.Code)
	}
	if got := rec.Body.String(); strings.TrimSpace(got) != `{"error":"unauthorized"}` {
		t.Fatalf("401 body too verbose: %s", got)
	}
}

func TestSetupReflectsConnectedCluster(t *testing.T) {
	env := newClusterEnv(t)
	if clusterConnected(t, env, "portal") {
		t.Fatal("clusterConnected true without any cluster")
	}
	token := env.createRegistration(t, "lab-1")
	agentToken := env.exchange(t, token)
	if clusterConnected(t, env, "superadmin") {
		t.Fatal("clusterConnected true before any heartbeat")
	}
	cl, err := env.reg.Authenticate(context.Background(), agentToken)
	if err != nil {
		t.Fatalf("authentification: %v", err)
	}
	if err := env.reg.Heartbeat(cl, clusters.AgentInfo{}); err != nil {
		t.Fatalf("heartbeat: %v", err)
	}
	if !clusterConnected(t, env, "portal") {
		t.Fatal("clusterConnected false after a heartbeat")
	}
}

// clusterConnected lit GET /api/setup pour le rôle donné.
func clusterConnected(t *testing.T, env *clusterEnv, role string) bool {
	t.Helper()
	rec := env.do(http.MethodGet, "/api/setup", "", role, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/setup: statut %d", rec.Code)
	}
	v, ok := decodeBody(t, rec)["clusterConnected"].(bool)
	if !ok {
		t.Fatalf("clusterConnected missing: %s", rec.Body.String())
	}
	return v
}

func TestClustersListsRegisteredForPortal(t *testing.T) {
	env := newClusterEnv(t)
	token := env.createRegistration(t, "lab-1")
	env.exchange(t, token)

	rec := env.do(http.MethodGet, "/api/clusters", "", "portal", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("portal: status %d", rec.Code)
	}
	var out []map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || len(out) != 1 {
		t.Fatalf("liste inattendue: %s (%v)", rec.Body.String(), err)
	}
	if out[0]["name"] != "lab-1" || out[0]["status"] != clusters.StatusPending {
		t.Fatalf("unexpected entry: %v", out[0])
	}
	if _, present := out[0]["agentToken"]; present || strings.Contains(rec.Body.String(), "tokenHash") {
		t.Fatal("the list exposes a token or a digest")
	}
}

func TestAgentRegisterRateLimited(t *testing.T) {
	env := newClusterEnv(t)
	// Horloge figée : aucune recharge du seau pendant le test.
	fixed := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	env.h.agentLimit = newIPLimiter(agentRatePerMinute, time.Minute, func() time.Time { return fixed })
	for i := 0; i < agentRatePerMinute; i++ {
		rec := env.do(http.MethodPost, "/api/agents/register", `{"token":"unknown"}`, "", "")
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("request %d: status %d, want 401", i+1, rec.Code)
		}
	}
	rec := env.do(http.MethodPost, "/api/agents/register", `{"token":"unknown"}`, "", "")
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("31st request: status %d, want 429", rec.Code)
	}
}

func TestAgentConnectWebSocketHeartbeat(t *testing.T) {
	env := newClusterEnv(t)
	srv := httptest.NewServer(env.h)
	defer srv.Close()
	token := env.createRegistration(t, "lab-1")
	agentToken := env.exchange(t, token)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// Un jeton inconnu est refusé au handshake, sans détail.
	if _, resp, err := websocket.Dial(ctx, wsURL(srv), &websocket.DialOptions{
		HTTPHeader: http.Header{"Authorization": {"Bearer unknown"}},
	}); err == nil || resp == nil || resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unknown token: error %v, answer %v", err, resp)
	}

	conn, _, err := websocket.Dial(ctx, wsURL(srv), &websocket.DialOptions{
		HTTPHeader: http.Header{"Authorization": {"Bearer " + agentToken}},
	})
	if err != nil {
		t.Fatalf("connexion WebSocket: %v", err)
	}
	defer conn.CloseNow()
	msg := `{"type":"heartbeat","kubeVersion":"v1.31.0","agentVersion":"0.1.0","nodes":[{"name":"n1","ready":true}]}`
	if err := conn.Write(ctx, websocket.MessageText, []byte(msg)); err != nil {
		t.Fatalf("send heartbeat: %v", err)
	}

	// Le message est traité de façon asynchrone : on attend que le cluster passe à « connecté ».
	deadline := time.Now().Add(3 * time.Second)
	for {
		if clusterConnected(t, env, "portal") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("cluster never connected after the heartbeat")
		}
		time.Sleep(10 * time.Millisecond)
	}
	conn.Close(websocket.StatusNormalClosure, "")
}

func TestAgentConnectRejectsBadMessageType(t *testing.T) {
	env := newClusterEnv(t)
	srv := httptest.NewServer(env.h)
	defer srv.Close()
	token := env.createRegistration(t, "lab-1")
	agentToken := env.exchange(t, token)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, wsURL(srv), &websocket.DialOptions{
		HTTPHeader: http.Header{"Authorization": {"Bearer " + agentToken}},
	})
	if err != nil {
		t.Fatalf("connexion WebSocket: %v", err)
	}
	defer conn.CloseNow()
	if err := conn.Write(ctx, websocket.MessageText, []byte(`{"type":"autre"}`)); err != nil {
		t.Fatalf("envoi: %v", err)
	}
	// La liaison est fermée par le serveur : une lecture doit échouer.
	if _, _, err := conn.Read(ctx); err == nil {
		t.Fatal("link open after an unknown message")
	}
	if clusterConnected(t, env, "portal") {
		t.Fatal("cluster connected after an invalid message")
	}
}

// TestTokensAbsentFromAPILogs rejoue le parcours complet et vérifie qu'aucun jeton n'atteint le journal par défaut.
func TestTokensAbsentFromAPILogs(t *testing.T) {
	buf := &syncWriter{}
	prev := slog.Default()
	logger := slog.New(slog.NewTextHandler(buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	slog.SetDefault(logger)
	defer slog.SetDefault(prev)

	env := newClusterEnvLog(t, logger)
	token := env.createRegistration(t, "lab-1")
	agentToken := env.exchange(t, token)
	env.do(http.MethodPost, "/api/agents/register", `{"token":"`+token+`"}`, "", "") // second usage : refusé, sans détail
	env.do(http.MethodPost, "/api/agents/register", `{"token":"`+agentToken+`"}`, "", "")

	logs := buf.String()
	// Garde-fou : la capture doit avoir reçu les traces du parcours, sinon le test ne prouve rien.
	if !strings.Contains(logs, "agent registered") {
		t.Fatalf("no log captured, the test would be empty:\n%s", logs)
	}
	if strings.Contains(logs, token) || strings.Contains(logs, agentToken) {
		t.Fatalf("a token appears in the log:\n%s", logs)
	}
}

// syncWriter est un tampon de journal sûr entre goroutines.
type syncWriter struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncWriter) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncWriter) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// wsURL transforme l'URL du serveur de test en URL WebSocket de /api/agents/connect.
func wsURL(srv *httptest.Server) string {
	return "ws" + strings.TrimPrefix(srv.URL, "http") + "/api/agents/connect"
}

func TestSetupLocalClusterConnectedWithoutRegistry(t *testing.T) {
	h := NewHandler(nil, nil, nil, "X-Auth-Request-Groups").WithLocalCluster()
	env := &clusterEnv{h: h}
	for _, role := range []string{"portal", "superadmin"} {
		if !clusterConnected(t, env, role) {
			t.Errorf("role %q: clusterConnected false, want true for a local run", role)
		}
	}
	if rec := env.do(http.MethodGet, "/api/setup", "", "", ""); rec.Code != http.StatusForbidden {
		t.Errorf("GET /api/setup without role: status %d, want 403", rec.Code)
	}
}

func TestSetupWithoutLocalClusterStillUsesRegistry(t *testing.T) {
	env := newClusterEnv(t)
	if clusterConnected(t, env, "portal") {
		t.Error("clusterConnected true with an empty registry, want false")
	}
}

func TestRegistrationCommandCarriesTheConfigRepo(t *testing.T) {
	env := newClusterEnv(t)
	body := `{"name":"mac","environment":"dev","configRepo":{"url":"git@github.com:team/config.git","branch":"main","path":"envs/dev"}}`
	rec := env.do(http.MethodPost, "/api/clusters/registrations", body, "superadmin", "")
	if rec.Code != http.StatusCreated {
		t.Fatalf("status %d, body %s", rec.Code, rec.Body.String())
	}
	out := decodeBody(t, rec)
	token, _ := out["token"].(string)
	want := "devzonectl agent install --platform " + testPlatformURL + " --token " + token +
		" --allow-bootstrap --config-repo git@github.com:team/config.git --config-branch main --config-path envs/dev"
	if out["command"] != want {
		t.Fatalf("command %q, want %q", out["command"], want)
	}
}

func TestRegistrationRefusesAnInvalidConfigRepo(t *testing.T) {
	env := newClusterEnv(t)
	for _, repo := range []string{
		`{"url":"http://github.com/team/config.git"}`,
		`{"url":"https://github.com/team/config.git;rm -rf /"}`,
		`{"url":"https://github.com"}`,
		`{"url":"https://github.com/a/b","branch":"a..b"}`,
		`{"url":"https://github.com/a/b","path":"../x"}`,
		`{"url":"https://github.com/a/b","path":"/etc"}`,
		`{"url":""}`,
	} {
		body := `{"name":"mac","environment":"dev","configRepo":` + repo + `}`
		rec := env.do(http.MethodPost, "/api/clusters/registrations", body, "superadmin", "")
		if rec.Code != http.StatusBadRequest {
			t.Errorf("repo %s: status %d, want 400", repo, rec.Code)
		}
	}
	cm, _ := env.kube.CoreV1().ConfigMaps("devzone").Get(context.Background(), clusters.DefaultConfigMapName, metav1.GetOptions{})
	if cm != nil && strings.Contains(cm.Data["registrations"], "mac") {
		t.Errorf("a registration was created for an invalid repository: %q", cm.Data["registrations"])
	}
}

func TestSetupBaseReadyOnceTheBaseIsInstalled(t *testing.T) {
	env := newClusterEnv(t)
	agentToken := env.exchange(t, env.createRegistration(t, "lab-1"))
	cl, err := env.reg.Authenticate(context.Background(), agentToken)
	if err != nil {
		t.Fatalf("authenticate: %v", err)
	}
	ready := func() bool {
		rec := env.do(http.MethodGet, "/api/setup", "", "superadmin", "")
		v, _ := decodeBody(t, rec)["baseReady"].(bool)
		return v
	}
	steps := []struct {
		base *clusters.Base
		want bool
	}{
		{nil, false},
		{&clusters.Base{Allowed: true}, false},
		{&clusters.Base{Allowed: true, Phase: "installing", Modules: []clusters.ModuleStatus{{Name: "nexus"}}}, false},
		{&clusters.Base{Allowed: true, Phase: "done", Modules: []clusters.ModuleStatus{{Name: "nexus", Sync: "Synced", Health: "Progressing"}}}, false},
		{&clusters.Base{Allowed: true, Phase: "done", Modules: []clusters.ModuleStatus{
			{Name: "nexus", Sync: "Synced", Health: "Healthy"}, {Name: "traefik", Sync: "External", Health: "Healthy"}}}, true},
		// Once installed, a service that restarts or fails shows in the console.
		{&clusters.Base{Allowed: true, Phase: "done", Modules: []clusters.ModuleStatus{{Name: "nexus", Sync: "Synced", Health: "Progressing"}}}, true},
		{&clusters.Base{Allowed: true, Phase: "failed", Modules: []clusters.ModuleStatus{{Name: "nexus", Sync: "Synced", Health: "Healthy"}}}, true},
	}
	for i, s := range steps {
		if err := env.reg.Heartbeat(cl, clusters.AgentInfo{Base: s.base}); err != nil {
			t.Fatalf("heartbeat %d: %v", i, err)
		}
		if got := ready(); got != s.want {
			t.Errorf("step %d: baseReady %v, want %v", i, got, s.want)
		}
	}
	// Another console, started again, and an agent that has not called back yet.
	again := clusters.NewRegistry(clusters.NewStore(env.kube, "devzone", "", nil), nil, nil, nil)
	connected, err1 := again.Connected(context.Background())
	installed, err2 := again.BaseReady(context.Background())
	if !connected || !installed || err1 != nil || err2 != nil {
		t.Errorf("after a restart: connected %v, ready %v (%v, %v)", connected, installed, err1, err2)
	}
}

func TestRegistrationCommandCarriesTheRepositoryAccess(t *testing.T) {
	env := newClusterEnv(t)
	cases := map[string]string{
		`{"url":"https://github.com/team/config.git","path":"apps","appNamespaces":["devzone-argocd"],"access":"token","credentialFile":"~/.devzone/config-repo-token"}`: " --config-repo https://github.com/team/config.git --config-path apps --config-app-namespaces devzone-argocd --config-repo-token-file ~/.devzone/config-repo-token",
		`{"url":"https://github.com/team/config.git","access":"token","credentialFile":"~/t","credsPrefix":"https://github.com/team/"}`:                                  " --config-repo https://github.com/team/config.git --config-repo-token-file ~/t --config-repo-creds-prefix https://github.com/team/",
		`{"url":"git@github.com:team/config.git","access":"ssh","credentialFile":"~/.ssh/id_ed25519"}`:                                                                   " --config-repo git@github.com:team/config.git --config-repo-ssh-key ~/.ssh/id_ed25519",
	}
	for repo, suffix := range cases {
		rec := env.do(http.MethodPost, "/api/clusters/registrations", `{"name":"mac","environment":"dev","configRepo":`+repo+`}`, "superadmin", "")
		if rec.Code != http.StatusCreated {
			t.Fatalf("%s: status %d", repo, rec.Code)
		}
		if cmd, _ := decodeBody(t, rec)["command"].(string); !strings.HasSuffix(cmd, " --allow-bootstrap"+suffix) {
			t.Errorf("command %q, want suffix %q", cmd, suffix)
		}
	}
}

func TestRegistrationRefusesAnInvalidRepositoryAccess(t *testing.T) {
	env := newClusterEnv(t)
	for _, repo := range []string{
		`{"url":"https://h/r.git","appNamespaces":["argocd"]}`,
		`{"url":"https://h/r.git","appNamespaces":["Bad_Name"]}`,
		`{"url":"https://h/r.git","appNamespaces":["a","a"]}`,
		`{"url":"https://h/r.git","access":"token"}`,
		`{"url":"https://h/r.git","access":"password","credentialFile":"f"}`,
		`{"url":"https://h/r.git","credentialFile":"f"}`,
		`{"url":"https://h/r.git","access":"ssh","credentialFile":"~/k;rm -rf"}`,
		`{"url":"https://h/r.git","access":"ssh","credentialFile":"../../k"}`,
		`{"url":"https://github.com/team/config.git","credsPrefix":"https://github.com/team/"}`,
		`{"url":"https://github.com/team/config.git","access":"token","credentialFile":"f","credsPrefix":"https://github.com/"}`,
		`{"url":"https://github.com/team/config.git","access":"token","credentialFile":"f","credsPrefix":"https://github.com/other/"}`,
	} {
		rec := env.do(http.MethodPost, "/api/clusters/registrations", `{"name":"mac","environment":"dev","configRepo":`+repo+`}`, "superadmin", "")
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%s: status %d, want 400", repo, rec.Code)
		}
	}
}

func TestClustersLocalRunWithoutRegistryListsTheCurrentCluster(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	// Sans ConfigMap du registre, le registre répond ErrUnavailable, comme un lancement local sans CLUSTERS_CONFIGMAP.
	reg := clusters.NewRegistry(clusters.NewStore(fake.NewSimpleClientset(), "devzone", "", log), nil, log, nil)
	h := NewHandler(nil, nil, nil, "X-Auth-Request-Groups").
		WithDeploy(DeployDeps{Cluster: fakeDeployCluster{}}).
		WithClusters(reg, testPlatformURL)
	env := &clusterEnv{h: h, reg: reg}
	if rec := env.do(http.MethodGet, "/api/clusters", "", "superadmin", ""); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("in cluster without registry: status %d, want 503", rec.Code)
	}
	h.WithLocalCluster()
	rec := env.do(http.MethodGet, "/api/clusters", "", "superadmin", "")
	var list []map[string]any
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &list) != nil || len(list) != 1 {
		t.Fatalf("local run: status %d, body %s", rec.Code, rec.Body)
	}
}
