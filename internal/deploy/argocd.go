package deploy

import (
	"context"
	"fmt"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
)

const (
	// applicationSetName est l'ApplicationSet qui génère les Applications de déploiement.
	applicationSetName = "applications"
	// applicationSetKind est le kind du propriétaire attendu dans ownerReferences.
	applicationSetKind = "ApplicationSet"
	// imageAnnotation et hostAnnotation sont posées par le modèle de l'ApplicationSet,
	// à partir des paramètres du fichier values.yaml (générateur Git « files ») :
	// les valeurs passent par valueFiles et n'apparaissent pas dans valuesObject.
	imageAnnotation = "devzone.internal/image"
	hostAnnotation  = "devzone.internal/host"
)

// ApplicationGVR désigne les Applications Argo CD.
var ApplicationGVR = schema.GroupVersionResource{Group: "argoproj.io", Version: "v1alpha1", Resource: "applications"}

// Application est l'état d'un déploiement tel que lu dans Argo CD.
type Application struct {
	Namespace    string `json:"namespace"`
	Name         string `json:"name"`
	Image        string `json:"image"`
	Host         string `json:"host"`
	Sync         string `json:"sync"`
	Health       string `json:"health"`
	Message      string `json:"message"`
	LastDeployed string `json:"lastDeployed"`
}

// ArgoReader lit les Applications générées par l'ApplicationSet « applications ».
type ArgoReader struct {
	client dynamic.Interface
}

// NewArgoReader crée le lecteur à partir d'un client dynamique (réel, ou factice dans les tests).
func NewArgoReader(client dynamic.Interface) *ArgoReader {
	return &ArgoReader{client: client}
}

// List renvoie les Applications dont le propriétaire est l'ApplicationSet « applications ».
// Pourquoi filtrer sur ownerReferences : les Applications créées à la main ne doivent pas apparaître dans la console de déploiement.
func (a *ArgoReader) List(ctx context.Context) ([]Application, error) {
	list, err := a.client.Resource(ApplicationGVR).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, fmt.Errorf("lecture des applications Argo CD: %w", err)
	}
	out := []Application{}
	for i := range list.Items {
		item := &list.Items[i]
		if !ownedByApplicationSet(item) {
			continue
		}
		out = append(out, applicationFrom(item))
	}
	return out, nil
}

// ownedByApplicationSet indique si l'Application a l'ApplicationSet « applications » pour propriétaire.
func ownedByApplicationSet(obj *unstructured.Unstructured) bool {
	for _, ref := range obj.GetOwnerReferences() {
		if ref.Kind == applicationSetKind && ref.Name == applicationSetName {
			return true
		}
	}
	return false
}

// applicationFrom extrait les champs utiles d'une Application. Un champ absent reste vide, sans erreur.
func applicationFrom(obj *unstructured.Unstructured) Application {
	app := Application{Name: obj.GetName()}
	app.Namespace, _, _ = unstructured.NestedString(obj.Object, "spec", "destination", "namespace")

	values := []string{"spec", "source", "helm", "valuesObject"}
	app.Image, _, _ = unstructured.NestedString(obj.Object, append(values, "image")...)
	if app.Image == "" {
		app.Image = obj.GetAnnotations()[imageAnnotation]
	}
	app.Host, _, _ = unstructured.NestedString(obj.Object, append(values, "host")...)
	if app.Host == "" {
		app.Host = obj.GetAnnotations()[hostAnnotation]
	}

	app.Sync, _, _ = unstructured.NestedString(obj.Object, "status", "sync", "status")
	app.Health, _, _ = unstructured.NestedString(obj.Object, "status", "health", "status")
	app.Message = conditionMessage(obj)
	app.LastDeployed, _, _ = unstructured.NestedString(obj.Object, "status", "operationState", "finishedAt")
	return app
}

// conditionMessage renvoie le premier message de condition, sinon celui de la dernière opération.
func conditionMessage(obj *unstructured.Unstructured) string {
	conditions, _, _ := unstructured.NestedSlice(obj.Object, "status", "conditions")
	if len(conditions) > 0 {
		if c, ok := conditions[0].(map[string]any); ok {
			if msg, ok := c["message"].(string); ok && msg != "" {
				return msg
			}
		}
	}
	msg, _, _ := unstructured.NestedString(obj.Object, "status", "operationState", "message")
	return msg
}
