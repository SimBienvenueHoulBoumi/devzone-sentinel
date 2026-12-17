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
	// ErrTokenMismatch signale qu'aucun jeton n'est autorisé vers l'hôte de la connexion : le jeton doit être saisi à nouveau.
	// Il reste une erreur de ErrUnavailable (503 côté API), et aucune requête n'est envoyée.
	ErrTokenMismatch = fmt.Errorf("%w (jeton à saisir à nouveau)", ErrUnavailable)
)

// StatusError porte le statut HTTP d'une réponse GitLab en échec. Pourquoi un type : l'appelant le lit par errors.As, sans comparer de texte.
type StatusError struct {
	Code int
}

// Error garde le texte historique : le détail ne sort que dans les journaux.
func (e *StatusError) Error() string {
	return fmt.Sprintf("%v (statut %d)", ErrGitLab, e.Code)
}

// Unwrap rattache l'erreur à ErrGitLab, pour que errors.Is continue de la reconnaître.
func (e *StatusError) Unwrap() error {
	return ErrGitLab
}

// transportError garde la cause réseau (DNS, TLS, délai) sous un message inchangé.
type transportError struct {
	cause error
}

// Error renvoie le message historique « échec de l'appel GitLab (transport) ».
func (e *transportError) Error() string {
	return fmt.Sprintf("%v (transport)", ErrGitLab)
}

// Unwrap expose ErrGitLab et la cause réseau d'origine.
func (e *transportError) Unwrap() []error {
	return []error{ErrGitLab, e.cause}
}

const (
	// gitlabTimeout borne chaque appel à GitLab.
	gitlabTimeout = 10 * time.Second
	// gitlabBranch est la branche sur laquelle sont commités les values.yaml, quand la connexion n'en précise pas.
	gitlabBranch = "main"
	// gitlabMaxBody borne la lecture d'une réponse GitLab.
	gitlabMaxBody = 1 << 20
)

// Connection décrit où et avec quel jeton écrire dans GitLab. Elle est relue à chaque appel :
// un réglage modifié à chaud s'applique à l'écriture suivante, sans redémarrage.
// TokenHost est l'hôte où le jeton a été saisi : le jeton ne part que vers cet hôte.
type Connection struct {
	BaseURL   string
	Project   string
	Branch    string
	Token     string
	TokenHost string
}

// HostOf renvoie l'hôte (avec port éventuel) d'une URL, en minuscules ; vide si l'URL est illisible.
// Pourquoi en minuscules : un nom d'hôte ne tient pas compte de la casse.
func HostOf(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return strings.ToLower(u.Host)
}

// NoRedirect désactive le suivi des redirections : une réponse 3xx est renvoyée telle quelle.
// Pourquoi : une URL configurée ne doit pas pouvoir rediriger une requête vers un autre hôte, avec le jeton.
func NoRedirect(*http.Request, []*http.Request) error {
	return http.ErrUseLastResponse
}

// ConnectionSource fournit la connexion courante (implémentée par le magasin des réglages).
type ConnectionSource func() Connection

// GitLab écrit les fichiers de déploiement dans un projet GitLab, via l'API REST et un jeton personnel ou de projet.
// Pourquoi l'API et non un clone Git : aucun répertoire de travail à gérer, et chaque écriture est un commit unique.
type GitLab struct {
	baseURL   string
	project   string
	tokenFile string
	branch    string
	client    *http.Client
	// source, s'il est posé, remplace baseURL, project et branch, et fournit le jeton en mémoire.
	source ConnectionSource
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
		client:    &http.Client{Timeout: gitlabTimeout, CheckRedirect: NoRedirect},
	}
}

// WithConnection branche la source de connexion : URL, projet, branche et jeton viennent alors des réglages.
// Pourquoi un setter : NewGitLab garde sa signature. Sans jeton dans la source, le fichier DEPLOY_TOKEN_FILE sert de repli.
func (g *GitLab) WithConnection(src ConnectionSource) *GitLab {
	g.source = src
	return g
}

// PutFile crée ou met à jour le fichier path par un commit. created vaut vrai pour une création.
// Un contenu identique à l'existant ne produit aucun commit : GitLab refuse un commit vide.
func (g *GitLab) PutFile(ctx context.Context, path string, content []byte, message, author string) (bool, error) {
	c, err := g.connection()
	if err != nil {
		return false, err
	}
	exists, current, err := g.getFile(ctx, c, path)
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
	err = g.commit(ctx, c, gitlabCommit{
		Branch:        c.Branch,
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
	c, err := g.connection()
	if err != nil {
		return err
	}
	exists, _, err := g.getFile(ctx, c, path)
	if err != nil {
		return err
	}
	if !exists {
		return ErrNotFound
	}
	return g.commit(ctx, c, gitlabCommit{
		Branch:        c.Branch,
		CommitMessage: message,
		AuthorName:    author,
		Actions:       []gitlabAction{{Action: "delete", FilePath: path}},
	})
}

// ProbeBranch vérifie que le dépôt répond et que la branche existe. ErrNotFound si la branche est absente.
// Pourquoi un appel dédié : le contrôle d'état de la console n'écrit rien.
func (g *GitLab) ProbeBranch(ctx context.Context) error {
	c, err := g.connection()
	if err != nil {
		return err
	}
	endpoint := c.projectURL() + "/repository/branches/" + url.PathEscape(c.Branch)
	resp, err := g.do(ctx, http.MethodGet, endpoint, c.Token, nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, gitlabMaxBody))
	switch resp.StatusCode {
	case http.StatusOK:
		return nil
	case http.StatusNotFound:
		return ErrNotFound
	default:
		return &StatusError{Code: resp.StatusCode}
	}
}

// TokenExpiry lit la date d'expiration du jeton via GET /api/v4/personal_access_tokens/self.
// nil sans erreur signifie que le jeton n'a pas de date d'expiration. Un jeton de projet peut refuser cet appel : l'erreur est alors renvoyée.
func (g *GitLab) TokenExpiry(ctx context.Context) (*time.Time, error) {
	c, err := g.connection()
	if err != nil {
		return nil, err
	}
	resp, err := g.do(ctx, http.MethodGet, c.BaseURL+"/api/v4/personal_access_tokens/self", c.Token, nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, gitlabMaxBody))
		return nil, fmt.Errorf("%w (statut %d)", ErrGitLab, resp.StatusCode)
	}
	var tok struct {
		ExpiresAt *string `json:"expires_at"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, gitlabMaxBody)).Decode(&tok); err != nil {
		return nil, fmt.Errorf("%w (réponse illisible)", ErrGitLab)
	}
	if tok.ExpiresAt == nil || *tok.ExpiresAt == "" {
		return nil, nil
	}
	// GitLab renvoie une date « AAAA-MM-JJ » : on la situe à minuit UTC.
	t, err := time.Parse("2006-01-02", *tok.ExpiresAt)
	if err != nil {
		return nil, fmt.Errorf("%w (date illisible)", ErrGitLab)
	}
	return &t, nil
}

// connection renvoie la connexion courante. Toute configuration manquante donne ErrUnavailable, sans détail.
// Un jeton n'est utilisé que vers l'hôte où il a été saisi (TokenHost) ; sinon ErrTokenMismatch, sans aucune requête.
// Pourquoi ne pas journaliser le chemin ni l'erreur : le jeton ne doit jamais apparaître dans les logs.
func (g *GitLab) connection() (Connection, error) {
	c := Connection{BaseURL: g.baseURL, Project: g.project, Branch: g.branch}
	if g.source != nil {
		s := g.source()
		c.BaseURL = strings.TrimRight(s.BaseURL, "/")
		c.Project = s.Project
		c.Branch = s.Branch
		c.Token = s.Token
		c.TokenHost = s.TokenHost
		if c.Branch == "" {
			c.Branch = gitlabBranch
		}
	}
	if c.BaseURL == "" || c.Project == "" {
		return Connection{}, ErrUnavailable
	}
	host := HostOf(c.BaseURL)
	if c.Token != "" {
		// Jeton enregistré : il ne part que vers l'hôte de sa saisie. Un jeton sans hôte enregistré (ancien Secret) est refusé.
		// TokenHost est déjà un hôte nu (sans schéma) : on le compare en minuscules, sans le reparser comme une URL.
		if c.TokenHost == "" || strings.ToLower(c.TokenHost) != host {
			return Connection{}, ErrTokenMismatch
		}
		return c, nil
	}
	// Repli : jeton lu dans son fichier (DEPLOY_TOKEN_FILE), seulement vers l'hôte de DEPLOY_GITLAB_URL.
	if g.tokenFile == "" {
		return Connection{}, ErrUnavailable
	}
	if host == "" || host != HostOf(g.baseURL) {
		return Connection{}, ErrTokenMismatch
	}
	raw, err := os.ReadFile(g.tokenFile)
	if err != nil {
		return Connection{}, ErrUnavailable
	}
	c.Token = strings.TrimSpace(string(raw))
	if c.Token == "" {
		return Connection{}, ErrUnavailable
	}
	return c, nil
}

// getFile lit le contenu courant du fichier. Un 404 n'est pas une erreur : il signifie « à créer ».
func (g *GitLab) getFile(ctx context.Context, c Connection, path string) (bool, []byte, error) {
	endpoint := c.projectURL() + "/repository/files/" + url.PathEscape(path) + "?ref=" + url.QueryEscape(c.Branch)
	resp, err := g.do(ctx, http.MethodGet, endpoint, c.Token, nil)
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
func (g *GitLab) commit(ctx context.Context, c Connection, body gitlabCommit) error {
	raw, err := json.Marshal(body)
	if err != nil {
		return fmt.Errorf("%w (corps invalide)", ErrGitLab)
	}
	resp, err := g.do(ctx, http.MethodPost, c.projectURL()+"/repository/commits", c.Token, bytes.NewReader(raw))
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
		return nil, &transportError{cause: err}
	}
	return resp, nil
}

// projectURL renvoie l'URL de base du projet ; le chemin du projet est échappé (« groupe/projet » → « groupe%2Fprojet »).
func (c Connection) projectURL() string {
	return c.BaseURL + "/api/v4/projects/" + url.PathEscape(c.Project)
}
