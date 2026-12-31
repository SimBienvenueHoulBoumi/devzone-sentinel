package members

import "github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/clusters"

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

// coreAccess : rôles de la console et d'Argo CD, toujours en place. Les autres viennent du catalogue de l'agent ; un
// rôle inconnu des deux reste proposé, sans service ni niveau.
var coreAccess = map[string]struct {
	service, title string
	level          Level
}{
	"portal":       {"console", "Console", LevelUse},
	SuperadminRole: {"console", "Console", LevelAdminister},
	"argocd-read":  {"argocd", "Argo CD", LevelRead},
	"argocd-admin": {"argocd", "Argo CD", LevelAdminister},
}

// Describe dit ce que chaque rôle ouvre. installed : modules en place ; nil quand aucun agent ne l'a encore dit, et
// rien n'est alors affirmé.
func Describe(roles []Role, catalog []clusters.Module, installed map[string]bool) {
	for i := range roles {
		r := &roles[i]
		if a, ok := coreAccess[r.Key]; ok {
			r.Service, r.Level, r.ServiceTitle = a.service, a.level, &clusters.Text{FR: a.title, EN: a.title}
			continue
		}
		for _, m := range catalog {
			for _, role := range m.Roles {
				if role.Key != r.Key {
					continue
				}
				r.Service, r.Level, r.ServiceTitle = m.Name, Level(role.Level), &m.Title
				// Une pièce de la plateforme peut être installée sans que l'agent la rapporte.
				if m.Service && installed != nil {
					here := installed[m.Name]
					r.Installed = &here
				}
			}
		}
	}
}
