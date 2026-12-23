package members

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"
)

// ZitadelDirectory implémente Directory avec l'API de Zitadel : management v1 pour les rôles et les
// autorisations du projet, v2 pour la création, l'invitation et l'activation des comptes.
type ZitadelDirectory struct {
	// BaseURL : adresse de Zitadel (https://zitadel.<domaine> ou adresse interne).
	BaseURL string
	// Host, s'il est renseigné, remplace l'en-tête Host : Zitadel reconnaît son instance par le domaine externe.
	Host string
	// ProjectID : projet de la plateforme, dont les rôles arrivent dans le claim « groups ».
	ProjectID string
	// TokenFile : jeton du compte de service, relu à chaque appel (rotation sans redémarrage).
	TokenFile string
	// HTTP : client HTTP, délai d'expiration obligatoire.
	HTTP *http.Client
}

// NewZitadelDirectory crée l'adaptateur. caFile, facultatif, ajoute l'autorité de la plateforme aux autorités du système.
func NewZitadelDirectory(baseURL, host, projectID, tokenFile, caFile string) (*ZitadelDirectory, error) {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	if caFile != "" {
		pem, err := os.ReadFile(caFile)
		if err != nil {
			return nil, fmt.Errorf("read zitadel CA: %w", err)
		}
		pool, err := x509.SystemCertPool()
		if err != nil || pool == nil {
			pool = x509.NewCertPool()
		}
		if !pool.AppendCertsFromPEM(pem) {
			return nil, errors.New("zitadel CA: no certificate found")
		}
		transport.TLSClientConfig = &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}
	}
	return &ZitadelDirectory{
		BaseURL:   strings.TrimRight(baseURL, "/"),
		Host:      host,
		ProjectID: projectID,
		TokenFile: tokenFile,
		HTTP:      &http.Client{Timeout: 15 * time.Second, Transport: transport},
	}, nil
}

// statusError porte le statut d'une réponse en échec ; le corps reste dans les journaux de l'appelant.
type statusError struct {
	code int
	body string
}

func (e *statusError) Error() string {
	return fmt.Sprintf("%v: status %d: %.200s", ErrDirectory, e.code, e.body)
}

func (e *statusError) Unwrap() error { return ErrDirectory }

// call envoie une requête JSON et décode la réponse dans out (si non nil).
func (z *ZitadelDirectory) call(ctx context.Context, method, path string, in, out any) error {
	token, err := os.ReadFile(z.TokenFile)
	if err != nil {
		return fmt.Errorf("%w: read token: %v", ErrDirectory, err)
	}
	var body io.Reader
	if in != nil {
		payload, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(payload)
	}
	req, err := http.NewRequestWithContext(ctx, method, z.BaseURL+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(token)))
	req.Header.Set("Content-Type", "application/json")
	if z.Host != "" {
		req.Host = z.Host
	}
	resp, err := z.HTTP.Do(req)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrDirectory, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode == http.StatusConflict {
		return ErrExists
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return &statusError{code: resp.StatusCode, body: string(raw)}
	}
	if out != nil && len(raw) > 0 {
		if err := json.Unmarshal(raw, out); err != nil {
			return fmt.Errorf("%w: decode: %v", ErrDirectory, err)
		}
	}
	return nil
}

// pageLimit : une page suffit pour une plateforme de développement ; au-delà, la liste serait tronquée.
const pageLimit = 1000

type listQuery struct {
	Limit int `json:"limit"`
}

// Roles lit les rôles du projet.
func (z *ZitadelDirectory) Roles(ctx context.Context) ([]Role, error) {
	var resp struct {
		Result []struct {
			Key         string `json:"key"`
			DisplayName string `json:"displayName"`
		} `json:"result"`
	}
	in := map[string]any{"query": listQuery{Limit: pageLimit}}
	if err := z.call(ctx, http.MethodPost, "/management/v1/projects/"+z.ProjectID+"/roles/_search", in, &resp); err != nil {
		return nil, err
	}
	out := make([]Role, 0, len(resp.Result))
	for _, r := range resp.Result {
		out = append(out, Role{Key: r.Key, DisplayName: r.DisplayName})
	}
	return out, nil
}

// Members lit les autorisations du projet, puis l'état des comptes concernés.
func (z *ZitadelDirectory) Members(ctx context.Context) ([]Member, error) {
	var grants struct {
		Result []struct {
			ID          string   `json:"id"`
			UserID      string   `json:"userId"`
			UserName    string   `json:"userName"`
			Email       string   `json:"email"`
			DisplayName string   `json:"displayName"`
			RoleKeys    []string `json:"roleKeys"`
		} `json:"result"`
	}
	in := map[string]any{
		"query":   listQuery{Limit: pageLimit},
		"queries": []any{map[string]any{"projectIdQuery": map[string]string{"projectId": z.ProjectID}}},
	}
	if err := z.call(ctx, http.MethodPost, "/management/v1/users/grants/_search", in, &grants); err != nil {
		return nil, err
	}
	if len(grants.Result) == 0 {
		return []Member{}, nil
	}
	ids := make([]string, 0, len(grants.Result))
	for _, g := range grants.Result {
		ids = append(ids, g.UserID)
	}
	var users struct {
		Result []struct {
			ID    string `json:"id"`
			State string `json:"state"`
		} `json:"result"`
	}
	usersIn := map[string]any{
		"query":   listQuery{Limit: pageLimit},
		"queries": []any{map[string]any{"inUserIdsQuery": map[string]any{"userIds": ids}}},
	}
	if err := z.call(ctx, http.MethodPost, "/management/v1/users/_search", usersIn, &users); err != nil {
		return nil, err
	}
	states := map[string]State{}
	for _, u := range users.Result {
		states[u.ID] = userState(u.State)
	}
	out := make([]Member, 0, len(grants.Result))
	for _, g := range grants.Result {
		state, ok := states[g.UserID]
		if !ok {
			state = StateActive
		}
		roles := append([]string{}, g.RoleKeys...)
		out = append(out, Member{
			ID: g.UserID, UserName: g.UserName, Email: g.Email, DisplayName: g.DisplayName,
			Roles: roles, State: state, grantID: g.ID,
		})
	}
	return out, nil
}

// userState traduit l'état Zitadel : « initial » = invitation pas encore acceptée.
func userState(s string) State {
	switch s {
	case "USER_STATE_INACTIVE", "USER_STATE_LOCKED":
		return StateInactive
	case "USER_STATE_INITIAL":
		return StateInvited
	default:
		return StateActive
	}
}

// Invite crée le compte humain (identifiant = e-mail), envoie le code d'invitation puis accorde les rôles.
func (z *ZitadelDirectory) Invite(ctx context.Context, inv Invitation) (string, error) {
	var created struct {
		UserID string `json:"userId"`
	}
	user := map[string]any{
		"username": inv.Email,
		"profile":  map[string]string{"givenName": inv.GivenName, "familyName": inv.FamilyName},
		"email":    map[string]any{"email": inv.Email, "isVerified": false},
	}
	if err := z.call(ctx, http.MethodPost, "/v2/users/human", user, &created); err != nil {
		return "", err
	}
	if created.UserID == "" {
		return "", fmt.Errorf("%w: no user id", ErrDirectory)
	}
	if err := z.call(ctx, http.MethodPost, "/v2/users/"+created.UserID+"/invite_code", map[string]any{"sendCode": map[string]any{}}, nil); err != nil {
		return "", err
	}
	grant := map[string]any{"projectId": z.ProjectID, "roleKeys": inv.Roles}
	if err := z.call(ctx, http.MethodPost, "/management/v1/users/"+created.UserID+"/grants", grant, nil); err != nil {
		return "", err
	}
	return created.UserID, nil
}

// SetRoles remplace les rôles de l'autorisation du membre.
func (z *ZitadelDirectory) SetRoles(ctx context.Context, m Member, roles []string) error {
	return z.call(ctx, http.MethodPut, "/management/v1/users/"+m.ID+"/grants/"+m.grantID, map[string]any{"roleKeys": roles}, nil)
}

// SetActive active ou désactive le compte.
func (z *ZitadelDirectory) SetActive(ctx context.Context, userID string, active bool) error {
	action := "deactivate"
	if active {
		action = "reactivate"
	}
	return z.call(ctx, http.MethodPost, "/v2/users/"+userID+"/"+action, map[string]any{}, nil)
}

// Remove supprime l'autorisation du membre sur le projet.
func (z *ZitadelDirectory) Remove(ctx context.Context, m Member) error {
	return z.call(ctx, http.MethodDelete, "/management/v1/users/"+m.ID+"/grants/"+m.grantID, nil, nil)
}
