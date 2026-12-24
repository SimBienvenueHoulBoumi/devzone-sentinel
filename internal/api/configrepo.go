package api

import (
	"net/url"
	"path"
	"regexp"
	"strings"
)

// configRepoBody est le dépôt de configuration que suivra Argo CD sur le cluster (devzone-agent #70).
// Aucun identifiant : un dépôt privé reçoit le sien sur le poste de l'utilisateur, jamais par la console.
type configRepoBody struct {
	URL    string `json:"url"`
	Branch string `json:"branch,omitempty"`
	Path   string `json:"path,omitempty"`
}

var (
	// Caractères sûrs dans une commande shell copiée telle quelle : aucun guillemet, espace ni métacaractère.
	repoURLCharsRe = regexp.MustCompile(`^[A-Za-z0-9._~:/@%+-]{1,512}$`)
	repoScpLikeRe  = regexp.MustCompile(`^[A-Za-z0-9._-]+@[A-Za-z0-9.-]+:[A-Za-z0-9._/~-]+$`)
	repoBranchRe   = regexp.MustCompile(`^[A-Za-z0-9._/-]{1,255}$`)
	repoPathRe     = regexp.MustCompile(`^[A-Za-z0-9._/-]{1,255}$`)
)

// validConfigRepo applique les règles de devzonectl (https, ssh:// ou utilisateur@hôte:chemin ; branche sûre ;
// chemin relatif qui reste dans le dépôt), pour qu'une commande générée ne soit jamais refusée par l'outil.
func validConfigRepo(r configRepoBody) bool {
	if !repoURLCharsRe.MatchString(r.URL) {
		return false
	}
	if !repoScpLikeRe.MatchString(r.URL) {
		u, err := url.Parse(r.URL)
		if err != nil || (u.Scheme != "https" && u.Scheme != "ssh") || u.Host == "" || u.Path == "" || u.Path == "/" {
			return false
		}
	}
	if r.Branch != "" && (!repoBranchRe.MatchString(r.Branch) || strings.Contains(r.Branch, "..")) {
		return false
	}
	if r.Path != "" {
		clean := path.Clean(r.Path)
		if !repoPathRe.MatchString(r.Path) || path.IsAbs(r.Path) || clean == ".." || strings.HasPrefix(clean, "../") {
			return false
		}
	}
	return true
}

// installCommand : commande d'installation de l'agent. L'opt-in au bootstrap est toujours présent : Argo CD,
// qui installe ensuite chaque service, est posé dès la connexion du cluster.
func installCommand(platformURL, token string, repo *configRepoBody) string {
	var b strings.Builder
	b.WriteString("devzonectl agent install --platform " + platformURL + " --token " + token + " --allow-bootstrap")
	if repo != nil {
		b.WriteString(" --config-repo " + repo.URL)
		if repo.Branch != "" {
			b.WriteString(" --config-branch " + repo.Branch)
		}
		if repo.Path != "" {
			b.WriteString(" --config-path " + repo.Path)
		}
	}
	return b.String()
}
