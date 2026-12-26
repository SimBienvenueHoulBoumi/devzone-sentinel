package metrics

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// fakeSource simule le cluster : nœuds, pods et réponses brutes de metrics.k8s.io.
type fakeSource struct {
	nodes []corev1.Node
	pods  []corev1.Pod
	// raw associe un chemin d'API à son corps JSON ; un chemin absent renvoie 404 (metrics-server non installé).
	raw map[string]string
}

// ListNodes renvoie les nœuds du faux cluster.
func (f *fakeSource) ListNodes(context.Context) ([]corev1.Node, error) {
	return f.nodes, nil
}

// ListPods renvoie les pods du faux cluster.
func (f *fakeSource) ListPods(context.Context) ([]corev1.Pod, error) {
	return f.pods, nil
}

// GetRaw renvoie le corps configuré pour le chemin, ou une 404 comme le ferait une API absente.
func (f *fakeSource) GetRaw(_ context.Context, path string) ([]byte, error) {
	body, ok := f.raw[path]
	if !ok {
		return nil, apierrors.NewNotFound(schema.GroupResource{Group: "metrics.k8s.io", Resource: path}, "")
	}
	return []byte(body), nil
}

// fixtureSource construit un cluster avec deux namespaces, un nœud et quatre pods.
func fixtureSource() *fakeSource {
	node := corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: "n1"},
		Status: corev1.NodeStatus{Allocatable: corev1.ResourceList{
			corev1.ResourceCPU:    resource.MustParse("4"),
			corev1.ResourceMemory: resource.MustParse("8Gi"),
		}},
	}
	pods := []corev1.Pod{
		// Label standard : l'application est « api ».
		{ObjectMeta: metav1.ObjectMeta{Namespace: "shop", Name: "api-abc", Labels: map[string]string{"app.kubernetes.io/name": "api"}}},
		{ObjectMeta: metav1.ObjectMeta{Namespace: "shop", Name: "api-def", Labels: map[string]string{"app.kubernetes.io/name": "api"}}},
		// Pas de label : propriétaire ReplicaSet, le hash est retiré pour obtenir « worker ».
		{ObjectMeta: metav1.ObjectMeta{
			Namespace: "shop", Name: "worker-6f8d-x1",
			Labels:          map[string]string{"pod-template-hash": "6f8d"},
			OwnerReferences: []metav1.OwnerReference{{Kind: "ReplicaSet", Name: "worker-6f8d"}},
		}},
		// Ni label ni propriétaire : l'application est le nom du pod.
		{ObjectMeta: metav1.ObjectMeta{Namespace: "other", Name: "solo"}},
	}
	raw := map[string]string{
		nodeMetricsPath: `{"items":[{"metadata":{"name":"n1"},"usage":{"cpu":"1000m","memory":"2Gi"}}]}`,
		podMetricsPath: `{"items":[
			{"metadata":{"name":"api-abc","namespace":"shop"},"containers":[{"usage":{"cpu":"200m","memory":"100Mi"}},{"usage":{"cpu":"100m","memory":"0"}}]},
			{"metadata":{"name":"api-def","namespace":"shop"},"containers":[{"usage":{"cpu":"200m","memory":"100Mi"}}]},
			{"metadata":{"name":"worker-6f8d-x1","namespace":"shop"},"containers":[{"usage":{"cpu":"50m","memory":"10Mi"}}]},
			{"metadata":{"name":"solo","namespace":"other"},"containers":[{"usage":{"cpu":"10m","memory":"5Mi"}}]}
		]}`,
	}
	return &fakeSource{nodes: []corev1.Node{node}, pods: pods, raw: raw}
}

// latest renvoie la valeur la plus récente d'une série, ou false si elle n'existe pas.
func latest(t *testing.T, store *Store, now time.Time, metric, scope, unit, name string) (float64, bool) {
	t.Helper()
	series := store.Query(Query{Metric: metric, Scope: scope, Unit: unit, Name: name, From: now.Add(-time.Hour), To: now.Add(time.Hour)})
	for _, s := range series {
		if s.Key.Name == name && len(s.Points) > 0 {
			return s.Points[len(s.Points)-1].Value, true
		}
	}
	return 0, false
}

func TestCollectNodesAndPodAggregation(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	store := NewStore(time.Hour, time.Minute)
	c := NewCollector(fixtureSource(), store, time.Minute, nil)
	c.now = func() time.Time { return now }

	c.Collect(context.Background())

	// Nœud : 1000m sur 4000m allouables = 25 %, 2 Gi sur 8 Gi = 25 %.
	assertValue(t, store, now, MetricCPU, ScopeNode, UnitPercent, "n1", 25)
	assertValue(t, store, now, MetricMemory, ScopeNode, UnitPercent, "n1", 25)
	assertValue(t, store, now, MetricCPU, ScopeNode, UnitMillicores, "n1", 1000)
	assertValue(t, store, now, MetricMemory, ScopeNode, UnitBytes, "n1", 2*1024*1024*1024)

	// Namespace « shop » : 300m + 200m + 50m = 550 millicores ; 210 Mi au total.
	assertValue(t, store, now, MetricCPU, ScopeNamespace, UnitMillicores, "shop", 550)
	assertValue(t, store, now, MetricMemory, ScopeNamespace, UnitBytes, "shop", 210*1024*1024)
	assertValue(t, store, now, MetricCPU, ScopeNamespace, UnitMillicores, "other", 10)

	// Applications : préfixées par le namespace, pour ne pas fusionner deux « api » distincts.
	assertValue(t, store, now, MetricCPU, ScopeApp, UnitMillicores, "shop/api", 500)
	assertValue(t, store, now, MetricMemory, ScopeApp, UnitBytes, "shop/api", 200*1024*1024)
	assertValue(t, store, now, MetricCPU, ScopeApp, UnitMillicores, "shop/worker", 50)
	assertValue(t, store, now, MetricCPU, ScopeApp, UnitMillicores, "other/solo", 10)
}

// assertValue vérifie la dernière valeur d'une série attendue.
func assertValue(t *testing.T, store *Store, now time.Time, metric, scope, unit, name string, want float64) {
	t.Helper()
	got, ok := latest(t, store, now, metric, scope, unit, name)
	if !ok {
		t.Fatalf("serie %s/%s/%s/%s absente", metric, scope, unit, name)
	}
	if got != want {
		t.Fatalf("serie %s/%s/%s/%s = %v, veut %v", metric, scope, unit, name, got, want)
	}
}

func TestCollectMetricsAPIAbsent(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	store := NewStore(time.Hour, time.Minute)
	src := fixtureSource()
	src.raw = map[string]string{} // metrics-server absent : toutes les lectures renvoient 404

	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, nil))
	c := NewCollector(src, store, time.Minute, logger)
	c.now = func() time.Time { return now }

	// Plusieurs cycles : l'avertissement ne doit apparaître qu'une fois, et rien ne doit planter.
	c.Collect(context.Background())
	c.Collect(context.Background())
	c.Collect(context.Background())

	if n := strings.Count(logs.String(), "metrics-server not installed"); n != 1 {
		t.Fatalf("avertissement d'absence journalisé %d fois, veut 1 ; logs=%s", n, logs.String())
	}
	if got := store.Query(Query{Metric: MetricCPU, Scope: ScopeNode, Unit: UnitPercent, From: now.Add(-time.Hour), To: now.Add(time.Hour)}); len(got) != 0 {
		t.Fatalf("series de nœuds non vides sans metrics-server : %d", len(got))
	}
}

func TestCollectOtherErrorIsNotSilenced(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	store := NewStore(time.Hour, time.Minute)
	src := &errSource{err: errors.New("connection refused")}

	var logs bytes.Buffer
	c := NewCollector(src, store, time.Minute, slog.New(slog.NewTextHandler(&logs, nil)))
	c.now = func() time.Time { return now }
	c.Collect(context.Background())

	// Une vraie panne reste visible dans les journaux, contrairement à une simple absence.
	if !strings.Contains(logs.String(), "connection refused") {
		t.Fatalf("erreur non journalisée : %s", logs.String())
	}
	if c.warned {
		t.Fatalf("une erreur réseau ne doit pas être traitée comme une absence de l'API")
	}
}

// errSource renvoie la même erreur pour toute lecture brute, et rien pour le reste.
type errSource struct{ err error }

func (e *errSource) ListNodes(context.Context) ([]corev1.Node, error) { return nil, nil }
func (e *errSource) ListPods(context.Context) ([]corev1.Pod, error)   { return nil, nil }
func (e *errSource) GetRaw(context.Context, string) ([]byte, error)   { return nil, e.err }

func TestAppName(t *testing.T) {
	tests := []struct {
		name string
		pod  corev1.Pod
		want string
	}{
		{name: "label standard", pod: corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "p", Labels: map[string]string{"app.kubernetes.io/name": "web"}}}, want: "web"},
		{name: "propriétaire ReplicaSet sans hash", pod: corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "p", OwnerReferences: []metav1.OwnerReference{{Kind: "StatefulSet", Name: "db"}}}}, want: "db"},
		{name: "nom du pod par défaut", pod: corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "lonely"}}, want: "lonely"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := appName(tt.pod); got != tt.want {
				t.Fatalf("appName = %q, veut %q", got, tt.want)
			}
		})
	}
}

// Pourquoi : la mémoire déclarée est ce que voit l'ordonnanceur ; elle doit être enregistrée même sans
// metrics-server, et un namespace qui ne déclare rien doit apparaître à zéro.
func TestCollectDeclaredMemory(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	store := NewStore(time.Hour, time.Minute)
	withRequest := func(ns, name, mem string, phase corev1.PodPhase) corev1.Pod {
		return corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name, Labels: map[string]string{"app.kubernetes.io/name": name}},
			Spec: corev1.PodSpec{Containers: []corev1.Container{{Resources: corev1.ResourceRequirements{
				Requests: corev1.ResourceList{corev1.ResourceMemory: resource.MustParse(mem)}}}, {}}},
			Status: corev1.PodStatus{Phase: phase},
		}
	}
	src := &fakeSource{raw: map[string]string{}, pods: []corev1.Pod{
		withRequest("nexus", "nexus", "3Gi", corev1.PodRunning),
		withRequest("ci", "job", "2Gi", corev1.PodSucceeded),
		{ObjectMeta: metav1.ObjectMeta{Namespace: "zitadel", Name: "zitadel"}, Status: corev1.PodStatus{Phase: corev1.PodRunning}},
	}}
	c := NewCollector(src, store, time.Minute, slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil)))
	c.now = func() time.Time { return now }
	c.Collect(context.Background())

	assertValue(t, store, now, MetricMemoryRequest, ScopeNamespace, UnitBytes, "nexus", 3*1024*1024*1024)
	assertValue(t, store, now, MetricMemoryRequest, ScopeNamespace, UnitBytes, "zitadel", 0)
	assertValue(t, store, now, MetricMemoryRequest, ScopeApp, UnitBytes, "nexus/nexus", 3*1024*1024*1024)
	if _, ok := latest(t, store, now, MetricMemoryRequest, ScopeNamespace, UnitBytes, "ci"); ok {
		t.Fatal("a finished pod declares nothing")
	}
}

// Pourquoi : la recommandation du VPA est additionnée par namespace et par charge ; une charge sans recommandation
// encore calculée est ignorée.
func TestCollectVPARecommendations(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	store := NewStore(time.Hour, time.Minute)
	src := &fakeSource{raw: map[string]string{vpaPath: `{"items":[
	 {"metadata":{"namespace":"zitadel"},"spec":{"targetRef":{"name":"zitadel"}},
	  "status":{"recommendation":{"containerRecommendations":[{"target":{"cpu":"25m","memory":"128Mi"}},{"target":{"memory":"64Mi"}}]}}},
	 {"metadata":{"namespace":"zitadel"},"spec":{"targetRef":{"name":"zitadel-db"}},
	  "status":{"recommendation":{"containerRecommendations":[{"target":{"memory":"700Mi"}}]}}},
	 {"metadata":{"namespace":"nexus"},"spec":{"targetRef":{"name":"nexus"}},"status":{}}]}`}}
	c := NewCollector(src, store, time.Minute, slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil)))
	c.now = func() time.Time { return now }
	c.Collect(context.Background())

	assertValue(t, store, now, MetricMemoryRecommended, ScopeNamespace, UnitBytes, "zitadel", 892*1024*1024)
	assertValue(t, store, now, MetricMemoryRecommended, ScopeApp, UnitBytes, "zitadel/zitadel", 192*1024*1024)
	if _, ok := latest(t, store, now, MetricMemoryRecommended, ScopeNamespace, UnitBytes, "nexus"); ok {
		t.Fatal("a VPA without recommendation adds nothing")
	}
}

// Pourquoi : le VPA est facultatif ; son absence ne produit ni série ni avertissement à chaque cycle.
func TestCollectWithoutVPAIsSilent(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	store := NewStore(time.Hour, time.Minute)
	var logs bytes.Buffer
	c := NewCollector(&fakeSource{raw: map[string]string{}}, store, time.Minute, slog.New(slog.NewTextHandler(&logs, nil)))
	c.now = func() time.Time { return now }
	c.Collect(context.Background())
	if strings.Contains(logs.String(), "VPA") {
		t.Fatalf("no VPA warning expected: %s", logs.String())
	}
	if got := store.Query(Query{Metric: MetricMemoryRecommended, Scope: ScopeNamespace, Unit: UnitBytes, From: now.Add(-time.Hour), To: now.Add(time.Hour)}); len(got) != 0 {
		t.Fatalf("no series expected: %d", len(got))
	}
}
