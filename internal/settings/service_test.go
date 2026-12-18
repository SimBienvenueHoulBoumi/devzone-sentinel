package settings

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
	clienttesting "k8s.io/client-go/testing"

	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/deploy"
	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/events"
)

const (
	// testToken est un faux jeton : il doit être absent de toute réponse et de tout journal.
	testToken = "jeton-factice-de-test-aaaa"
	testNS    = "devzone"
)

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

// newJournal renvoie un journal qui écrit dans buf, au niveau debug pour tout capturer.
func newJournal(buf *syncBuf) *slog.Logger {
	return slog.New(slog.NewTextHandler(buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
}

// recBus enregistre les événements publiés.
type recBus struct {
	mu     sync.Mutex
	events []events.Event
}

func (r *recBus) Publish(e events.Event) events.Event {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, e)
	return e
}

func (r *recBus) all() []events.Event {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]events.Event(nil), r.events...)
}

// fakeGit remplace le client GitLab : résultat de la branche et de l'expiration réglables.
type fakeGit struct {
	probeErr error
	expiry   *time.Time
}

func (f *fakeGit) ProbeBranch(context.Context) error { return f.probeErr }

func (f *fakeGit) TokenExpiry(context.Context) (*time.Time, error) {
	if f.expiry == nil {
		return nil, errors.New("pas d'expiration")
	}
	return f.expiry, nil
}

// initialSettings correspond aux valeurs de la ConfigMap de test.
func initialSettings() Settings {
	return Settings{
		GitOps:   GitOps{URL: "https://gitlab.devzone.internal", Project: "plateforme/deploiements", Branch: "main"},
		Registry: Registry{URL: "https://harbor.devzone.internal", Project: "apps"},
		Repair:   Repair{Mode: ModeDryRun},
	}
}

// testConfigMap renvoie la ConfigMap de réglages, avec les valeurs de initialSettings.
func testConfigMap() *corev1.ConfigMap {
	return &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: ConfigMapName, Namespace: testNS},
		Data: map[string]string{
			KeyGitOpsURL:     "https://gitlab.devzone.internal",
			KeyGitOpsProject: "plateforme/deploiements",
			KeyGitOpsBranch:  "main",
			KeyRegistryURL:   "https://harbor.devzone.internal",
			KeyRegistryProj:  "apps",
			KeyRepairMode:    ModeDryRun,
		},
	}
}

// testSecret renvoie le Secret de jetons, vide comme le crée Ansible.
func testSecret() *corev1.Secret {
	return &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: SecretName, Namespace: testNS}}
}

// fixture assemble un service de test : clientset factice, magasin chargé depuis l'API, bus et journal capturés.
type fixture struct {
	client *fake.Clientset
	store  *Store
	svc    *Service
	git    *fakeGit
	bus    *recBus
	logs   *syncBuf
}

func newFixture(t *testing.T, objs ...runtime.Object) *fixture {
	t.Helper()
	if len(objs) == 0 {
		objs = []runtime.Object{testConfigMap(), testSecret()}
	}
	f := &fixture{
		client: fake.NewSimpleClientset(objs...),
		store:  NewStore(initialSettings()),
		git:    &fakeGit{},
		bus:    &recBus{},
		logs:   &syncBuf{},
	}
	f.svc = NewService(f.client, nil, Options{Namespace: testNS}, f.store, f.git, f.bus, newJournal(f.logs))
	f.svc.loadInitial(context.Background())
	return f
}

// TestUpdateWritesConfigMap vérifie l'écriture d'une clé, la mise à jour du magasin et l'événement console.
func TestUpdateWritesConfigMap(t *testing.T) {
	f := newFixture(t)
	fields, err := f.svc.Update(context.Background(), "alice", map[string]string{KeyGitOpsBranch: "release"})
	if err != nil || len(fields) > 0 {
		t.Fatalf("Update = %v, %v", fields, err)
	}
	cm, _ := f.client.CoreV1().ConfigMaps(testNS).Get(context.Background(), ConfigMapName, metav1.GetOptions{})
	if cm.Data[KeyGitOpsBranch] != "release" {
		t.Fatalf("ConfigMap non écrite : %q", cm.Data[KeyGitOpsBranch])
	}
	if got := f.store.Snapshot().Settings.GitOps.Branch; got != "release" {
		t.Fatalf("magasin : branche = %q", got)
	}
	evs := f.bus.all()
	if len(evs) != 1 || evs[0].Kind != events.KindSettings || evs[0].Source != events.SourceConsole {
		t.Fatalf("événement inattendu : %+v", evs)
	}
	if !strings.Contains(evs[0].Message, KeyGitOpsBranch) || !strings.Contains(evs[0].Message, "alice") {
		t.Fatalf("message sans champ ni auteur : %q", evs[0].Message)
	}
}

// TestUpdateRejectsInvalidWithoutWriting vérifie le refus (422 côté API) sans aucune écriture.
func TestUpdateRejectsInvalidWithoutWriting(t *testing.T) {
	f := newFixture(t)
	fields, err := f.svc.Update(context.Background(), "alice", map[string]string{KeyRepairMode: "apply"})
	if err != nil {
		t.Fatalf("erreur inattendue : %v", err)
	}
	if len(fields) != 1 || fields[0].Field != KeyRepairMode {
		t.Fatalf("champs = %v", fields)
	}
	cm, _ := f.client.CoreV1().ConfigMaps(testNS).Get(context.Background(), ConfigMapName, metav1.GetOptions{})
	if cm.Data[KeyRepairMode] != ModeDryRun {
		t.Fatal("la ConfigMap a été modifiée malgré une validation en échec")
	}
	if len(f.bus.all()) != 0 {
		t.Fatal("un événement a été publié pour une écriture refusée")
	}
}

// TestUpdateConflict vérifie qu'un resourceVersion périmé donne ErrConflict, sans écrasement.
func TestUpdateConflict(t *testing.T) {
	f := newFixture(t)
	f.client.PrependReactor("update", "configmaps", func(clienttesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewConflict(corev1.Resource("configmaps"), ConfigMapName, nil)
	})
	_, err := f.svc.Update(context.Background(), "alice", map[string]string{KeyRepairMode: ModeActive})
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("erreur = %v, attendu ErrConflict", err)
	}
	if f.store.Snapshot().Settings.Repair.Mode != ModeDryRun {
		t.Fatal("le magasin a changé malgré le conflit")
	}
}

// TestUpdateWithoutConfigMap vérifie qu'une ConfigMap absente donne ErrUnavailable : le service ne la crée pas.
func TestUpdateWithoutConfigMap(t *testing.T) {
	f := newFixture(t, testSecret())
	_, err := f.svc.Update(context.Background(), "alice", map[string]string{KeyRepairMode: ModeActive})
	if !errors.Is(err, ErrUnavailable) {
		t.Fatalf("erreur = %v, attendu ErrUnavailable", err)
	}
}

// TestSetTokenWritesSecretWithoutLeak vérifie l'écriture du jeton, son expiration, et son absence des journaux et événements.
func TestSetTokenWritesSecretWithoutLeak(t *testing.T) {
	f := newFixture(t)
	exp := time.Date(2027, 3, 1, 0, 0, 0, 0, time.UTC)
	f.git.expiry = &exp

	status, fields, err := f.svc.SetToken(context.Background(), "bob", testToken)
	if err != nil || len(fields) > 0 {
		t.Fatalf("SetToken = %v, %v", fields, err)
	}
	if !status.Present || status.ExpiresAt == nil || !status.ExpiresAt.Equal(exp) {
		t.Fatalf("statut = %+v", status)
	}
	sec, _ := f.client.CoreV1().Secrets(testNS).Get(context.Background(), SecretName, metav1.GetOptions{})
	if string(sec.Data[TokenKey]) != testToken {
		t.Fatal("jeton absent du Secret")
	}
	if f.store.Token() != testToken {
		t.Fatal("jeton absent du magasin")
	}
	if strings.Contains(f.logs.String(), testToken) {
		t.Fatal("le jeton apparaît dans les journaux")
	}
	for _, e := range f.bus.all() {
		if strings.Contains(e.Message, testToken) || strings.Contains(e.Subject, testToken) {
			t.Fatal("le jeton apparaît dans un événement")
		}
		if e.Kind != events.KindSettings {
			t.Fatalf("kind = %q, attendu settings", e.Kind)
		}
	}
}

// TestSetTokenValidation vérifie le refus d'un jeton de forme invalide, sans écriture.
func TestSetTokenValidation(t *testing.T) {
	f := newFixture(t)
	_, fields, err := f.svc.SetToken(context.Background(), "bob", "trop-court")
	if err != nil {
		t.Fatalf("erreur inattendue : %v", err)
	}
	if len(fields) != 1 || fields[0].Field != "value" {
		t.Fatalf("champs = %v", fields)
	}
	if f.store.Snapshot().TokenPresent {
		t.Fatal("un jeton invalide a été retenu")
	}
}

// TestSetTokenConflict vérifie le 409 côté service pour le Secret.
func TestSetTokenConflict(t *testing.T) {
	f := newFixture(t)
	f.client.PrependReactor("update", "secrets", func(clienttesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewConflict(corev1.Resource("secrets"), SecretName, nil)
	})
	_, _, err := f.svc.SetToken(context.Background(), "bob", testToken)
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("erreur = %v, attendu ErrConflict", err)
	}
}

// TestViewMasksToken vérifie que la vue ne contient jamais la valeur du jeton.
func TestViewMasksToken(t *testing.T) {
	f := newFixture(t)
	if _, _, err := f.svc.SetToken(context.Background(), "bob", testToken); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(f.svc.View())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), testToken) {
		t.Fatalf("la vue expose le jeton : %s", raw)
	}
	if !strings.Contains(string(raw), `"present":true`) {
		t.Fatalf("présence du jeton absente de la vue : %s", raw)
	}
}

// TestHotReloadDryRun vérifie que la modification de la ConfigMap et du Secret est prise en compte sans redémarrage.
func TestHotReloadDryRun(t *testing.T) {
	f := newFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go f.svc.Run(ctx)

	// Modification externe de la ConfigMap (kubectl, Ansible) : le mode passe à « active ».
	cm, _ := f.client.CoreV1().ConfigMaps(testNS).Get(ctx, ConfigMapName, metav1.GetOptions{})
	cm.Data[KeyRepairMode] = ModeActive
	if _, err := f.client.CoreV1().ConfigMaps(testNS).Update(ctx, cm, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return !f.store.Snapshot().Settings.DryRun() }, "passage en mode actif")

	// Retour en dry-run : le réparateur doit repasser en mode prudent.
	cm, _ = f.client.CoreV1().ConfigMaps(testNS).Get(ctx, ConfigMapName, metav1.GetOptions{})
	cm.Data[KeyRepairMode] = ModeDryRun
	if _, err := f.client.CoreV1().ConfigMaps(testNS).Update(ctx, cm, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return f.store.Snapshot().Settings.DryRun() }, "retour en dry-run")

	// Rotation du jeton dans le Secret : le magasin suit.
	sec, _ := f.client.CoreV1().Secrets(testNS).Get(ctx, SecretName, metav1.GetOptions{})
	sec.Data = map[string][]byte{TokenKey: []byte(testToken)}
	if _, err := f.client.CoreV1().Secrets(testNS).Update(ctx, sec, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return f.store.Token() == testToken }, "rotation du jeton")
	if strings.Contains(f.logs.String(), testToken) {
		t.Fatal("le jeton apparaît dans les journaux pendant le rechargement")
	}
}

// waitFor attend qu'une condition devienne vraie, dans une limite de 5 s.
func waitFor(t *testing.T, cond func() bool, what string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("délai dépassé : %s", what)
}

// appSetObject renvoie l'ApplicationSet « applications » du namespace de test.
func appSetObject() *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "argoproj.io/v1alpha1",
		"kind":       "ApplicationSet",
		"metadata":   map[string]any{"name": appSetName, "namespace": testNS},
	}}
}

// TestStatusAllOK vérifie les quatre contrôles avec des faux serveurs et des clients factices.
func TestStatusAllOK(t *testing.T) {
	harbor := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v2.0/ping" {
			t.Errorf("chemin inattendu : %s", r.URL.Path)
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("Pong"))
	}))
	defer harbor.Close()

	f := newFixture(t)
	f.store.SetSettings(Settings{
		GitOps:   GitOps{URL: "https://gitlab.devzone.internal", Project: "plateforme/deploiements", Branch: "main"},
		Registry: Registry{URL: harbor.URL, Project: "apps"},
		Repair:   Repair{Mode: ModeDryRun},
	})
	f.store.SetToken(testToken, "gitlab.devzone.internal")
	f.svc.git = &fakeGit{}
	f.svc.dyn = dynamicfake.NewSimpleDynamicClient(runtime.NewScheme(), appSetObject())

	st := f.svc.Status(context.Background())
	for name, c := range map[string]CheckResult{"cluster": st.Cluster, "gitops": st.GitOps, "registry": st.Registry, "argocd": st.ArgoCD} {
		if !c.OK {
			t.Fatalf("%s en échec : %s", name, c.Message)
		}
	}
	if strings.Contains(f.logs.String(), testToken) {
		t.Fatal("le jeton apparaît dans les journaux du contrôle")
	}
}

// TestStatusFailures vérifie les messages d'échec, courts et sans détail interne.
func TestStatusFailures(t *testing.T) {
	harbor := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer harbor.Close()

	f := newFixture(t)
	f.store.SetSettings(Settings{
		GitOps:   GitOps{URL: "https://gitlab.devzone.internal", Project: "plateforme/deploiements", Branch: "release"},
		Registry: Registry{URL: harbor.URL, Project: "apps"},
		Repair:   Repair{Mode: ModeDryRun},
	})
	f.store.SetToken(testToken, "gitlab.devzone.internal")
	f.svc.git = &fakeGit{probeErr: deploy.ErrNotFound}
	// Pas d'ApplicationSet dans le client factice : le contrôle doit signaler son absence.
	f.svc.dyn = dynamicfake.NewSimpleDynamicClient(runtime.NewScheme())

	st := f.svc.Status(context.Background())
	if st.GitOps.OK || st.GitOps.Message != "branche « release » introuvable dans le dépôt" {
		t.Fatalf("gitops = %+v", st.GitOps)
	}
	if st.Registry.OK || st.Registry.Message != "Service injoignable." {
		t.Fatalf("registry = %+v", st.Registry)
	}
	if st.ArgoCD.OK || st.ArgoCD.Message != msgArgoAbsent {
		t.Fatalf("argocd = %+v", st.ArgoCD)
	}
	if !st.Cluster.OK {
		t.Fatalf("cluster = %+v", st.Cluster)
	}
}

// TestStatusWithoutToken vérifie que l'absence du jeton est signalée avant tout appel au dépôt.
func TestStatusWithoutToken(t *testing.T) {
	f := newFixture(t)
	f.svc.git = &fakeGit{}
	st := f.svc.Status(context.Background())
	if st.GitOps.OK || st.GitOps.Message != "jeton GitLab absent" {
		t.Fatalf("gitops = %+v", st.GitOps)
	}
}

// TestHotReloadActivityRetention vérifie la prise en compte du délai modifié dans la ConfigMap,
// et qu'une valeur invalide est ignorée en gardant la précédente.
func TestHotReloadActivityRetention(t *testing.T) {
	f := newFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go f.svc.Run(ctx)

	update := func(v string) {
		t.Helper()
		cm, _ := f.client.CoreV1().ConfigMaps(testNS).Get(ctx, ConfigMapName, metav1.GetOptions{})
		cm.Data[KeyActivityRetention] = v
		if _, err := f.client.CoreV1().ConfigMaps(testNS).Update(ctx, cm, metav1.UpdateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	update("30")
	waitFor(t, func() bool { return f.store.Snapshot().Settings.Activity.RetentionDays == 30 }, "délai à 30 jours")

	update("abc")
	waitFor(t, func() bool { return strings.Contains(f.logs.String(), KeyActivityRetention) }, "avertissement de valeur invalide")
	if got := f.store.Snapshot().Settings.Activity.RetentionDays; got != 30 {
		t.Fatalf("RetentionDays = %d après une valeur invalide, want 30", got)
	}
}
