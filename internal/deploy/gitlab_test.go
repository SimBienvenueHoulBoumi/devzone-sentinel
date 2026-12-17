package deploy

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const (
	testToken   = "jeton-factice-de-test-aaaa"
	testProject = "devzone/apps"
	testPath    = "apps/devzone-apps/shop-api/values.yaml"
)

// newTestGitLab crée un client pointant vers srv, avec un jeton écrit dans un fichier temporaire.
func newTestGitLab(t *testing.T, srv *httptest.Server) *GitLab {
	t.Helper()
	tokenFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenFile, []byte(testToken+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return NewGitLab(srv.URL, testProject, tokenFile)
}

// fakeGitLab enregistre les commits reçus et répond selon existing (contenu courant, nil si absent).
type fakeGitLab struct {
	t        *testing.T
	existing []byte
	commits  []gitlabCommit
	// commitStatus est le statut renvoyé au commit ; 0 vaut 201.
	commitStatus int
	// commitBody est le corps renvoyé en cas d'erreur de commit.
	commitBody string
	badToken   bool
}

func (f *fakeGitLab) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("PRIVATE-TOKEN") != testToken {
		f.badToken = true
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	wantPrefix := "/api/v4/projects/devzone%2Fapps/repository/"
	if !strings.HasPrefix(r.URL.EscapedPath(), wantPrefix) {
		f.t.Errorf("chemin inattendu : %s", r.URL.EscapedPath())
	}
	switch {
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.EscapedPath(), wantPrefix+"files/"):
		if r.URL.Query().Get("ref") != "main" {
			f.t.Errorf("ref attendu main, reçu %q", r.URL.Query().Get("ref"))
		}
		if f.existing == nil {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_ = json.NewEncoder(w).Encode(gitlabFile{
			Content:  base64.StdEncoding.EncodeToString(f.existing),
			Encoding: "base64",
		})
	case r.Method == http.MethodPost && r.URL.EscapedPath() == wantPrefix+"commits":
		var c gitlabCommit
		if err := json.NewDecoder(r.Body).Decode(&c); err != nil {
			f.t.Errorf("corps de commit invalide : %v", err)
		}
		f.commits = append(f.commits, c)
		if f.commitStatus != 0 {
			w.WriteHeader(f.commitStatus)
			_, _ = w.Write([]byte(f.commitBody))
			return
		}
		w.WriteHeader(http.StatusCreated)
	default:
		w.WriteHeader(http.StatusTeapot)
	}
}

func TestGitLabPutFileCreate(t *testing.T) {
	fake := &fakeGitLab{t: t}
	srv := httptest.NewServer(fake)
	defer srv.Close()

	created, err := newTestGitLab(t, srv).PutFile(context.Background(), testPath, []byte("image: x\n"), "deploy(devzone-apps/shop-api): x", "alice")
	if err != nil {
		t.Fatalf("PutFile: %v", err)
	}
	if !created {
		t.Error("created = false, attendu true pour un fichier absent")
	}
	if len(fake.commits) != 1 {
		t.Fatalf("commits = %d, attendu 1", len(fake.commits))
	}
	c := fake.commits[0]
	if c.Branch != "main" || c.CommitMessage != "deploy(devzone-apps/shop-api): x" || c.AuthorName != "alice" {
		t.Errorf("commit inattendu : %+v", c)
	}
	if len(c.Actions) != 1 || c.Actions[0].Action != "create" || c.Actions[0].FilePath != testPath || c.Actions[0].Content != "image: x\n" {
		t.Errorf("action inattendue : %+v", c.Actions)
	}
}

func TestGitLabPutFileUpdate(t *testing.T) {
	fake := &fakeGitLab{t: t, existing: []byte("image: ancienne\n")}
	srv := httptest.NewServer(fake)
	defer srv.Close()

	created, err := newTestGitLab(t, srv).PutFile(context.Background(), testPath, []byte("image: nouvelle\n"), "m", "a")
	if err != nil {
		t.Fatalf("PutFile: %v", err)
	}
	if created {
		t.Error("created = true, attendu false pour une mise à jour")
	}
	if len(fake.commits) != 1 || fake.commits[0].Actions[0].Action != "update" {
		t.Fatalf("action attendue update, commits = %+v", fake.commits)
	}
}

func TestGitLabPutFileUnchangedSkipsCommit(t *testing.T) {
	fake := &fakeGitLab{t: t, existing: []byte("image: same\n")}
	srv := httptest.NewServer(fake)
	defer srv.Close()

	created, err := newTestGitLab(t, srv).PutFile(context.Background(), testPath, []byte("image: same\n"), "m", "a")
	if err != nil {
		t.Fatalf("PutFile: %v", err)
	}
	if created {
		t.Error("created = true, attendu false")
	}
	if len(fake.commits) != 0 {
		t.Errorf("un contenu identique ne doit produire aucun commit, reçu %d", len(fake.commits))
	}
}

func TestGitLabDeleteFile(t *testing.T) {
	fake := &fakeGitLab{t: t, existing: []byte("image: x\n")}
	srv := httptest.NewServer(fake)
	defer srv.Close()

	if err := newTestGitLab(t, srv).DeleteFile(context.Background(), testPath, "undeploy(devzone-apps/shop-api)", "bob"); err != nil {
		t.Fatalf("DeleteFile: %v", err)
	}
	if len(fake.commits) != 1 || fake.commits[0].Actions[0].Action != "delete" {
		t.Fatalf("action attendue delete, commits = %+v", fake.commits)
	}
}

func TestGitLabDeleteMissingFile(t *testing.T) {
	fake := &fakeGitLab{t: t}
	srv := httptest.NewServer(fake)
	defer srv.Close()

	err := newTestGitLab(t, srv).DeleteFile(context.Background(), testPath, "m", "a")
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v, attendu ErrNotFound", err)
	}
	if len(fake.commits) != 0 {
		t.Errorf("aucun commit attendu pour un fichier absent")
	}
}

func TestGitLabServerErrorIsGeneric(t *testing.T) {
	const internal = "détail interne GitLab : table projet 42"
	fake := &fakeGitLab{t: t, commitStatus: http.StatusInternalServerError, commitBody: internal}
	srv := httptest.NewServer(fake)
	defer srv.Close()

	_, err := newTestGitLab(t, srv).PutFile(context.Background(), testPath, []byte("x"), "m", "a")
	if !errors.Is(err, ErrGitLab) {
		t.Fatalf("err = %v, attendu ErrGitLab", err)
	}
	if strings.Contains(err.Error(), internal) {
		t.Errorf("le détail interne ne doit pas remonter : %q", err.Error())
	}
}

func TestGitLabMissingTokenIsUnavailable(t *testing.T) {
	fake := &fakeGitLab{t: t}
	srv := httptest.NewServer(fake)
	defer srv.Close()

	client := NewGitLab(srv.URL, testProject, filepath.Join(t.TempDir(), "absent"))
	_, err := client.PutFile(context.Background(), testPath, []byte("x"), "m", "a")
	if !errors.Is(err, ErrUnavailable) {
		t.Fatalf("err = %v, attendu ErrUnavailable", err)
	}
	if fake.badToken {
		t.Error("aucune requête ne doit partir sans jeton")
	}
}

func TestGitLabNotConfiguredIsUnavailable(t *testing.T) {
	client := NewGitLab("", "", "")
	if _, err := client.PutFile(context.Background(), testPath, []byte("x"), "m", "a"); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("err = %v, attendu ErrUnavailable", err)
	}
}

func TestGitLabErrorNeverContainsToken(t *testing.T) {
	fake := &fakeGitLab{t: t, commitStatus: http.StatusBadRequest, commitBody: "x"}
	srv := httptest.NewServer(fake)
	defer srv.Close()

	_, err := newTestGitLab(t, srv).PutFile(context.Background(), testPath, []byte("y"), "m", "a")
	if err == nil {
		t.Fatal("erreur attendue")
	}
	if strings.Contains(err.Error(), testToken) {
		t.Errorf("le jeton ne doit jamais apparaître dans une erreur : %q", err.Error())
	}
}
