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
	testToken   = "dummy-test-token-value-aaa"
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
		f.t.Errorf("chemin inattendu: %s", r.URL.EscapedPath())
	}
	switch {
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.EscapedPath(), wantPrefix+"files/"):
		if r.URL.Query().Get("ref") != "main" {
			f.t.Errorf("ref main expected, got %q", r.URL.Query().Get("ref"))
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
			f.t.Errorf("invalid commit body: %v", err)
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
		t.Error("created = false, want true for a missing file")
	}
	if len(fake.commits) != 1 {
		t.Fatalf("commits = %d, want 1", len(fake.commits))
	}
	c := fake.commits[0]
	if c.Branch != "main" || c.CommitMessage != "deploy(devzone-apps/shop-api): x" || c.AuthorName != "alice" {
		t.Errorf("commit inattendu: %+v", c)
	}
	if len(c.Actions) != 1 || c.Actions[0].Action != "create" || c.Actions[0].FilePath != testPath || c.Actions[0].Content != "image: x\n" {
		t.Errorf("action inattendue: %+v", c.Actions)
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
		t.Error("created = true, want false for an update")
	}
	if len(fake.commits) != 1 || fake.commits[0].Actions[0].Action != "update" {
		t.Fatalf("update action expected, commits = %+v", fake.commits)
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
		t.Error("created = true, want false")
	}
	if len(fake.commits) != 0 {
		t.Errorf("an identical content must produce no commit, got %d", len(fake.commits))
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
		t.Fatalf("delete action expected, commits = %+v", fake.commits)
	}
}

func TestGitLabDeleteMissingFile(t *testing.T) {
	fake := &fakeGitLab{t: t}
	srv := httptest.NewServer(fake)
	defer srv.Close()

	err := newTestGitLab(t, srv).DeleteFile(context.Background(), testPath, "m", "a")
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v, want ErrNotFound", err)
	}
	if len(fake.commits) != 0 {
		t.Errorf("no commit expected for a missing file")
	}
}

func TestGitLabServerErrorIsGeneric(t *testing.T) {
	const internal = "GitLab internal detail: project table 42"
	fake := &fakeGitLab{t: t, commitStatus: http.StatusInternalServerError, commitBody: internal}
	srv := httptest.NewServer(fake)
	defer srv.Close()

	_, err := newTestGitLab(t, srv).PutFile(context.Background(), testPath, []byte("x"), "m", "a")
	if !errors.Is(err, ErrGitLab) {
		t.Fatalf("err = %v, want ErrGitLab", err)
	}
	if strings.Contains(err.Error(), internal) {
		t.Errorf("the internal detail must not leak: %q", err.Error())
	}
}

func TestGitLabMissingTokenIsUnavailable(t *testing.T) {
	fake := &fakeGitLab{t: t}
	srv := httptest.NewServer(fake)
	defer srv.Close()

	client := NewGitLab(srv.URL, testProject, filepath.Join(t.TempDir(), "absent"))
	_, err := client.PutFile(context.Background(), testPath, []byte("x"), "m", "a")
	if !errors.Is(err, ErrUnavailable) {
		t.Fatalf("err = %v, want ErrUnavailable", err)
	}
	if fake.badToken {
		t.Error("no request must be sent without token")
	}
}

func TestGitLabNotConfiguredIsUnavailable(t *testing.T) {
	client := NewGitLab("", "", "")
	if _, err := client.PutFile(context.Background(), testPath, []byte("x"), "m", "a"); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("err = %v, want ErrUnavailable", err)
	}
}

func TestGitLabErrorNeverContainsToken(t *testing.T) {
	fake := &fakeGitLab{t: t, commitStatus: http.StatusBadRequest, commitBody: "x"}
	srv := httptest.NewServer(fake)
	defer srv.Close()

	_, err := newTestGitLab(t, srv).PutFile(context.Background(), testPath, []byte("y"), "m", "a")
	if err == nil {
		t.Fatal("error expected")
	}
	if strings.Contains(err.Error(), testToken) {
		t.Errorf("the token must never appear in an error: %q", err.Error())
	}
}
