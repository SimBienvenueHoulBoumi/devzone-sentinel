package updates

import (
	"context"
	"errors"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/clusters"
	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/events"
)

var testOpts = Options{
	Namespace:         "sentinel",
	ReleaseConfigMap:  "devzone-release",
	ConsoleDeployment: "sentinel",
	ConsoleContainer:  "sentinel",
	WebDeployment:     "sentinel-web",
	WebContainer:      "sentinel-web",
}

func deployment(name, image string) *appsv1.Deployment {
	return &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "sentinel"},
		Spec: appsv1.DeploymentSpec{Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{
			{Name: name, Image: image},
		}}}},
	}
}

func release(data map[string]string) *corev1.ConfigMap {
	return &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "devzone-release", Namespace: "sentinel"}, Data: data}
}

type fakeClusters []clusters.View

func (f fakeClusters) List(context.Context) ([]clusters.View, error) { return f, nil }

type recorder struct{ events []events.Event }

func (r *recorder) Publish(e events.Event) events.Event { r.events = append(r.events, e); return e }

func newService(t *testing.T, objs []runtime.Object, views fakeClusters, up Upgrader) (*Service, *fake.Clientset, *recorder) {
	t.Helper()
	client := fake.NewSimpleClientset(objs...)
	bus := &recorder{}
	return NewService(client, testOpts, views, up, bus), client, bus
}

func imageOf(t *testing.T, client *fake.Clientset, name string) string {
	t.Helper()
	d, err := client.AppsV1().Deployments("sentinel").Get(context.Background(), name, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return d.Spec.Template.Spec.Containers[0].Image
}

func TestStatusReportsNewerVersionsOnly(t *testing.T) {
	views := fakeClusters{
		{ID: "c1", Name: "lab-1", Status: clusters.StatusConnected, AgentVersion: "v0.29.0"},
		{ID: "c2", Name: "lab-2", Status: clusters.StatusConnected, AgentVersion: "v0.31.0"},
		{ID: "c3", Name: "lab-3", Status: clusters.StatusPending},
	}
	s, _, _ := newService(t, []runtime.Object{
		deployment("sentinel", "ghcr.io/org/devzone-sentinel:v0.25.0"),
		deployment("sentinel-web", "ghcr.io/org/devzone-sentinel-web:v0.31.0"),
		release(map[string]string{"agent": "v0.30.0", "sentinel": "v0.26.0", "web": "v0.30.0"}),
	}, views, nil)
	st, err := s.Status(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !st.Available || !st.Console.Update || st.Console.Current != "v0.25.0" || st.Console.Available != "v0.26.0" {
		t.Errorf("console = %+v", st.Console)
	}
	if st.Web.Update {
		t.Errorf("web downgrade offered: %+v", st.Web)
	}
	if len(st.Agents) != 3 || !st.Agents[0].Update || st.Agents[1].Update || st.Agents[2].Update {
		t.Errorf("agents = %+v", st.Agents)
	}
}

func TestStatusWithoutReleaseOffersNothing(t *testing.T) {
	s, _, _ := newService(t, []runtime.Object{
		deployment("sentinel", "ghcr.io/org/devzone-sentinel:v0.25.0"),
	}, nil, nil)
	st, err := s.Status(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if st.Available || st.Console.Available != "" || st.Web.Current != "" {
		t.Errorf("status = %+v", st)
	}
}

func TestApplyUpgradesAgentsThenWebThenConsole(t *testing.T) {
	views := fakeClusters{
		{ID: "c1", Name: "lab-1", Status: clusters.StatusConnected, AgentVersion: "v0.29.0"},
		{ID: "c2", Name: "lab-2", Status: clusters.StatusConnected, AgentVersion: "v0.29.0"},
	}
	var sent []string
	up := func(_ context.Context, clusterID, actor, version string) error {
		if clusterID == "c2" {
			return errors.New("not connected")
		}
		sent = append(sent, clusterID+"="+version+"/"+actor)
		return nil
	}
	s, client, bus := newService(t, []runtime.Object{
		deployment("sentinel", "registry.local:5000/devzone-sentinel:v0.25.0"),
		deployment("sentinel-web", "registry.local:5000/devzone-sentinel-web:v0.30.0"),
		release(map[string]string{"agent": "v0.30.0", "sentinel": "v0.26.0", "web": "v0.31.0"}),
	}, views, up)
	res, err := s.Apply(context.Background(), "admin@example.com")
	if err != nil {
		t.Fatal(err)
	}
	if res.Agents != 1 || !res.Web || !res.Console || len(sent) != 1 || sent[0] != "c1=v0.30.0/admin@example.com" {
		t.Errorf("result = %+v, sent = %v", res, sent)
	}
	if got := imageOf(t, client, "sentinel"); got != "registry.local:5000/devzone-sentinel:v0.26.0" {
		t.Errorf("console image = %s", got)
	}
	if got := imageOf(t, client, "sentinel-web"); got != "registry.local:5000/devzone-sentinel-web:v0.31.0" {
		t.Errorf("web image = %s", got)
	}
	var patched []string
	for _, a := range client.Actions() {
		if a.GetVerb() == "patch" {
			patched = append(patched, a.(interface{ GetName() string }).GetName())
		}
	}
	if len(patched) != 2 || patched[0] != "sentinel-web" || patched[1] != "sentinel" {
		t.Errorf("patch order = %v, want web then console", patched)
	}
	if len(bus.events) != 2 || bus.events[0].Severity != events.SeverityWarning || bus.events[1].Kind != events.KindSettings {
		t.Errorf("events = %+v", bus.events)
	}
}

func TestApplyWithNothingNewer(t *testing.T) {
	s, client, _ := newService(t, []runtime.Object{
		deployment("sentinel", "ghcr.io/org/devzone-sentinel:v0.26.0"),
		release(map[string]string{"sentinel": "v0.26.0"}),
	}, nil, nil)
	if _, err := s.Apply(context.Background(), "admin"); !errors.Is(err, ErrNothingToApply) {
		t.Fatalf("err = %v", err)
	}
	for _, a := range client.Actions() {
		if a.GetVerb() == "patch" {
			t.Fatal("unexpected patch")
		}
	}
}

func TestNewer(t *testing.T) {
	for _, tc := range []struct {
		a, b string
		want bool
	}{
		{"v0.30.0", "v0.29.9", true},
		{"v1.0.0", "v0.99.99", true},
		{"v0.30.0", "v0.30.0", false},
		{"v0.29.0", "v0.30.0", false},
		{"v0.30.0", "dev", false},
		{"v0.30.0", "", false},
		{"latest", "v0.1.0", false},
		{"v0.30.0", "v0.29.0-abcdef123456", false},
	} {
		if got := Newer(tc.a, tc.b); got != tc.want {
			t.Errorf("Newer(%q, %q) = %t", tc.a, tc.b, got)
		}
	}
}

func TestTagAndRepository(t *testing.T) {
	for _, tc := range []struct{ image, repo, tag string }{
		{"ghcr.io/org/devzone-sentinel:v0.25.0", "ghcr.io/org/devzone-sentinel", "v0.25.0"},
		{"registry.local:5000/web:v1.2.3", "registry.local:5000/web", "v1.2.3"},
		{"registry.local:5000/web", "registry.local:5000/web", ""},
		{"web@sha256:abc", "web", ""},
	} {
		if r, g := Repository(tc.image), Tag(tc.image); r != tc.repo || g != tc.tag {
			t.Errorf("%s: repo %q tag %q", tc.image, r, g)
		}
	}
}
