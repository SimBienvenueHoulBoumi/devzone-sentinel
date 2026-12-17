package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/deploy"
	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/events"
)

// fakeDeployGit enregistre les écritures et renvoie created ou err.
type fakeDeployGit struct {
	created  bool
	err      error
	puts     []string
	deletes  []string
	messages []string
	authors  []string
}

func (f *fakeDeployGit) PutFile(_ context.Context, path string, _ []byte, message, author string) (bool, error) {
	f.puts = append(f.puts, path)
	f.messages = append(f.messages, message)
	f.authors = append(f.authors, author)
	return f.created, f.err
}

func (f *fakeDeployGit) DeleteFile(_ context.Context, path, message, author string) error {
	f.deletes = append(f.deletes, path)
	f.messages = append(f.messages, message)
	f.authors = append(f.authors, author)
	return f.err
}

// fakeDeployApps renvoie une liste fixe, ou err.
type fakeDeployApps struct {
	apps []deploy.Application
	err  error
}

func (f fakeDeployApps) List(context.Context) ([]deploy.Application, error) {
	return f.apps, f.err
}

// fakeDeployCluster renvoie un cluster fixe.
type fakeDeployCluster struct{ err error }

func (f fakeDeployCluster) Info(context.Context) (deploy.ClusterInfo, error) {
	if f.err != nil {
		return deploy.ClusterInfo{}, f.err
	}
	return deploy.ClusterInfo{Name: "devzone", Version: "v1.30.0", Connected: true}, nil
}

// deployTestEnv regroupe le handler et ses faux, pour les assertions.
type deployTestEnv struct {
	h   *Handler
	git *fakeDeployGit
	bus *events.Bus
}

// newDeployEnv construit un handler avec l'API de déploiement branchée.
func newDeployEnv(git *fakeDeployGit, apps DeployApps, cluster DeployCluster) deployTestEnv {
	bus := events.NewBus(events.DefaultCapacity, time.Now)
	h := NewHandler(nil, nil, nil, "X-Auth-Request-Groups").WithEvents(bus, "").WithDeploy(DeployDeps{
		Git:     git,
		Apps:    apps,
		Cluster: cluster,
		Options: deploy.Options{
			Registry:   "harbor.devzone.internal/",
			Namespaces: []string{"devzone-apps"},
			Roles:      []string{"portail"},
		},
		Domain: "devzone.internal",
	})
	return deployTestEnv{h: h, git: git, bus: bus}
}

// do envoie une requête à l'API ; groups vide signifie un appelant sans rôle superadmin.
func (e deployTestEnv) do(method, path, body, groups, user string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if groups != "" {
		req.Header.Set("X-Auth-Request-Groups", groups)
	}
	if user != "" {
		req.Header.Set("X-Auth-Request-User", user)
	}
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	return rec
}

const validDeployBody = `{"namespace":"devzone-apps","name":"shop-api","image":"harbor.devzone.internal/shop/api:1.2.3","port":8080,"replicas":2,"role":"portail","resources":{"cpu":"500m","memory":"512Mi"}}`

func decodeBody(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("corps JSON invalide %q : %v", rec.Body.String(), err)
	}
	return out
}

func TestDeployRoutesRequireSuperadmin(t *testing.T) {
	env := newDeployEnv(&fakeDeployGit{}, fakeDeployApps{}, fakeDeployCluster{})
	cases := []struct {
		method, path, body string
	}{
		{http.MethodGet, "/api/clusters", ""},
		{http.MethodGet, "/api/deployments", ""},
		{http.MethodPost, "/api/deployments", validDeployBody},
		{http.MethodDelete, "/api/deployments/devzone-apps/shop-api", ""},
	}
	for _, c := range cases {
		rec := env.do(c.method, c.path, c.body, "portail", "")
		if rec.Code != http.StatusForbidden {
			t.Errorf("%s %s sans superadmin : %d, attendu 403", c.method, c.path, rec.Code)
		}
	}
	if len(env.git.puts)+len(env.git.deletes) != 0 {
		t.Error("aucune écriture ne doit partir sans superadmin")
	}
}

func TestDeployCreateReturns201(t *testing.T) {
	git := &fakeDeployGit{created: true}
	env := newDeployEnv(git, fakeDeployApps{}, fakeDeployCluster{})

	rec := env.do(http.MethodPost, "/api/deployments", validDeployBody, "superadmin", "alice")
	if rec.Code != http.StatusCreated {
		t.Fatalf("statut = %d, attendu 201 ; corps %s", rec.Code, rec.Body.String())
	}
	body := decodeBody(t, rec)
	if body["host"] != "shop-api.devzone.internal" {
		t.Errorf("host = %v", body["host"])
	}
	if len(git.puts) != 1 || git.puts[0] != "apps/devzone-apps/shop-api/values.yaml" {
		t.Fatalf("chemin écrit inattendu : %v", git.puts)
	}
	if git.messages[0] != "deploy(devzone-apps/shop-api): harbor.devzone.internal/shop/api:1.2.3" {
		t.Errorf("message de commit = %q", git.messages[0])
	}
	if git.authors[0] != "alice" {
		t.Errorf("auteur = %q, attendu alice", git.authors[0])
	}
	recent := env.bus.Recent(1)
	if len(recent) != 1 || recent[0].Source != events.SourceConsole || recent[0].Kind != events.KindDeployment {
		t.Fatalf("événement attendu console/deployment, reçu %+v", recent)
	}
}

func TestDeployUpdateReturns200AndDefaultAuthor(t *testing.T) {
	git := &fakeDeployGit{created: false}
	env := newDeployEnv(git, fakeDeployApps{}, fakeDeployCluster{})

	rec := env.do(http.MethodPost, "/api/deployments", validDeployBody, "superadmin", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("statut = %d, attendu 200", rec.Code)
	}
	if git.authors[0] != "console" {
		t.Errorf("auteur par défaut = %q, attendu console", git.authors[0])
	}
}

func TestDeployValidationReturns422WithoutWrite(t *testing.T) {
	git := &fakeDeployGit{created: true}
	env := newDeployEnv(git, fakeDeployApps{}, fakeDeployCluster{})
	body := strings.Replace(validDeployBody, `"replicas":2`, `"replicas":9`, 1)
	body = strings.Replace(body, `harbor.devzone.internal/shop/api:1.2.3`, `harbor.devzone.internal/shop/api:latest`, 1)

	rec := env.do(http.MethodPost, "/api/deployments", body, "superadmin", "alice")
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("statut = %d, attendu 422", rec.Code)
	}
	out := decodeBody(t, rec)
	if out["error"] != "validation" {
		t.Errorf("error = %v, attendu validation", out["error"])
	}
	fields, ok := out["fields"].([]any)
	if !ok || len(fields) != 2 {
		t.Fatalf("fields = %v, attendu 2 entrées", out["fields"])
	}
	if len(git.puts) != 0 {
		t.Error("une demande invalide ne doit rien écrire")
	}
}

func TestDeployBadJSONReturns400(t *testing.T) {
	env := newDeployEnv(&fakeDeployGit{}, fakeDeployApps{}, fakeDeployCluster{})
	rec := env.do(http.MethodPost, "/api/deployments", `{"namespace":`, "superadmin", "")
	if rec.Code != http.StatusBadRequest {
		t.Errorf("statut = %d, attendu 400", rec.Code)
	}
}

func TestDeployWithoutTokenReturns503(t *testing.T) {
	git := &fakeDeployGit{err: deploy.ErrUnavailable}
	env := newDeployEnv(git, fakeDeployApps{}, fakeDeployCluster{})

	rec := env.do(http.MethodPost, "/api/deployments", validDeployBody, "superadmin", "alice")
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("statut = %d, attendu 503", rec.Code)
	}
	if len(env.bus.Recent(10)) != 0 {
		t.Error("aucun événement ne doit être publié sans écriture")
	}
}

func TestDeployGitLabErrorReturns502Generic(t *testing.T) {
	git := &fakeDeployGit{err: deploy.ErrGitLab}
	env := newDeployEnv(git, fakeDeployApps{}, fakeDeployCluster{})

	rec := env.do(http.MethodPost, "/api/deployments", validDeployBody, "superadmin", "alice")
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("statut = %d, attendu 502", rec.Code)
	}
	if strings.Contains(rec.Body.String(), "GitLab") {
		t.Errorf("le corps ne doit pas exposer le détail interne : %s", rec.Body.String())
	}
}

func TestDeployRateLimitReturns429(t *testing.T) {
	git := &fakeDeployGit{created: true}
	env := newDeployEnv(git, fakeDeployApps{}, fakeDeployCluster{})

	for i := 0; i < deployRatePerMinute; i++ {
		if rec := env.do(http.MethodPost, "/api/deployments", validDeployBody, "superadmin", "alice"); rec.Code != http.StatusCreated {
			t.Fatalf("écriture %d : statut %d", i+1, rec.Code)
		}
	}
	rec := env.do(http.MethodPost, "/api/deployments", validDeployBody, "superadmin", "alice")
	if rec.Code != http.StatusTooManyRequests {
		t.Errorf("statut = %d, attendu 429", rec.Code)
	}
}

func TestDeleteDeploymentReturns202(t *testing.T) {
	git := &fakeDeployGit{}
	env := newDeployEnv(git, fakeDeployApps{}, fakeDeployCluster{})

	rec := env.do(http.MethodDelete, "/api/deployments/devzone-apps/shop-api", "", "superadmin", "bob")
	if rec.Code != http.StatusAccepted {
		t.Fatalf("statut = %d, attendu 202", rec.Code)
	}
	if len(git.deletes) != 1 || git.deletes[0] != "apps/devzone-apps/shop-api/values.yaml" {
		t.Fatalf("suppression inattendue : %v", git.deletes)
	}
	if git.messages[0] != "undeploy(devzone-apps/shop-api)" || git.authors[0] != "bob" {
		t.Errorf("commit inattendu : %q par %q", git.messages[0], git.authors[0])
	}
}

func TestDeleteDeploymentMissingReturns404(t *testing.T) {
	env := newDeployEnv(&fakeDeployGit{err: deploy.ErrNotFound}, fakeDeployApps{}, fakeDeployCluster{})
	rec := env.do(http.MethodDelete, "/api/deployments/devzone-apps/absent", "", "superadmin", "")
	if rec.Code != http.StatusNotFound {
		t.Errorf("statut = %d, attendu 404", rec.Code)
	}
}

func TestDeleteDeploymentRejectsForeignNamespace(t *testing.T) {
	git := &fakeDeployGit{}
	env := newDeployEnv(git, fakeDeployApps{}, fakeDeployCluster{})
	rec := env.do(http.MethodDelete, "/api/deployments/kube-system/shop-api", "", "superadmin", "")
	if rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("statut = %d, attendu 422", rec.Code)
	}
	if len(git.deletes) != 0 {
		t.Error("aucune suppression hors namespace autorisé")
	}
}

func TestDeploymentsMethodsAndPaths(t *testing.T) {
	env := newDeployEnv(&fakeDeployGit{}, fakeDeployApps{}, fakeDeployCluster{})
	if rec := env.do(http.MethodPut, "/api/deployments", "", "superadmin", ""); rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("PUT /api/deployments : %d, attendu 405", rec.Code)
	}
	if rec := env.do(http.MethodGet, "/api/deployments/devzone-apps/shop-api", "", "superadmin", ""); rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET sur un élément : %d, attendu 405", rec.Code)
	}
	if rec := env.do(http.MethodDelete, "/api/deployments/devzone-apps", "", "superadmin", ""); rec.Code != http.StatusNotFound {
		t.Errorf("DELETE sans nom : %d, attendu 404", rec.Code)
	}
}

func TestListDeployments(t *testing.T) {
	apps := fakeDeployApps{apps: []deploy.Application{{Namespace: "devzone-apps", Name: "shop-api", Sync: "Synced", Health: "Healthy"}}}
	env := newDeployEnv(&fakeDeployGit{}, apps, fakeDeployCluster{})

	rec := env.do(http.MethodGet, "/api/deployments", "", "superadmin", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("statut = %d", rec.Code)
	}
	var out []deploy.Application
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || len(out) != 1 || out[0].Name != "shop-api" {
		t.Fatalf("liste inattendue : %s (%v)", rec.Body.String(), err)
	}
}

func TestListDeploymentsEmptyIsArray(t *testing.T) {
	env := newDeployEnv(&fakeDeployGit{}, fakeDeployApps{}, fakeDeployCluster{})
	rec := env.do(http.MethodGet, "/api/deployments", "", "superadmin", "")
	if strings.TrimSpace(rec.Body.String()) != "[]" {
		t.Errorf("corps = %q, attendu []", rec.Body.String())
	}
}

func TestListDeploymentsArgoErrorReturns503(t *testing.T) {
	env := newDeployEnv(&fakeDeployGit{}, fakeDeployApps{err: errors.New("argo injoignable")}, fakeDeployCluster{})
	rec := env.do(http.MethodGet, "/api/deployments", "", "superadmin", "")
	if rec.Code != http.StatusServiceUnavailable {
		t.Errorf("statut = %d, attendu 503", rec.Code)
	}
}

func TestClustersReturnsList(t *testing.T) {
	env := newDeployEnv(&fakeDeployGit{}, fakeDeployApps{}, fakeDeployCluster{})
	rec := env.do(http.MethodGet, "/api/clusters", "", "superadmin", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("statut = %d", rec.Code)
	}
	var out []deploy.ClusterInfo
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || len(out) != 1 || out[0].Name != "devzone" {
		t.Fatalf("liste de clusters inattendue : %s (%v)", rec.Body.String(), err)
	}
}

func TestClustersErrorReturns503(t *testing.T) {
	env := newDeployEnv(&fakeDeployGit{}, fakeDeployApps{}, fakeDeployCluster{err: errors.New("api injoignable")})
	rec := env.do(http.MethodGet, "/api/clusters", "", "superadmin", "")
	if rec.Code != http.StatusServiceUnavailable {
		t.Errorf("statut = %d, attendu 503", rec.Code)
	}
}

func TestDeployRoutesUnavailableWithoutGit(t *testing.T) {
	// Les règles de validation sont branchées, mais pas le client Git : la demande valide doit répondre 503.
	h := NewHandler(nil, nil, nil, "X-Auth-Request-Groups").WithDeploy(DeployDeps{
		Options: deploy.Options{
			Registry:   "harbor.devzone.internal/",
			Namespaces: []string{"devzone-apps"},
			Roles:      []string{"portail"},
		},
		Domain: "devzone.internal",
	})
	req := httptest.NewRequest(http.MethodPost, "/api/deployments", strings.NewReader(validDeployBody))
	req.Header.Set("X-Auth-Request-Groups", "superadmin")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Errorf("statut = %d, attendu 503 sans dépendances", rec.Code)
	}
}
