package deploy

import (
	"context"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
)

// newApp construit une Application Argo CD factice ; owners permet de simuler ownerReferences.
func newApp(name string, owners []metav1.OwnerReference, spec, status map[string]any) *unstructured.Unstructured {
	obj := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "argoproj.io/v1alpha1",
		"kind":       "Application",
		"metadata": map[string]any{
			"name":      name,
			"namespace": "argocd",
		},
		"spec":   spec,
		"status": status,
	}}
	obj.SetOwnerReferences(owners)
	return obj
}

// newArgoReader crée un lecteur adossé à un client dynamique factice contenant objs.
func newArgoReader(objs ...runtime.Object) *ArgoReader {
	client := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(
		runtime.NewScheme(),
		map[schema.GroupVersionResource]string{ApplicationGVR: "ApplicationList"},
		objs...,
	)
	return NewArgoReader(client)
}

func TestArgoListFiltersByApplicationSetAndExtractsFields(t *testing.T) {
	owned := []metav1.OwnerReference{{APIVersion: "argoproj.io/v1alpha1", Kind: "ApplicationSet", Name: "applications", UID: "1"}}
	shop := newApp("devzone-apps-shop-api", owned,
		map[string]any{
			"destination": map[string]any{"namespace": "devzone-apps"},
			"source": map[string]any{
				"helm": map[string]any{
					"valuesObject": map[string]any{
						"image": "harbor.devzone.internal/shop/api:1.2.3",
						"host":  "shop-api.devzone.internal",
					},
				},
			},
		},
		map[string]any{
			"sync":   map[string]any{"status": "Synced"},
			"health": map[string]any{"status": "Healthy"},
			"conditions": []any{
				map[string]any{"type": "Warning", "message": "avertissement"},
			},
			"operationState": map[string]any{
				"message":    "successfully synced",
				"finishedAt": "2026-01-01T10:00:00Z",
			},
		},
	)
	// Une Application sans ownerReference ApplicationSet ne doit pas remonter.
	manual := newApp("manual", nil, map[string]any{}, map[string]any{})
	// Une autre ApplicationSet ne doit pas remonter non plus.
	other := newApp("other", []metav1.OwnerReference{{Kind: "ApplicationSet", Name: "autre"}}, map[string]any{}, map[string]any{})

	apps, err := newArgoReader(shop, manual, other).List(context.Background())
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(apps) != 1 {
		t.Fatalf("applications = %d, attendu 1 : %+v", len(apps), apps)
	}
	got := apps[0]
	want := Application{
		Namespace:    "devzone-apps",
		Name:         "devzone-apps-shop-api",
		Image:        "harbor.devzone.internal/shop/api:1.2.3",
		Host:         "shop-api.devzone.internal",
		Sync:         "Synced",
		Health:       "Healthy",
		Message:      "avertissement",
		LastDeployed: "2026-01-01T10:00:00Z",
	}
	if got != want {
		t.Errorf("application = %+v, attendue %+v", got, want)
	}
}

func TestArgoImageFallbackAndMissingFieldsAreEmpty(t *testing.T) {
	owned := []metav1.OwnerReference{{Kind: "ApplicationSet", Name: "applications"}}
	app := newApp("legacy", owned,
		map[string]any{"destination": map[string]any{"namespace": "devzone-apps"}},
		map[string]any{"operationState": map[string]any{"message": "échec de synchronisation"}},
	)
	app.SetAnnotations(map[string]string{imageAnnotation: "harbor.devzone.internal/legacy:2.0.0"})

	apps, err := newArgoReader(app).List(context.Background())
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(apps) != 1 {
		t.Fatalf("applications = %d, attendu 1", len(apps))
	}
	got := apps[0]
	if got.Image != "harbor.devzone.internal/legacy:2.0.0" {
		t.Errorf("image = %q, attendue issue de l'annotation", got.Image)
	}
	if got.Host != "" || got.Sync != "" || got.Health != "" || got.LastDeployed != "" {
		t.Errorf("champs absents doivent rester vides : %+v", got)
	}
	if got.Message != "échec de synchronisation" {
		t.Errorf("message = %q, attendu le repli sur operationState", got.Message)
	}
}

func TestArgoImageEmptyWhenNoSource(t *testing.T) {
	owned := []metav1.OwnerReference{{Kind: "ApplicationSet", Name: "applications"}}
	app := newApp("nude", owned, map[string]any{}, map[string]any{})

	apps, err := newArgoReader(app).List(context.Background())
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(apps) != 1 || apps[0].Image != "" {
		t.Errorf("image attendue vide, reçu %+v", apps)
	}
}

func TestArgoListEmpty(t *testing.T) {
	apps, err := newArgoReader().List(context.Background())
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(apps) != 0 {
		t.Errorf("liste attendue vide, reçu %+v", apps)
	}
}
