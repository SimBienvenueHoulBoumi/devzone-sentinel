package clusters

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/events"
)

const (
	testNS        = "devzone"
	testConfigMap = "sentinel-clusters"
)

// fakeClock est une horloge de test, avancée à la main.
type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

// recBus enregistre les événements publiés.
type recBus struct {
	mu     sync.Mutex
	events []events.Event
}

func (b *recBus) Publish(e events.Event) events.Event {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.events = append(b.events, e)
	return e
}

func (b *recBus) messages() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]string, 0, len(b.events))
	for _, e := range b.events {
		out = append(out, e.Message)
	}
	return out
}

// syncBuf est un tampon de journal sûr entre goroutines.
type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuf) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// testEnv regroupe un registre de test, son horloge, son bus, son client et son journal.
type testEnv struct {
	reg   *Registry
	clock *fakeClock
	bus   *recBus
	kube  *fake.Clientset
	logs  *syncBuf
}

// newTestEnv crée un registre branché sur une ConfigMap vide mais existante, comme la pose Ansible.
func newTestEnv(t *testing.T) *testEnv {
	t.Helper()
	kube := fake.NewSimpleClientset(&corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: testConfigMap, Namespace: testNS},
	})
	logs := &syncBuf{}
	log := slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	clock := &fakeClock{t: time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)}
	bus := &recBus{}
	store := NewStore(kube, testNS, testConfigMap, log)
	return &testEnv{reg: NewRegistry(store, bus, log, clock.now), clock: clock, bus: bus, kube: kube, logs: logs}
}

// configMapData relit la ConfigMap telle qu'elle est stockée.
func (e *testEnv) configMapData(t *testing.T) string {
	t.Helper()
	cm, err := e.kube.CoreV1().ConfigMaps(testNS).Get(context.Background(), testConfigMap, metav1.GetOptions{})
	if err != nil {
		t.Fatalf("lecture de la ConfigMap : %v", err)
	}
	var b strings.Builder
	for k, v := range cm.Data {
		b.WriteString(k + "=" + v + "\n")
	}
	return b.String()
}

// register crée un enregistrement et l'échange, et renvoie l'identifiant du cluster et son jeton d'agent.
func (e *testEnv) register(t *testing.T, name string) (Created, string, string) {
	t.Helper()
	created, err := e.reg.CreateRegistration(context.Background(), "tester", name, "dev")
	if err != nil {
		t.Fatalf("création d'enregistrement : %v", err)
	}
	clusterID, agentToken, err := e.reg.Exchange(context.Background(), created.Token, AgentInfo{KubeVersion: "v1.31.0"})
	if err != nil {
		t.Fatalf("échange : %v", err)
	}
	return created, clusterID, agentToken
}

func TestCreateRegistrationStoresOnlyHash(t *testing.T) {
	env := newTestEnv(t)
	created, err := env.reg.CreateRegistration(context.Background(), "alice", "lab-1", "dev")
	if err != nil {
		t.Fatalf("création : %v", err)
	}
	if created.Token == "" || len(created.Token) != 43 {
		t.Fatalf("jeton inattendu : longueur %d (attendu 43 caractères base64url pour 32 octets)", len(created.Token))
	}
	data := env.configMapData(t)
	if strings.Contains(data, created.Token) {
		t.Fatal("le jeton en clair est présent dans la ConfigMap")
	}
	if !strings.Contains(data, hashToken(created.Token)) {
		t.Fatal("l'empreinte SHA-256 du jeton est absente de la ConfigMap")
	}
	if strings.Contains(env.logs.String(), created.Token) {
		t.Fatal("le jeton apparaît dans le journal")
	}
	for _, msg := range env.bus.messages() {
		if strings.Contains(msg, created.Token) {
			t.Fatal("le jeton apparaît dans un événement")
		}
	}
	if len(env.bus.events) != 1 || env.bus.events[0].Kind != events.KindCluster || env.bus.events[0].Source != events.SourceConsole {
		t.Fatalf("événement de création inattendu : %+v", env.bus.events)
	}
}

func TestCreateRegistrationRejectsInvalidInput(t *testing.T) {
	env := newTestEnv(t)
	cases := []struct{ name, environment string }{
		{"", "dev"},
		{"Lab 1", "dev"},
		{"lab-1", "staging"},
		{strings.Repeat("a", 64), "prod"},
	}
	for _, c := range cases {
		if _, err := env.reg.CreateRegistration(context.Background(), "alice", c.name, c.environment); !errors.Is(err, ErrInvalid) {
			t.Errorf("(%q, %q) : erreur %v, attendu ErrInvalid", c.name, c.environment, err)
		}
	}
}

func TestExchangeIsSingleUse(t *testing.T) {
	env := newTestEnv(t)
	created, err := env.reg.CreateRegistration(context.Background(), "alice", "lab-1", "dev")
	if err != nil {
		t.Fatalf("création : %v", err)
	}
	clusterID, agentToken, err := env.reg.Exchange(context.Background(), created.Token, AgentInfo{})
	if err != nil || clusterID == "" || agentToken == "" {
		t.Fatalf("premier échange : id=%q jeton vide=%v err=%v", clusterID, agentToken == "", err)
	}
	if _, _, err := env.reg.Exchange(context.Background(), created.Token, AgentInfo{}); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("second échange : erreur %v, attendu ErrUnauthorized", err)
	}
	if strings.Contains(env.configMapData(t), agentToken) {
		t.Fatal("le jeton d'agent en clair est présent dans la ConfigMap")
	}
}

func TestExchangeConcurrentOnlyOneWins(t *testing.T) {
	env := newTestEnv(t)
	created, err := env.reg.CreateRegistration(context.Background(), "alice", "lab-1", "dev")
	if err != nil {
		t.Fatalf("création : %v", err)
	}
	const n = 8
	var wg sync.WaitGroup
	results := make(chan error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _, err := env.reg.Exchange(context.Background(), created.Token, AgentInfo{})
			results <- err
		}()
	}
	wg.Wait()
	close(results)
	ok := 0
	for err := range results {
		if err == nil {
			ok++
		} else if !errors.Is(err, ErrUnauthorized) {
			t.Errorf("erreur inattendue : %v", err)
		}
	}
	if ok != 1 {
		t.Fatalf("%d échanges réussis, attendu exactement 1", ok)
	}
}

func TestExchangeExpired(t *testing.T) {
	env := newTestEnv(t)
	created, err := env.reg.CreateRegistration(context.Background(), "alice", "lab-1", "dev")
	if err != nil {
		t.Fatalf("création : %v", err)
	}
	env.clock.advance(RegistrationTTL + time.Second)
	if _, _, err := env.reg.Exchange(context.Background(), created.Token, AgentInfo{}); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("échange après expiration : erreur %v, attendu ErrUnauthorized", err)
	}
}

func TestExchangeUnknownToken(t *testing.T) {
	env := newTestEnv(t)
	if _, _, err := env.reg.Exchange(context.Background(), "", AgentInfo{}); !errors.Is(err, ErrUnauthorized) {
		t.Errorf("jeton vide : erreur %v", err)
	}
	if _, _, err := env.reg.Exchange(context.Background(), "inconnu", AgentInfo{}); !errors.Is(err, ErrUnauthorized) {
		t.Errorf("jeton inconnu : erreur %v", err)
	}
}

func TestAuthenticateAgent(t *testing.T) {
	env := newTestEnv(t)
	_, clusterID, agentToken := env.register(t, "lab-1")
	cl, err := env.reg.Authenticate(context.Background(), agentToken)
	if err != nil || cl.ID != clusterID || cl.Name != "lab-1" {
		t.Fatalf("authentification : %+v, %v", cl, err)
	}
	if _, err := env.reg.Authenticate(context.Background(), "mauvais"); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("jeton inconnu : erreur %v, attendu ErrUnauthorized", err)
	}
}

func TestHeartbeatConnectedThenUnreachable(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()
	_, _, _ = env.register(t, "lab-1")
	cl := mustAuthenticate(t, env)

	if err := env.reg.Heartbeat(cl, AgentInfo{KubeVersion: "v1.31.0", Nodes: []NodeStatus{{Name: "n1", Ready: true}}}); err != nil {
		t.Fatalf("message de vie : %v", err)
	}
	views := mustList(t, env)
	if views[0].Status != StatusConnected || views[0].LastSeen == nil {
		t.Fatalf("après un message de vie : %+v, attendu connecté", views[0])
	}

	// À 44 s, le cluster est encore connecté ; à 45 s, il est injoignable.
	env.clock.advance(OfflineAfter - time.Second)
	env.reg.Sweep()
	if s := mustList(t, env)[0].Status; s != StatusConnected {
		t.Fatalf("à 44 s : %s, attendu connecté", s)
	}
	env.clock.advance(time.Second)
	env.reg.Sweep()
	if s := mustList(t, env)[0].Status; s != StatusUnreachable {
		t.Fatalf("à 45 s : %s, attendu injoignable", s)
	}
	if !containsMessage(env.bus.messages(), "injoignable") {
		t.Fatalf("aucun événement d'injoignabilité : %v", env.bus.messages())
	}

	// Un nouveau message de vie rétablit l'état connecté, et un nouvel événement est publié.
	if err := env.reg.Heartbeat(cl, AgentInfo{}); err != nil {
		t.Fatalf("message de vie : %v", err)
	}
	if s := mustList(t, env)[0].Status; s != StatusConnected {
		t.Fatalf("après reprise : %s, attendu connecté", s)
	}
	if ok, err := env.reg.Connected(ctx); err != nil || !ok {
		t.Fatalf("Connected : %v, %v ; attendu vrai", ok, err)
	}
}

func TestSweepPublishesOnlyOnTransition(t *testing.T) {
	env := newTestEnv(t)
	_, _, _ = env.register(t, "lab-1")
	cl := mustAuthenticate(t, env)
	if err := env.reg.Heartbeat(cl, AgentInfo{}); err != nil {
		t.Fatalf("message de vie : %v", err)
	}
	env.clock.advance(OfflineAfter)
	env.reg.Sweep()
	env.reg.Sweep()
	env.reg.Sweep()
	count := 0
	for _, m := range env.bus.messages() {
		if strings.Contains(m, "injoignable") {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("%d événements d'injoignabilité, attendu 1", count)
	}
}

func TestPendingUntilFirstHeartbeat(t *testing.T) {
	env := newTestEnv(t)
	_, _, _ = env.register(t, "lab-1")
	views := mustList(t, env)
	if len(views) != 1 || views[0].Status != StatusPending || views[0].LastSeen != nil {
		t.Fatalf("avant tout message de vie : %+v, attendu pending", views)
	}
	if ok, _ := env.reg.Connected(context.Background()); ok {
		t.Fatal("Connected vrai sans message de vie")
	}
}

func TestListHasNoTokens(t *testing.T) {
	env := newTestEnv(t)
	created, _, agentToken := env.register(t, "lab-1")
	views := mustList(t, env)
	var b strings.Builder
	for _, v := range views {
		b.WriteString(v.ID + v.Name + v.Status + v.KubeVersion)
	}
	if strings.Contains(b.String(), created.Token) || strings.Contains(b.String(), agentToken) {
		t.Fatal("un jeton apparaît dans la liste des clusters")
	}
}

func TestTokensAbsentFromLogs(t *testing.T) {
	env := newTestEnv(t)
	created, err := env.reg.CreateRegistration(context.Background(), "alice", "lab-1", "dev")
	if err != nil {
		t.Fatalf("création : %v", err)
	}
	_, agentToken, err := env.reg.Exchange(context.Background(), created.Token, AgentInfo{})
	if err != nil {
		t.Fatalf("échange : %v", err)
	}
	env.reg.Sweep()
	if strings.Contains(env.logs.String(), created.Token) || strings.Contains(env.logs.String(), agentToken) {
		t.Fatal("un jeton apparaît dans le journal")
	}
}

func TestValidateAgentInfoBounds(t *testing.T) {
	if err := ValidateAgentInfo(AgentInfo{Nodes: make([]NodeStatus, maxNodes+1)}); !errors.Is(err, ErrInvalid) {
		t.Errorf("trop de nœuds : %v", err)
	}
	if err := ValidateAgentInfo(AgentInfo{KubeVersion: strings.Repeat("v", maxFieldLen+1)}); !errors.Is(err, ErrInvalid) {
		t.Errorf("version trop longue : %v", err)
	}
	if err := ValidateAgentInfo(AgentInfo{Nodes: []NodeStatus{{Name: "n1", Ready: true}}}); err != nil {
		t.Errorf("valeurs correctes refusées : %v", err)
	}
}

func mustAuthenticate(t *testing.T, env *testEnv) Cluster {
	t.Helper()
	cls, err := env.kubeClusters(t)
	if err != nil || len(cls) != 1 {
		t.Fatalf("clusters lus : %v, %v", cls, err)
	}
	return cls[0]
}

func mustList(t *testing.T, env *testEnv) []View {
	t.Helper()
	views, err := env.reg.List(context.Background())
	if err != nil {
		t.Fatalf("liste : %v", err)
	}
	return views
}

// kubeClusters relit les clusters du registre directement depuis la ConfigMap.
func (e *testEnv) kubeClusters(t *testing.T) ([]Cluster, error) {
	t.Helper()
	_, st, err := e.reg.store.load(context.Background())
	return st.Clusters, err
}

func containsMessage(msgs []string, sub string) bool {
	for _, m := range msgs {
		if strings.Contains(m, sub) {
			return true
		}
	}
	return false
}
