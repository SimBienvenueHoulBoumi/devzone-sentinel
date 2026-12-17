package deploy

import (
	"context"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
)

// NodeInfo décrit un nœud : son état et ce qu'il peut allouer.
type NodeInfo struct {
	Name   string `json:"name"`
	Ready  bool   `json:"ready"`
	CPU    string `json:"cpu"`
	Memory string `json:"memory"`
}

// ClusterInfo décrit un cluster géré par sentinel.
type ClusterInfo struct {
	Name      string     `json:"name"`
	Version   string     `json:"version"`
	Connected bool       `json:"connected"`
	Nodes     []NodeInfo `json:"nodes"`
}

// ClusterReader lit les informations du cluster courant.
type ClusterReader struct {
	name   string
	client kubernetes.Interface
}

// NewClusterReader crée le lecteur. name est le nom logique du cluster (CLUSTER_NAME).
func NewClusterReader(name string, client kubernetes.Interface) *ClusterReader {
	return &ClusterReader{name: name, client: client}
}

// Info renvoie la version de l'API Kubernetes et l'état des nœuds. Une erreur de l'API remonte telle quelle à l'appelant.
func (c *ClusterReader) Info(ctx context.Context) (ClusterInfo, error) {
	version, err := c.client.Discovery().ServerVersion()
	if err != nil {
		return ClusterInfo{}, fmt.Errorf("version du cluster: %w", err)
	}
	nodes, err := c.client.CoreV1().Nodes().List(ctx, metav1.ListOptions{})
	if err != nil {
		return ClusterInfo{}, fmt.Errorf("liste des nœuds: %w", err)
	}
	info := ClusterInfo{
		Name:      c.name,
		Version:   version.GitVersion,
		Connected: true,
		Nodes:     make([]NodeInfo, 0, len(nodes.Items)),
	}
	for i := range nodes.Items {
		info.Nodes = append(info.Nodes, nodeInfo(&nodes.Items[i]))
	}
	return info, nil
}

// nodeInfo réduit un nœud à son nom, son état Ready et ses allocatables.
func nodeInfo(n *corev1.Node) NodeInfo {
	ni := NodeInfo{
		Name:   n.Name,
		CPU:    n.Status.Allocatable.Cpu().String(),
		Memory: n.Status.Allocatable.Memory().String(),
	}
	for _, cond := range n.Status.Conditions {
		if cond.Type == corev1.NodeReady && cond.Status == corev1.ConditionTrue {
			ni.Ready = true
		}
	}
	return ni
}
