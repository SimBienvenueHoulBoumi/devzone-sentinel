// Package settings gère les réglages modifiables depuis la console : dépôt GitOps, registre, mode de réparation
// et jeton GitLab. Les réglages non secrets vivent dans une ConfigMap, le jeton dans un Secret ; les valeurs
// d'environnement ne servent que de valeurs initiales.
package settings

import (
	"net/url"
	"strconv"
	"strings"

	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/config"
)

const (
	// ConfigMapName et SecretName sont les noms par défaut ; SETTINGS_CONFIGMAP et SETTINGS_SECRET les remplacent.
	ConfigMapName = "sentinel-settings"
	SecretName    = "sentinel-secrets"
	// TokenKey est la clé du Secret qui porte le jeton GitLab.
	TokenKey = "gitlab-token"
	// TokenHostKey est la clé du Secret qui porte l'hôte où le jeton a été saisi : le jeton ne sert que vers cet hôte.
	TokenHostKey = "gitlab-token-host"

	// Clés de la ConfigMap : un contrat partagé avec l'infrastructure (Ansible), à ne pas renommer.
	KeyGitOpsURL     = "gitops.url"
	KeyGitOpsProject = "gitops.project"
	KeyGitOpsBranch  = "gitops.branch"
	KeyRegistryURL   = "registry.url"
	KeyRegistryProj  = "registry.project"
	KeyRepairMode    = "repair.mode"
	// KeyActivityRetention est le délai de conservation des activités résolues, en jours (0 : ne jamais supprimer).
	KeyActivityRetention = "activity.retentionDays"

	// ModeOff, ModeDryRun et ModeActive sont les seules valeurs admises pour repair.mode ; ModeOff arrête toute action,
	// même demandée à la main.
	ModeOff    = "off"
	ModeDryRun = "dry-run"
	ModeActive = "active"

	// DefaultBranch est la branche des déploiements quand aucune n'est configurée.
	DefaultBranch = "main"
)

// Keys liste les clés de la ConfigMap, dans l'ordre d'affichage et de validation.
var Keys = []string{KeyGitOpsURL, KeyGitOpsProject, KeyGitOpsBranch, KeyRegistryURL, KeyRegistryProj, KeyRepairMode, KeyActivityRetention}

// Settings est l'état effectif des réglages non secrets.
type Settings struct {
	GitOps   GitOps
	Registry Registry
	Repair   Repair
	Activity Activity
}

// GitOps désigne le dépôt des déploiements.
type GitOps struct {
	URL     string
	Project string
	Branch  string
}

// Registry désigne le registre d'images (Harbor) et son projet.
type Registry struct {
	URL     string
	Project string
}

// Repair porte le mode de réparation : dry-run (aucune mutation) ou active.
type Repair struct {
	Mode string
}

// Activity porte le délai de conservation des activités résolues.
// Pourquoi un réglage : l'utilisateur doit pouvoir allonger le délai ou ne jamais supprimer.
type Activity struct {
	RetentionDays int
}

// FromEnv construit les valeurs initiales à partir de la configuration d'environnement.
// Pourquoi : tant que la ConfigMap n'existe pas, le comportement reste celui des variables DEPLOY_* et DRY_RUN.
func FromEnv(cfg config.Config) Settings {
	s := Settings{
		GitOps:   GitOps{URL: cfg.DeployGitLabURL, Project: cfg.DeployProject, Branch: DefaultBranch},
		Repair:   Repair{Mode: ModeActive},
		Activity: Activity{RetentionDays: cfg.ActivityRetentionDays},
	}
	// DEPLOY_REGISTRY vaut « hôte/projet/ » ou « hôte/ » : on le découpe pour obtenir l'URL et le projet.
	host, project, _ := strings.Cut(strings.TrimSuffix(cfg.DeployRegistry, "/"), "/")
	if host != "" {
		s.Registry = Registry{URL: "https://" + host, Project: project}
	}
	if cfg.DryRun {
		s.Repair.Mode = ModeDryRun
	}
	return s
}

// ParseHosts découpe la liste SETTINGS_ALLOWED_HOSTS (séparée par des virgules) en hôtes en minuscules, sans vides.
func ParseHosts(raw string) []string {
	var out []string
	for _, h := range strings.Split(raw, ",") {
		if h = strings.ToLower(strings.TrimSpace(h)); h != "" {
			out = append(out, h)
		}
	}
	return out
}

// RegistryPrefix renvoie le préfixe obligatoire des images : « <hôte de registry.url>/<registry.project>/ ».
// Vide si l'URL du registre n'est pas réglée : aucune image n'est alors acceptée.
func (r Registry) RegistryPrefix() string {
	u, err := url.Parse(r.URL)
	if err != nil || u.Host == "" {
		return ""
	}
	if r.Project == "" {
		return u.Host + "/"
	}
	return u.Host + "/" + r.Project + "/"
}

// RegistryPrefix renvoie le préfixe d'image validé par l'API de déploiement.
func (s Settings) RegistryPrefix() string {
	return s.Registry.RegistryPrefix()
}

// DryRun indique si la réparation doit rester en mode prudent. Tout mode autre que « active » est prudent.
func (s Settings) DryRun() bool {
	return s.Repair.Mode != ModeActive
}

// set applique une valeur à la clé du contrat. Une clé inconnue est ignorée.
func (s *Settings) set(key, value string) {
	switch key {
	case KeyGitOpsURL:
		s.GitOps.URL = value
	case KeyGitOpsProject:
		s.GitOps.Project = value
	case KeyGitOpsBranch:
		s.GitOps.Branch = value
	case KeyRegistryURL:
		s.Registry.URL = value
	case KeyRegistryProj:
		s.Registry.Project = value
	case KeyRepairMode:
		s.Repair.Mode = value
	case KeyActivityRetention:
		// La valeur a déjà été validée (entier borné) avant d'arriver ici.
		if n, err := strconv.Atoi(value); err == nil {
			s.Activity.RetentionDays = n
		}
	}
}
