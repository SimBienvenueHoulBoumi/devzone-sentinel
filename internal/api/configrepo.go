package api

import (
	"net/url"
	"path"
	"regexp"
	"strings"
)

// configRepoBody est le dépôt de configuration que suivra Argo CD sur le cluster (devzone-agent #70).
// Aucun identifiant : un dépôt privé reçoit le sien sur le poste de l'utilisateur, jamais par la console ;
// seul le chemin du fichier qui le contient (CredentialFile) entre dans la commande.
type configRepoBody struct {
	URL    string `json:"url"`
	Branch string `json:"branch,omitempty"`
	Path   string `json:"path,omitempty"`
	// AppNamespaces : namespaces dont Argo CD suit aussi les Applications (devzone-agent #75).
	AppNamespaces []string `json:"appNamespaces,omitempty"`
	// Access : accès au dépôt privé, jeton (fichier) ou clé SSH ; vide pour un dépôt public.
	Access         string `json:"access,omitempty"`
	CredentialFile string `json:"credentialFile,omitempty"`
	// CredsPrefix : préfixe d'URL (propriétaire, groupe) auquel ces identifiants servent aussi (devzone-agent #85).
	CredsPrefix string `json:"credsPrefix,omitempty"`
}

// Accès à un dépôt privé.
const (
	repoAccessToken = "token"
	repoAccessSSH   = "ssh"
	// maxAppNamespaces : même borne que devzonectl.
	maxAppNamespaces = 10
)

var (
	// Caractères sûrs dans une commande shell copiée telle quelle : aucun guillemet, espace ni métacaractère.
	repoURLCharsRe = regexp.MustCompile(`^[A-Za-z0-9._~:/@%+-]{1,512}$`)
	repoScpLikeRe  = regexp.MustCompile(`^[A-Za-z0-9._-]+@[A-Za-z0-9.-]+:[A-Za-z0-9._/~-]+$`)
	repoBranchRe   = regexp.MustCompile(`^[A-Za-z0-9._/-]{1,255}$`)
	repoPathRe     = regexp.MustCompile(`^[A-Za-z0-9._/-]{1,255}$`)
	namespaceRe    = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$`)
	// Chemin sur le poste de l'utilisateur : ~ accepté (développé par le shell), rien d'autre à interpréter.
	credentialFileRe = regexp.MustCompile(`^~?[A-Za-z0-9._/-]{1,255}$`)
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
	return validAppNamespaces(r.AppNamespaces) && validAccess(r.Access, r.CredentialFile) &&
		validCredsPrefix(r.CredsPrefix, r.URL, r.Access)
}

// validCredsPrefix : même règle que devzonectl ; vide, ou un accès privé, un préfixe terminé par « / » que l'URL
// du dépôt prolonge, avec au moins un segment (propriétaire) : jamais un hôte entier.
func validCredsPrefix(prefix, repoURL, access string) bool {
	if prefix == "" {
		return true
	}
	if access == "" || !repoURLCharsRe.MatchString(prefix) || !strings.HasSuffix(prefix, "/") ||
		!strings.HasPrefix(repoURL, prefix) || len(prefix) >= len(repoURL) {
		return false
	}
	if repoScpLikeRe.MatchString(repoURL) {
		_, owner, ok := strings.Cut(prefix, ":")
		return ok && strings.Trim(owner, "/") != ""
	}
	u, err := url.Parse(prefix)
	return err == nil && (u.Scheme == "https" || u.Scheme == "ssh") && u.Host != "" && strings.Trim(u.Path, "/") != ""
}

func validAppNamespaces(namespaces []string) bool {
	if len(namespaces) > maxAppNamespaces {
		return false
	}
	seen := map[string]bool{}
	for _, ns := range namespaces {
		if !namespaceRe.MatchString(ns) || ns == "argocd" || seen[ns] {
			return false
		}
		seen[ns] = true
	}
	return true
}

// validAccess : sans accès, aucun fichier ; avec un accès (jeton ou clé SSH), le chemin de son fichier.
func validAccess(access, file string) bool {
	switch access {
	case "":
		return file == ""
	case repoAccessToken, repoAccessSSH:
		return credentialFileRe.MatchString(file) && !strings.Contains(file, "..")
	default:
		return false
	}
}

// caPin : empreinte de l'autorité de la plateforme, vide sans autorité privée.
func (h *Handler) caPin() string {
	_, fp, _ := h.platformCA()
	return fp
}

// installCommand : commande d'installation de l'agent. L'opt-in au bootstrap est toujours présent : Argo CD,
// qui installe ensuite chaque service, est posé dès la connexion du cluster. Avec une autorité privée, son
// empreinte (--ca-sha256) : devzonectl télécharge l'autorité et ne la croit que si elle correspond.
func installCommand(platformURL, token, caPin string, repo *configRepoBody) string {
	var b strings.Builder
	b.WriteString("devzonectl agent install --platform " + platformURL + " --token " + token + " --allow-bootstrap")
	if caPin != "" {
		b.WriteString(" --ca-sha256 " + caPin)
	}
	if repo != nil {
		b.WriteString(" --config-repo " + repo.URL)
		if repo.Branch != "" {
			b.WriteString(" --config-branch " + repo.Branch)
		}
		if repo.Path != "" {
			b.WriteString(" --config-path " + repo.Path)
		}
		if len(repo.AppNamespaces) > 0 {
			b.WriteString(" --config-app-namespaces " + strings.Join(repo.AppNamespaces, ","))
		}
		switch repo.Access {
		case repoAccessToken:
			b.WriteString(" --config-repo-token-file " + repo.CredentialFile)
		case repoAccessSSH:
			b.WriteString(" --config-repo-ssh-key " + repo.CredentialFile)
		}
		if repo.CredsPrefix != "" {
			b.WriteString(" --config-repo-creds-prefix " + repo.CredsPrefix)
		}
	}
	return b.String()
}
