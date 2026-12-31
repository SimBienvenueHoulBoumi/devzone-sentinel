// Package deploy gère les déploiements d'applications : validation d'une demande,
// rendu du values.yaml, écriture dans Git (GitLab) et lecture de l'état (Argo CD, cluster).
package deploy

import (
	"regexp"
	"strings"

	"k8s.io/apimachinery/pkg/api/resource"
)

const (
	// nameMaxLen borne le nom d'un déploiement : il entre dans le host et dans les noms Kubernetes.
	nameMaxLen = 40
	// maxReplicas et maxPort bornent les valeurs numériques de la demande.
	maxReplicas = 5
	maxPort     = 65535
	// latestTag est refusé : un tag mobile rend le déploiement non reproductible.
	latestTag = "latest"
	// maxCPU et maxMemory bornent les ressources qu'une application peut demander.
	maxCPU    = "2"
	maxMemory = "2Gi"
)

// dns1123Label valide un nom DNS-1123 (minuscules, chiffres et tirets, sans tiret en bordure).
var dns1123Label = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`)

// imageTag valide la partie « chemin:tag » d'une image, après le préfixe du registre.
// Pourquoi une regex stricte : l'image finit dans le values.yaml, il ne doit pas contenir d'espace ni de caractère exotique.
var imageTag = regexp.MustCompile(`^[a-z0-9][a-z0-9._/-]*:[A-Za-z0-9_][A-Za-z0-9_.-]{0,127}$`)

// Request est la demande de déploiement reçue par POST /api/deployments.
type Request struct {
	Namespace string    `json:"namespace"`
	Name      string    `json:"name"`
	Image     string    `json:"image"`
	Port      int       `json:"port"`
	Replicas  int       `json:"replicas"`
	Role      string    `json:"role"`
	Resources Resources `json:"resources"`
}

// Resources regroupe les ressources demandées, au format Kubernetes (« 500m », « 1Gi »).
type Resources struct {
	CPU    string `json:"cpu"`
	Memory string `json:"memory"`
}

// Options regroupe les règles de validation, issues de la configuration.
type Options struct {
	// Registry est le préfixe obligatoire des images (ex. « harbor.devzone.internal/ »).
	Registry string
	// Namespaces liste les namespaces autorisés comme cible.
	Namespaces []string
	// Roles liste les rôles SSO pouvant porter une application.
	Roles []string
}

// FieldError décrit un champ refusé par la validation.
type FieldError struct {
	Field   string `json:"field"`
	Message string `json:"message"`
}

// Validate contrôle la demande et renvoie une erreur par champ fautif ; nil si la demande est valide.
// Pourquoi une liste et non une seule erreur : la console affiche tous les champs à corriger d'un coup.
func Validate(req Request, opt Options) []FieldError {
	errs := CheckTarget(req.Namespace, req.Name, opt)
	add := func(field, msg string) { errs = append(errs, FieldError{Field: field, Message: msg}) }

	validateImage(req.Image, opt.Registry, add)
	if req.Port < 1 || req.Port > maxPort {
		add("port", "port expected between 1 and 65535")
	}
	if !contains(opt.Roles, req.Role) {
		add("role", "unknown role")
	}
	if req.Replicas < 1 || req.Replicas > maxReplicas {
		add("replicas", "replicas expected between 1 and 5")
	}
	validateQuantity("resources.cpu", req.Resources.CPU, maxCPU, add)
	validateQuantity("resources.memory", req.Resources.Memory, maxMemory, add)

	return errs
}

// CheckTarget contrôle la cible d'un déploiement : nom DNS-1123 et namespace autorisé.
// Pourquoi exposer cette règle : DELETE n'a qu'une cible (namespace et nom) dans le chemin, il doit être contrôlé de la même façon.
func CheckTarget(namespace, name string, opt Options) []FieldError {
	var errs []FieldError
	if !dns1123Label.MatchString(name) || len(name) > nameMaxLen {
		errs = append(errs, FieldError{Field: "name", Message: "DNS-1123 name of at most 40 characters required"})
	}
	if !contains(opt.Namespaces, namespace) {
		errs = append(errs, FieldError{Field: "namespace", Message: "namespace not allowed"})
	}
	return errs
}

// validateImage vérifie le préfixe du registre et la présence d'un tag explicite différent de « latest ».
func validateImage(image, registry string, add func(field, msg string)) {
	if registry == "" {
		add("image", "no image registry is configured")
		return
	}
	rest, ok := strings.CutPrefix(image, registry)
	if !ok {
		add("image", "image outside the allowed registry")
		return
	}
	if !imageTag.MatchString(rest) {
		add("image", "image expected as <path>:<tag>")
		return
	}
	if tag := rest[strings.LastIndex(rest, ":")+1:]; tag == latestTag {
		add("image", "the latest tag is refused, use an explicit tag")
	}
}

// validateQuantity vérifie une quantité Kubernetes : strictement positive et non supérieure à max.
func validateQuantity(field, value, max string, add func(field, msg string)) {
	q, err := resource.ParseQuantity(value)
	if err != nil {
		add(field, "invalid Kubernetes quantity")
		return
	}
	if q.Sign() <= 0 {
		add(field, "quantity expected strictly positive")
		return
	}
	limit := resource.MustParse(max)
	if q.Cmp(limit) > 0 {
		add(field, "quantity above the limit of "+max)
	}
}

// contains indique si v figure dans list.
func contains(list []string, v string) bool {
	for _, s := range list {
		if s == v {
			return true
		}
	}
	return false
}
