package clusters

// Bornes du profil, alignées sur celles de l'agent (devzone-agent #28).
const (
	maxProfileItems = 32
	maxProfileName  = 253
)

// Profile est le profil du cluster rapporté par l'agent dès sa connexion (#102) :
// distribution, ressources allouables, stockage, ingress et outils déjà en place.
type Profile struct {
	Distribution   string         `json:"distribution"`
	Architectures  []string       `json:"architectures"`
	Allocatable    Resources      `json:"allocatable"`
	StorageClasses []StorageClass `json:"storageClasses"`
	IngressClasses []IngressClass `json:"ingressClasses"`
	Tools          Tools          `json:"tools"`
}

// Resources : total allouable sur l'ensemble des nœuds.
type Resources struct {
	CPUMillicores int64 `json:"cpuMillicores"`
	MemoryBytes   int64 `json:"memoryBytes"`
}

// StorageClass : nom, fournisseur et classe par défaut.
type StorageClass struct {
	Name        string `json:"name"`
	Provisioner string `json:"provisioner"`
	Default     bool   `json:"default"`
}

// IngressClass : nom et contrôleur.
type IngressClass struct {
	Name       string `json:"name"`
	Controller string `json:"controller"`
}

// Tools : outils du socle déjà présents dans le cluster.
type Tools struct {
	ArgoCD      bool `json:"argocd"`
	CertManager bool `json:"certManager"`
	Traefik     bool `json:"traefik"`
}

// validProfile borne un profil : listes, noms et ressources hors bornes le rendent invalide.
func validProfile(p *Profile) bool {
	if p == nil {
		return true
	}
	if len(p.Distribution) > maxFieldLen || len(p.Architectures) > maxProfileItems ||
		len(p.StorageClasses) > maxProfileItems || len(p.IngressClasses) > maxProfileItems {
		return false
	}
	if p.Allocatable.CPUMillicores < 0 || p.Allocatable.MemoryBytes < 0 {
		return false
	}
	for _, a := range p.Architectures {
		if len(a) > maxFieldLen {
			return false
		}
	}
	for _, s := range p.StorageClasses {
		if len(s.Name) > maxProfileName || len(s.Provisioner) > maxProfileName {
			return false
		}
	}
	for _, i := range p.IngressClasses {
		if len(i.Name) > maxProfileName || len(i.Controller) > maxProfileName {
			return false
		}
	}
	return true
}
