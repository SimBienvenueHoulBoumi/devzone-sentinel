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
	// Connection : comment une application joint le module ; absent d'un service qui s'ouvre dans un navigateur.
	Connection *Connection `json:"connection,omitempty"`
}

// Connection : accès d'une application à un service. Jamais de mot de passe : {password} tient sa place.
type Connection struct {
	Host string `json:"host"`
	Port int64  `json:"port"`
	// Service et LocalPort : Service à joindre par « kubectl port-forward », et port à transférer.
	Service   string `json:"service"`
	LocalPort int64  `json:"localPort"`
	Username  string `json:"username"`
	// PasswordKey : clé du mot de passe dans le Secret du module.
	PasswordKey string `json:"passwordKey"`
	Database    string `json:"database,omitempty"`
	// Env : variables d'environnement d'une application ; la console y remplace {host}, {port} et {password}.
	Env []EnvVar `json:"env"`
}

// EnvVar : variable d'environnement proposée.
type EnvVar struct {
	Name  string `json:"name"`
	Value string `json:"value"`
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
	// dnsName, plainWord, envName, envValue : bornes d'un accès. Pourquoi strict : la console les met dans des commandes
	// que l'utilisateur copie ; ni espace, ni guillemet, ni rien qu'un terminal interprète.
	dnsName    = regexp.MustCompile(`^[a-z0-9]([-a-z0-9.]{0,251}[a-z0-9])?$`)
	plainWord  = regexp.MustCompile(`^[A-Za-z0-9][-A-Za-z0-9_.]{0,62}$`)
	envName    = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,62}$`)
	envValue   = regexp.MustCompile(`^[-A-Za-z0-9_.:/?=&@{}+,]{1,512}$`)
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
			(m.Secret != "" && (len(m.Secret) > maxCatalogText || !secretName.MatchString(m.Secret))) || !validConnection(m) {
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

// validConnection : absent, ou complet et sans rien qu'un terminal interprète ; le mot de passe se lit dans le Secret.
func validConnection(m Module) bool {
	c := m.Connection
	if c == nil {
		return true
	}
	port := func(p int64) bool { return p > 0 && p < 65536 }
	return m.Secret != "" && dnsName.MatchString(c.Host) && kubeName.MatchString(c.Service) && port(c.Port) && port(c.LocalPort) &&
		plainWord.MatchString(c.Username) && plainWord.MatchString(c.PasswordKey) && (c.Database == "" || plainWord.MatchString(c.Database)) &&
		len(c.Env) <= maxCatalogList && !slices.ContainsFunc(c.Env, func(e EnvVar) bool { return !envName.MatchString(e.Name) || !envValue.MatchString(e.Value) })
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
