package config

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/updates"
)

// Config holds sentinel settings loaded from environment variables.
// Defaults match the design (docs/conception.md).
type Config struct {
	// NotReadyAfter is how long an unready app must stay unready before being considered in error.
	NotReadyAfter time.Duration
	// RepairAfter is how long an app must stay in error before a repair is attempted.
	RepairAfter time.Duration
	// RepairMaxPerHour is the max repairs per app per hour (0 disables repairs).
	RepairMaxPerHour int
	// DryRun decides and logs without mutating the cluster.
	DryRun bool
	// ListenAddr is the HTTP listen address (e.g. ":8080").
	ListenAddr string
	// GroupsHeader is the HTTP header carrying auth middleware groups.
	GroupsHeader string
	// MetricsInterval is the period between two collections of node and pod usage.
	MetricsInterval time.Duration
	// MetricsRetention is the window kept in memory and in the snapshot.
	MetricsRetention time.Duration
	// MetricsDir is where the metrics snapshot is persisted; empty disables persistence.
	MetricsDir string
	// SaturationPercent is the node CPU or memory level (percent of allocatable) above which a node is saturated.
	SaturationPercent float64
	// SaturationSamples is how many consecutive samples must exceed SaturationPercent before saturation_start.
	SaturationSamples int
	// EventsToken is the bearer token probes must present to POST /api/events; empty disables the route.
	EventsToken string
	// DeployGitLabURL est l'URL de base de GitLab pour les écritures de déploiement ; vide désactive l'écriture.
	DeployGitLabURL string
	// DeployProject est le projet GitLab (« groupe/projet ») qui reçoit les values.yaml.
	DeployProject string
	// DeployTokenFile est le fichier qui contient le jeton GitLab ; jamais le jeton lui-même.
	DeployTokenFile string
	// DeployRegistry est le préfixe obligatoire des images déployées, terminé par « / » ; vide, aucun registre n'est réglé et tout déploiement est refusé.
	DeployRegistry string
	// DeployNamespaces liste les namespaces cibles autorisés.
	DeployNamespaces []string
	// DeployRoles liste les rôles SSO pouvant porter une application.
	DeployRoles []string
	// DeployDomain est le domaine des hosts d'application (<name>.<domaine>).
	DeployDomain string
	// ClusterName est le nom logique du cluster affiché par la console.
	ClusterName string
	// ActivityRetentionDays est le délai initial de conservation des activités résolues (0 : ne jamais supprimer),
	// tant que la ConfigMap de réglages ne fixe pas activity.retentionDays.
	ActivityRetentionDays int
	// ActivityPruneInterval est la période du ménage de l'activité.
	ActivityPruneInterval time.Duration
	// ReleaseConfigMap : ConfigMap des versions disponibles, déposée par l'installeur (#220).
	ReleaseConfigMap string
	// UpdateCheckURL : versions publiées, relues chaque jour ; vide, la console ne les cherche pas.
	UpdateCheckURL string
	// ConsoleDeployment et WebDeployment : déploiements de la console et de son interface ; leur conteneur porte le
	// même nom (manifeste devzonectl console install).
	ConsoleDeployment string
	WebDeployment     string
	// AgentSigningKeyFile is the file holding the Ed25519 seed (base64url) for signed instructions; empty disables them.
	AgentSigningKeyFile string
}

// Load reads configuration from environment variables.
// An absent or empty variable keeps its default value.
func Load() (Config, error) {
	cfg := Config{
		NotReadyAfter:     10 * time.Minute,
		RepairAfter:       10 * time.Minute,
		RepairMaxPerHour:  3,
		DryRun:            false,
		ListenAddr:        ":8080",
		GroupsHeader:      "X-Auth-Request-Groups",
		MetricsInterval:   30 * time.Second,
		MetricsRetention:  24 * time.Hour,
		SaturationPercent: 90,
		SaturationSamples: 3,
		// Une semaine : au-delà, une activité résolue n'apporte plus rien (choix de l'utilisateur, réglable).
		ActivityRetentionDays: 7,
		ActivityPruneInterval: time.Hour,
		DeployNamespaces:      []string{"devzone-apps"},
		DeployRoles:           []string{"portal"},
		DeployDomain:          "devzone.internal",
		ClusterName:           "devzone",
		ReleaseConfigMap:      "devzone-release",
		UpdateCheckURL:        updates.DefaultURL,
		ConsoleDeployment:     "sentinel",
		WebDeployment:         "sentinel-web",
	}

	var err error
	if cfg.NotReadyAfter, err = durationEnv("NOT_READY_AFTER", cfg.NotReadyAfter); err != nil {
		return Config{}, err
	}
	if cfg.RepairAfter, err = durationEnv("REPAIR_AFTER", cfg.RepairAfter); err != nil {
		return Config{}, err
	}
	if cfg.RepairMaxPerHour, err = intEnv("REPAIR_MAX_PER_HOUR", cfg.RepairMaxPerHour); err != nil {
		return Config{}, err
	}
	if cfg.RepairMaxPerHour < 0 {
		return Config{}, fmt.Errorf("REPAIR_MAX_PER_HOUR must be >= 0, got %d", cfg.RepairMaxPerHour)
	}
	if cfg.DryRun, err = boolEnv("DRY_RUN", cfg.DryRun); err != nil {
		return Config{}, err
	}
	if v := os.Getenv("RELEASE_CONFIGMAP"); v != "" {
		cfg.ReleaseConfigMap = v
	}
	switch v := os.Getenv("UPDATE_CHECK_URL"); {
	case v == "off":
		cfg.UpdateCheckURL = ""
	case strings.HasPrefix(v, "https://"):
		cfg.UpdateCheckURL = v
	case v != "":
		return Config{}, fmt.Errorf("UPDATE_CHECK_URL must be off or an https address, got %q", v)
	}
	if v := os.Getenv("CONSOLE_DEPLOYMENT"); v != "" {
		cfg.ConsoleDeployment = v
	}
	if v := os.Getenv("WEB_DEPLOYMENT"); v != "" {
		cfg.WebDeployment = v
	}
	if v := os.Getenv("LISTEN_ADDR"); v != "" {
		cfg.ListenAddr = v
	}
	if v := os.Getenv("GROUPS_HEADER"); v != "" {
		cfg.GroupsHeader = v
	}
	if cfg.MetricsInterval, err = durationEnv("METRICS_INTERVAL", cfg.MetricsInterval); err != nil {
		return Config{}, err
	}
	if cfg.MetricsInterval <= 0 {
		return Config{}, fmt.Errorf("METRICS_INTERVAL must be > 0, got %s", cfg.MetricsInterval)
	}
	if cfg.MetricsRetention, err = durationEnv("METRICS_RETENTION", cfg.MetricsRetention); err != nil {
		return Config{}, err
	}
	// La fenêtre doit contenir au moins une collecte, sinon la série est toujours vide.
	if cfg.MetricsRetention < cfg.MetricsInterval {
		return Config{}, fmt.Errorf("METRICS_RETENTION (%s) must be >= METRICS_INTERVAL (%s)", cfg.MetricsRetention, cfg.MetricsInterval)
	}
	if v := os.Getenv("METRICS_DIR"); v != "" {
		cfg.MetricsDir = v
	}
	if cfg.SaturationPercent, err = floatEnv("SATURATION_PERCENT", cfg.SaturationPercent); err != nil {
		return Config{}, err
	}
	// Au-delà de 100 % de l'allouable, le seuil ne serait jamais atteint : c'est une erreur de réglage.
	if cfg.SaturationPercent <= 0 || cfg.SaturationPercent > 100 {
		return Config{}, fmt.Errorf("SATURATION_PERCENT must be in (0, 100], got %g", cfg.SaturationPercent)
	}
	if cfg.SaturationSamples, err = intEnv("SATURATION_SAMPLES", cfg.SaturationSamples); err != nil {
		return Config{}, err
	}
	if cfg.SaturationSamples < 1 {
		return Config{}, fmt.Errorf("SATURATION_SAMPLES must be >= 1, got %d", cfg.SaturationSamples)
	}
	// Le jeton vient d'un secret : il n'est jamais journalisé, seulement lu ici.
	if cfg.ActivityRetentionDays, err = intEnv("ACTIVITY_RETENTION_DAYS", cfg.ActivityRetentionDays); err != nil {
		return Config{}, err
	}
	if cfg.ActivityPruneInterval, err = durationEnv("ACTIVITY_PRUNE_INTERVAL", cfg.ActivityPruneInterval); err != nil {
		return Config{}, err
	}
	// Pourquoi refuser : un intervalle nul ferait paniquer le ménage au démarrage, un délai négatif n'a pas de sens.
	if cfg.ActivityPruneInterval <= 0 {
		return Config{}, fmt.Errorf("ACTIVITY_PRUNE_INTERVAL: must be positive, got %s", cfg.ActivityPruneInterval)
	}
	if cfg.ActivityRetentionDays < 0 {
		return Config{}, fmt.Errorf("ACTIVITY_RETENTION_DAYS: must be 0 or more, got %d", cfg.ActivityRetentionDays)
	}
	cfg.EventsToken = os.Getenv("EVENTS_TOKEN")
	// The key is read only at startup by main; here only its location is configured.
	cfg.AgentSigningKeyFile = os.Getenv("AGENT_SIGNING_KEY_FILE")

	// Déploiement : le jeton GitLab n'est lu qu'à l'écriture (fichier), seule sa position est configurée ici.
	cfg.DeployGitLabURL = os.Getenv("DEPLOY_GITLAB_URL")
	cfg.DeployProject = os.Getenv("DEPLOY_PROJECT")
	cfg.DeployTokenFile = os.Getenv("DEPLOY_TOKEN_FILE")
	if v := os.Getenv("DEPLOY_REGISTRY"); v != "" {
		cfg.DeployRegistry = v
	}
	// Sans « / » final, le préfixe « harbor.devzone.internal » laisserait passer « harbor.devzone.internal.evil/… ».
	if cfg.DeployRegistry != "" && !strings.HasSuffix(cfg.DeployRegistry, "/") {
		cfg.DeployRegistry += "/"
	}
	if v := listEnv("DEPLOY_NAMESPACES"); v != nil {
		cfg.DeployNamespaces = v
	}
	if v := listEnv("DEPLOY_ROLES"); v != nil {
		cfg.DeployRoles = v
	}
	if v := os.Getenv("DEPLOY_DOMAIN"); v != "" {
		cfg.DeployDomain = v
	}
	if v := os.Getenv("CLUSTER_NAME"); v != "" {
		cfg.ClusterName = v
	}

	return cfg, nil
}

// listEnv lit une liste séparée par des virgules ; espaces ignorés, entrées vides retirées.
// Absente ou vide, elle renvoie nil pour que la valeur par défaut soit gardée.
func listEnv(key string) []string {
	var out []string
	for _, part := range strings.Split(os.Getenv(key), ",") {
		if v := strings.TrimSpace(part); v != "" {
			out = append(out, v)
		}
	}
	return out
}

// floatEnv lit une variable décimale ; absente ou vide, la valeur par défaut est gardée.
func floatEnv(key string, def float64) (float64, error) {
	v := os.Getenv(key)
	if v == "" {
		return def, nil
	}
	f, err := strconv.ParseFloat(v, 64)
	if err != nil {
		return 0, fmt.Errorf("%s: invalid number %q: %w", key, v, err)
	}
	return f, nil
}

func durationEnv(key string, def time.Duration) (time.Duration, error) {
	v := os.Getenv(key)
	if v == "" {
		return def, nil
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		return 0, fmt.Errorf("%s: invalid duration %q: %w", key, v, err)
	}
	return d, nil
}

func intEnv(key string, def int) (int, error) {
	v := os.Getenv(key)
	if v == "" {
		return def, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return 0, fmt.Errorf("%s: invalid integer %q: %w", key, v, err)
	}
	return n, nil
}

func boolEnv(key string, def bool) (bool, error) {
	v := os.Getenv(key)
	if v == "" {
		return def, nil
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		return false, fmt.Errorf("%s: invalid boolean %q: %w", key, v, err)
	}
	return b, nil
}
