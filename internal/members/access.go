package members

// Level : niveau d'accès qu'un rôle donne sur un service.
type Level string

const (
	// LevelRead : lecture seule.
	LevelRead Level = "read"
	// LevelUse : utilisation courante.
	LevelUse Level = "use"
	// LevelAdminister : administration du service.
	LevelAdminister Level = "administer"
)

// serviceAccess : ce qu'ouvre chaque rôle du projet de la plateforme. Les rôles viennent de devzone-agent et
// d'infra-ansible ; un rôle absent d'ici reste proposé, sans service ni niveau.
var serviceAccess = map[string]struct {
	service string
	level   Level
}{
	"portal":        {"console", LevelUse},
	SuperadminRole:  {"console", LevelAdminister},
	"gitlab-user":   {"gitlab", LevelUse},
	"grafana-user":  {"monitoring", LevelUse},
	"nexus-read":    {"nexus", LevelRead},
	"nexus":         {"nexus", LevelAdminister},
	"traefik-admin": {"traefik", LevelAdminister},
	"argocd-read":   {"argocd", LevelRead},
	"argocd-admin":  {"argocd", LevelAdminister},
}
