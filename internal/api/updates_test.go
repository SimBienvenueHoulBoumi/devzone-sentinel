package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/updates"
)

func updatesDeployment(name, image string) *appsv1.Deployment {
	return &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "sentinel"},
		Spec: appsv1.DeploymentSpec{Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{
			{Name: name, Image: image},
		}}}},
	}
}

func newUpdatesHandler(sentinelTag, available string) *Handler {
	client := fake.NewSimpleClientset(
		updatesDeployment("sentinel", "ghcr.io/org/devzone-sentinel:"+sentinelTag),
		updatesDeployment("sentinel-web", "ghcr.io/org/devzone-sentinel-web:v0.30.0"),
		&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "devzone-release", Namespace: "sentinel"},
			Data: map[string]string{"sentinel": available, "web": "v0.30.0"}},
	)
	svc := updates.NewService(client, updates.Options{Namespace: "sentinel", ReleaseConfigMap: "devzone-release",
		ConsoleDeployment: "sentinel", ConsoleContainer: "sentinel", WebDeployment: "sentinel-web", WebContainer: "sentinel-web"}, nil, nil, nil)
	return NewHandler(nil, nil, nil, "X-Auth-Request-Groups").WithUpdates(svc)
}

func doUpdates(h http.Handler, method, groups string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, "/api/updates", nil)
	if groups != "" {
		req.Header.Set("X-Auth-Request-Groups", groups)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestUpdatesRoutes(t *testing.T) {
	h := newUpdatesHandler("v0.25.0", "v0.26.0")
	for _, tc := range []struct {
		method, groups string
		want           int
	}{
		{http.MethodGet, "", http.StatusForbidden},
		{http.MethodGet, "portal", http.StatusForbidden},
		{http.MethodPost, "portal", http.StatusForbidden},
		{http.MethodPut, "superadmin", http.StatusMethodNotAllowed},
	} {
		if rec := doUpdates(h, tc.method, tc.groups); rec.Code != tc.want {
			t.Errorf("%s as %q: %d, want %d", tc.method, tc.groups, rec.Code, tc.want)
		}
	}

	rec := doUpdates(h, http.MethodGet, "superadmin")
	var st updates.Status
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &st) != nil || !st.Available || st.Console.Available != "v0.26.0" {
		t.Fatalf("GET = %d %s", rec.Code, rec.Body)
	}
	if rec := doUpdates(h, http.MethodPost, "superadmin"); rec.Code != http.StatusAccepted {
		t.Fatalf("POST = %d %s", rec.Code, rec.Body)
	}
	if rec := doUpdates(h, http.MethodGet, "superadmin"); json.Unmarshal(rec.Body.Bytes(), &st) != nil || st.Available {
		t.Errorf("after the update: %s", rec.Body)
	}
	if rec := doUpdates(h, http.MethodPost, "superadmin"); rec.Code != http.StatusConflict {
		t.Errorf("second POST = %d, want 409", rec.Code)
	}
}

func TestUpdatesUnavailableWithoutService(t *testing.T) {
	h := NewHandler(nil, nil, nil, "X-Auth-Request-Groups")
	if rec := doUpdates(h, http.MethodGet, "superadmin"); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("GET = %d, want 503", rec.Code)
	}
}
