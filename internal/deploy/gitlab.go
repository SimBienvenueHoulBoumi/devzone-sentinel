package deploy

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

var (
	// ErrUnavailable signale une écriture impossible faute de configuration : jeton absent ou illisible, GitLab non réglé (503).
	ErrUnavailable = errors.New("écriture de déploiement indisponible")
	// ErrGitLab signale un échec de l'appel GitLab ; le détail reste dans les journaux, jamais dans la réponse (502).
	ErrGitLab = errors.New("échec de l'appel GitLab")
	// ErrNotFound signale un fichier de déploiement absent (404).
	ErrNotFound = errors.New("déploiement introuvable")
)

const (
	// gitlabTimeout borne chaque appel à GitLab.
	gitlabTimeout = 10 * time.Second
	// gitlabBranch est la branche sur laquelle sont commités les values.yaml.
	gitlabBranch = "main"
	// gitlabMaxBody borne la lecture d'une réponse GitLab.
	gitlabMaxBody = 1 << 20
)

// GitLab écrit les fichiers de déploiement dans un projet GitLab, via l'API REST et un jeton personnel ou de projet.
// Pourquoi l'API et non un clone Git : aucun répertoire de travail à gérer, et chaque écriture est un commit unique.
type GitLab struct {
	baseURL   string
	project   string
	tokenFile string
	branch    string
	client    *http.Client
}

// gitlabFile est la réponse de GET /repository/files/:path (champs utiles seulement).
type gitlabFile struct {
	Content  string `json:"content"`
	Encoding string `json:"encoding"`
}

// gitlabAction est une action d'un commit : create, update ou delete.
type gitlabAction struct {
	Action   string `json:"action"`
	FilePath string `json:"file_path"`
	Content  string `json:"content,omitempty"`
}

// gitlabCommit est le corps de POST /repository/commits.
type gitlabCommit struct {
	Branch        string         `json:"branch"`
	CommitMessage string         `json:"commit_message"`
	AuthorName    string         `json:"author_name"`
	Actions       []gitlabAction `json:"actions"`
}

// NewGitLab crée le client. Le jeton est lu à chaque écriture : une rotation du secret est prise en compte sans redémarrage.
func NewGitLab(baseURL, project, tokenFile string) *GitLab {
	return &GitLab{
		baseURL:   strings.TrimRight(baseURL, "/"),
		project:   project,
		tokenFile: tokenFile,
		branch:    gitlabBranch,
		client:    &http.Client{Timeout: gitlabTimeout},
	}
}

// PutFile crée ou met à jour le fichier path par un commit. created vaut vrai pour une création.
// Un contenu identique à l'existant ne produit aucun commit : GitLab refuse un commit vide.
func (g *GitLab) PutFile(ctx context.Context, path string, content []byte, message, author string) (bool, error) {
	token, err := g.readToken()
	if err != nil {
		return false, err
	}
	exists, current, err := g.getFile(ctx, token, path)
	if err != nil {
		return false, err
	}
	if exists && bytes.Equal(current, content) {
		return false, nil
	}
	action := "create"
	if exists {
		action = "update"
	}
	err = g.commit(ctx, token, gitlabCommit{
		Branch:        g.branch,
		CommitMessage: message,
		AuthorName:    author,
		Actions: []gitlabAction{{
			Action:   action,
			FilePath: path,
			Content:  string(content),
		}},
	})
	if err != nil {
		return false, err
	}
	return !exists, nil
}

// DeleteFile supprime le fichier path par un commit. ErrNotFound si le fichier n'existe pas.
func (g *GitLab) DeleteFile(ctx context.Context, path, message, author string) error {
	token, err := g.readToken()
	if err != nil {
		return err
	}
	exists, _, err := g.getFile(ctx, token, path)
	if err != nil {
		return err
	}
	if !exists {
		return ErrNotFound
	}
	return g.commit(ctx, token, gitlabCommit{
		Branch:        g.branch,
		CommitMessage: message,
		AuthorName:    author,
		Actions:       []gitlabAction{{Action: "delete", FilePath: path}},
	})
}

// readToken lit le jeton dans son fichier. Toute absence ou erreur de lecture donne ErrUnavailable, sans détail.
// Pourquoi ne pas journaliser le chemin ni l'erreur : le jeton ne doit jamais apparaître dans les logs.
func (g *GitLab) readToken() (string, error) {
	if g.baseURL == "" || g.project == "" || g.tokenFile == "" {
		return "", ErrUnavailable
	}
	raw, err := os.ReadFile(g.tokenFile)
	if err != nil {
		return "", ErrUnavailable
	}
	token := strings.TrimSpace(string(raw))
	if token == "" {
		return "", ErrUnavailable
	}
	return token, nil
}

// getFile lit le contenu courant du fichier. Un 404 n'est pas une erreur : il signifie « à créer ».
func (g *GitLab) getFile(ctx context.Context, token, path string) (bool, []byte, error) {
	endpoint := g.projectURL() + "/repository/files/" + url.PathEscape(path) + "?ref=" + url.QueryEscape(g.branch)
	resp, err := g.do(ctx, http.MethodGet, endpoint, token, nil)
	if err != nil {
		return false, nil, err
	}
	defer resp.Body.Close()

	switch {
	case resp.StatusCode == http.StatusNotFound:
		return false, nil, nil
	case resp.StatusCode != http.StatusOK:
		return false, nil, fmt.Errorf("%w (statut %d)", ErrGitLab, resp.StatusCode)
	}
	var f gitlabFile
	if err := json.NewDecoder(io.LimitReader(resp.Body, gitlabMaxBody)).Decode(&f); err != nil {
		return false, nil, fmt.Errorf("%w (réponse illisible)", ErrGitLab)
	}
	content, err := base64.StdEncoding.DecodeString(f.Content)
	if err != nil {
		return false, nil, fmt.Errorf("%w (contenu illisible)", ErrGitLab)
	}
	return true, content, nil
}

// commit envoie un commit à GitLab ; tout statut autre que 201 est un échec.
func (g *GitLab) commit(ctx context.Context, token string, c gitlabCommit) error {
	body, err := json.Marshal(c)
	if err != nil {
		return fmt.Errorf("%w (corps invalide)", ErrGitLab)
	}
	resp, err := g.do(ctx, http.MethodPost, g.projectURL()+"/repository/commits", token, bytes.NewReader(body))
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, gitlabMaxBody))
	if resp.StatusCode != http.StatusCreated {
		return fmt.Errorf("%w (statut %d)", ErrGitLab, resp.StatusCode)
	}
	return nil
}

// do exécute une requête authentifiée par l'en-tête PRIVATE-TOKEN. Les erreurs de transport sont traduites en ErrGitLab.
func (g *GitLab) do(ctx context.Context, method, endpoint, token string, body io.Reader) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, endpoint, body)
	if err != nil {
		return nil, fmt.Errorf("%w (requête invalide)", ErrGitLab)
	}
	req.Header.Set("PRIVATE-TOKEN", token)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := g.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w (transport)", ErrGitLab)
	}
	return resp, nil
}

// projectURL renvoie l'URL de base du projet ; le chemin du projet est échappé (« groupe/projet » → « groupe%2Fprojet »).
func (g *GitLab) projectURL() string {
	return g.baseURL + "/api/v4/projects/" + url.PathEscape(g.project)
}
