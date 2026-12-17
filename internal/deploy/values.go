package deploy

import (
	"fmt"

	"sigs.k8s.io/yaml"
)

// valuesFile est le contenu de apps/<namespace>/<name>/values.yaml, lu par l'ApplicationSet Argo CD.
// Pourquoi une struct et non une map : l'ordre des champs reste fixe, donc le fichier est déterministe d'un commit à l'autre.
type valuesFile struct {
	Image     string          `json:"image"`
	Port      int             `json:"port"`
	Replicas  int             `json:"replicas"`
	Role      string          `json:"role"`
	Resources valuesResources `json:"resources"`
	Host      string          `json:"host"`
}

// valuesResources reprend les ressources demandées dans le values.yaml.
type valuesResources struct {
	CPU    string `json:"cpu"`
	Memory string `json:"memory"`
}

// ValuesPath renvoie le chemin Git du values.yaml d'une application.
func ValuesPath(namespace, name string) string {
	return fmt.Sprintf("apps/%s/%s/values.yaml", namespace, name)
}

// RenderValues produit le values.yaml d'une demande validée.
// Le host suit la forme <name>.<domain> ; le domaine vient de DEPLOY_DOMAIN.
func RenderValues(req Request, domain string) ([]byte, error) {
	return yaml.Marshal(valuesFile{
		Image:    req.Image,
		Port:     req.Port,
		Replicas: req.Replicas,
		Role:     req.Role,
		Resources: valuesResources{
			CPU:    req.Resources.CPU,
			Memory: req.Resources.Memory,
		},
		Host: req.Name + "." + domain,
	})
}
