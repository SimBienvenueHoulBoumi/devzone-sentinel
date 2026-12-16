package metrics

import (
	"context"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
)

// Chemins de l'API metrics.k8s.io servie par metrics-server.
const (
	nodeMetricsPath = "/apis/metrics.k8s.io/v1beta1/nodes"
	podMetricsPath  = "/apis/metrics.k8s.io/v1beta1/pods"
)

// KubeSource isole les accès au cluster derrière une petite interface, pour que le collecteur
// soit testable avec un faux client.
type KubeSource interface {
	// ListNodes renvoie les nœuds, dont l'allouable sert de base aux pourcentages.
	ListNodes(ctx context.Context) ([]corev1.Node, error)
	// ListPods renvoie les pods de tous les namespaces, pour leur label et leur propriétaire.
	ListPods(ctx context.Context) ([]corev1.Pod, error)
	// GetRaw renvoie le corps brut d'un chemin d'API absolu, ici metrics.k8s.io.
	GetRaw(ctx context.Context, path string) ([]byte, error)
}

// kubeSource implémente KubeSource avec le client client-go partagé avec watch.
type kubeSource struct {
	client kubernetes.Interface
}

// NewKubeSource crée la source réelle à partir du client Kubernetes de sentinel.
func NewKubeSource(client kubernetes.Interface) KubeSource {
	return kubeSource{client: client}
}

// ListNodes liste les nœuds via le client typé.
func (k kubeSource) ListNodes(ctx context.Context) ([]corev1.Node, error) {
	list, err := k.client.CoreV1().Nodes().List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	return list.Items, nil
}

// ListPods liste les pods de tous les namespaces via le client typé.
func (k kubeSource) ListPods(ctx context.Context) ([]corev1.Pod, error) {
	list, err := k.client.CoreV1().Pods(metav1.NamespaceAll).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	return list.Items, nil
}

// GetRaw lit un chemin d'API brut via le client REST de découverte.
// Pourquoi brut : metrics.k8s.io n'a pas de client typé dans client-go ; ce chemin réutilise
// l'URL et l'authentification du cluster sans ajouter de dépendance.
func (k kubeSource) GetRaw(ctx context.Context, path string) ([]byte, error) {
	return k.client.Discovery().RESTClient().Get().AbsPath(path).DoRaw(ctx)
}
