package audit

import (
	"fmt"
	"strings"
	"time"
)

// Identifiants des quatre contrôles d'audit. Ils sont un contrat pour la console.
const (
	CheckImageWithoutTag       = "image-without-tag"
	CheckContainerRoot         = "container-root"
	CheckMissingResourceLimits = "missing-resource-limits"
	CheckIngressWithoutTLS     = "ingress-without-tls"
)

// Report est le dernier rapport d'audit calculé par la plateforme pour un cluster.
type Report struct {
	ClusterID   string    `json:"clusterId"`
	GeneratedAt time.Time `json:"generatedAt"`
	Checks      []Check   `json:"checks"`
}

// Check est le résultat d'un contrôle : OK vrai si aucun constat.
type Check struct {
	ID       string    `json:"id"`
	OK       bool      `json:"ok"`
	Findings []Finding `json:"findings"`
}

// Finding décrit un élément à corriger. Les textes sont produits par la plateforme, jamais par l'agent.
type Finding struct {
	Namespace string `json:"namespace"`
	Kind      string `json:"kind"`
	Name      string `json:"name"`
	Container string `json:"container,omitempty"`
	Message   string `json:"message"`
}

// Evaluate calcule les quatre contrôles à partir d'un inventaire déjà validé.
// Pourquoi côté plateforme : les données de l'agent sont non fiables et ne doivent pas dicter le verdict.
func Evaluate(clusterID string, inv Inventory, now time.Time) Report {
	imageFindings := []Finding{}
	rootFindings := []Finding{}
	limitFindings := []Finding{}
	ingressFindings := []Finding{}

	for _, pod := range inv.Pods {
		for _, c := range pod.Containers {
			base := Finding{Namespace: pod.Namespace, Kind: "Pod", Name: pod.Name, Container: c.Name}
			if imageWithoutTag(c.Image) {
				f := base
				f.Message = fmt.Sprintf("image « %s » sans tag", c.Image)
				imageFindings = append(imageFindings, f)
			}
			if runsAsRoot(pod.SecurityContext, c.SecurityContext) {
				f := base
				f.Message = "conteneur susceptible de s'exécuter en root"
				rootFindings = append(rootFindings, f)
			}
			if c.Resources.Limits.CPU == "" || c.Resources.Limits.Memory == "" {
				f := base
				f.Message = "limites de ressources absentes (cpu et/ou mémoire)"
				limitFindings = append(limitFindings, f)
			}
		}
	}
	for _, ing := range inv.Ingresses {
		if len(ing.TLSHosts) == 0 {
			ingressFindings = append(ingressFindings, Finding{
				Namespace: ing.Namespace,
				Kind:      "Ingress",
				Name:      ing.Name,
				Message:   "Ingress sans TLS",
			})
		}
	}

	return Report{
		ClusterID:   clusterID,
		GeneratedAt: now.UTC(),
		Checks: []Check{
			newCheck(CheckImageWithoutTag, imageFindings),
			newCheck(CheckContainerRoot, rootFindings),
			newCheck(CheckMissingResourceLimits, limitFindings),
			newCheck(CheckIngressWithoutTLS, ingressFindings),
		},
	}
}

func newCheck(id string, findings []Finding) Check {
	return Check{ID: id, OK: len(findings) == 0, Findings: findings}
}

// imageWithoutTag reconnaît une image sans tag : un digest (@sha256:…) est épinglé, donc accepté.
// Un port de registre (localhost:5000/repo) ne compte pas comme tag : seul le dernier segment est examiné.
func imageWithoutTag(image string) bool {
	if image == "" || strings.Contains(image, "@") {
		return image == ""
	}
	lastSlash := strings.LastIndex(image, "/")
	lastColon := strings.LastIndex(image, ":")
	return lastColon <= lastSlash
}

// runsAsRoot résout le contexte effectif du conteneur (sinon celui du Pod).
// Un conteneur est considéré non root s'il demande runAsNonRoot=true ou un uid strictement positif ;
// un uid 0 explicite reste root même si runAsNonRoot est mal réglé. Sans indication, Kubernetes exécute root.
func runsAsRoot(podSC, containerSC SecurityContext) bool {
	nonRoot := containerSC.RunAsNonRoot
	if nonRoot == nil {
		nonRoot = podSC.RunAsNonRoot
	}
	user := containerSC.RunAsUser
	if user == nil {
		user = podSC.RunAsUser
	}
	if user != nil && *user == 0 {
		return true
	}
	if nonRoot != nil && *nonRoot {
		return false
	}
	if user != nil && *user > 0 {
		return false
	}
	return true
}
