package clusters

import (
	_ "embed"
	"encoding/json"
	"net/url"
	"regexp"
	"slices"
	"strings"
)

// legacyCatalog : catalogue des agents qui n'envoient pas encore le leur (avant v0.40.0), copie figée de celui de
// cette version. À supprimer avec leur prise en charge ; ne pas le compléter.
//
//go:embed legacy_catalog.json
var legacyFile []byte

var legacyCatalog = mustCatalog(legacyFile)

func mustCatalog(raw []byte) []Module {
	var c []Module
	if err := json.Unmarshal(raw, &c); err != nil || !validCatalog(c) {
		panic("legacy_catalog.json is invalid")
	}
	return c
}

// Text : phrase dans les langues de la console.
type Text struct {
	FR string `json:"fr"`
	EN string `json:"en"`
}

// ModuleRole : rôle Zitadel qui ouvre un module, et ce qu'il permet (read, use, administer).
type ModuleRole struct {
	Key   string `json:"key"`
	Level string `json:"level"`
}

// Module : un module du catalogue de l'agent, dans son ordre d'installation. L'agent porte les charts et leurs
// versions ; la plateforme ne choisit que des noms.
type Module struct {
	Name  string `json:"name"`
	Title Text   `json:"title"`
	About Text   `json:"about"`
	// Service : outil destiné aux utilisateurs ; sinon pièce de la plateforme. Offered : proposé à l'installation.
	Service bool `json:"service"`
	Offered bool `json:"offered"`
	// Entry : adresse interne. Secret : accès d'administration (namespace/nom), jamais lus par la plateforme.
	Entry  string       `json:"entry,omitempty"`
	Secret string       `json:"secret,omitempty"`
	Roles  []ModuleRole `json:"roles,omitempty"`
	// Namespace où le module tourne.
	Namespace   string `json:"namespace"`
	MemoryBytes int64  `json:"memoryBytes"`
	// Requires : modules à choisir avec celui-ci (l'agent refuse sinon).
	Requires []string `json:"requires"`
	// CanSleep : le module peut s'endormir quand il ne sert pas ; absent d'un agent plus ancien.
	CanSleep bool `json:"canSleep,omitempty"`
	// NeedsDomain : le module publie une adresse sous le domaine de la demande.
	NeedsDomain bool `json:"needsDomain"`
	// NeedsIssuer : le module exige l'émetteur autosigné (il vérifie Zitadel avec la CA de son certificat).
	NeedsIssuer bool `json:"needsIssuer"`
}

// CatalogOrLegacy renvoie le catalogue envoyé par l'agent, ou celui des agents plus anciens.
func (b *Base) CatalogOrLegacy() []Module {
	if b == nil || len(b.Catalog) == 0 {
		return legacyCatalog
	}
	return b.Catalog
}

// Bornes du catalogue.
const (
	maxCatalogText = 512
	maxCatalogList = 16
	maxModuleName  = 63
)

var (
	// kubeName : nom de module, de namespace ou de rôle. Pourquoi strict : les noms de modules entrent dans les
	// paramètres signés, et le Secret dans une commande que l'utilisateur copie.
	kubeName   = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`)
	secretName = regexp.MustCompile(`^[a-z0-9][-a-z0-9]*/[a-z0-9][-a-z0-9.]*$`)
	roleLevels = map[string]bool{"read": true, "use": true, "administer": true}
)

// validCatalog refuse un catalogue trop long, mal nommé, en double ou dont une dépendance manque.
func validCatalog(c []Module) bool {
	if len(c) > maxBaseModules {
		return false
	}
	name := func(s string) bool { return len(s) <= maxModuleName && kubeName.MatchString(s) }
	seen := map[string]bool{}
	for _, m := range c {
		if !name(m.Name) || !name(m.Namespace) || seen[m.Name] || m.MemoryBytes < 0 ||
			len(m.Roles) > maxCatalogList || len(m.Requires) > maxCatalogList || !validEntry(m.Entry) ||
			(m.Secret != "" && (len(m.Secret) > maxCatalogText || !secretName.MatchString(m.Secret))) {
			return false
		}
		for _, text := range []string{m.Title.FR, m.Title.EN, m.About.FR, m.About.EN} {
			if text == "" || len(text) > maxCatalogText {
				return false
			}
		}
		for _, r := range m.Roles {
			if !name(r.Key) || !roleLevels[r.Level] {
				return false
			}
		}
		seen[m.Name] = true
	}
	for _, m := range c {
		if slices.ContainsFunc(m.Requires, func(dep string) bool { return !seen[dep] }) {
			return false
		}
	}
	return true
}

// validEntry : vide, ou adresse http(s) avec un hôte, sans identifiants.
func validEntry(raw string) bool {
	if raw == "" {
		return true
	}
	u, err := url.Parse(raw)
	return err == nil && len(raw) <= maxCatalogText && (u.Scheme == "http" || u.Scheme == "https") && u.Host != "" && u.User == nil
}

// Part : ce qu'une charge du cluster est pour l'utilisateur.
type Part string

const (
	// PartApplication : déployée par l'utilisateur.
	PartApplication Part = "application"
	// PartService : service installé depuis la console.
	PartService Part = "service"
	// PartPlatform : pièce de la plateforme ou de Kubernetes.
	PartPlatform Part = "platform"
)

// PartOf classe un namespace : ceux des déploiements d'abord, puis ceux du catalogue et de la plateforme.
func PartOf(namespace string, catalog []Module, deployments []string) Part {
	if slices.Contains(deployments, namespace) {
		return PartApplication
	}
	for _, m := range catalog {
		if m.Namespace == namespace {
			if m.Service {
				return PartService
			}
			return PartPlatform
		}
	}
	if namespace == "argocd" || strings.HasPrefix(namespace, "kube-") || strings.HasPrefix(namespace, "devzone-") {
		return PartPlatform
	}
	return PartApplication
}
