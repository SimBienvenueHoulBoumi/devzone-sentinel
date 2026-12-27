package deploy

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
)

// compteur sert un 200 sans contenu et compte les appels reçus.
func compteur(n *atomic.Int32) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		w.WriteHeader(http.StatusOK)
	})
}

// TestTokenFileNotSentToOtherHost vérifie que le jeton de DEPLOY_TOKEN_FILE ne part pas vers un autre hôte que DEPLOY_GITLAB_URL.
func TestTokenFileNotSentToOtherHost(t *testing.T) {
	var appelsBase, appelsAutre atomic.Int32
	base := httptest.NewServer(compteur(&appelsBase))
	defer base.Close()
	autre := httptest.NewServer(compteur(&appelsAutre))
	defer autre.Close()

	tokenFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenFile, []byte(testToken+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	client := NewGitLab(base.URL, testProject, tokenFile).WithConnection(func() Connection {
		// Aucun jeton enregistré : seul le repli fichier pourrait servir, et il ne doit pas aller vers autre.
		return Connection{BaseURL: autre.URL, Project: testProject, Branch: "main"}
	})

	if _, err := client.PutFile(context.Background(), testPath, []byte("x"), "m", "a"); !errors.Is(err, ErrTokenMismatch) {
		t.Fatalf("PutFile: err = %v, want ErrTokenMismatch", err)
	}
	if err := client.ProbeBranch(context.Background()); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("ProbeBranch: err = %v, want an ErrUnavailable error", err)
	}
	if appelsBase.Load() != 0 || appelsAutre.Load() != 0 {
		t.Fatalf("requests sent: base=%d other=%d, want 0", appelsBase.Load(), appelsAutre.Load())
	}
}

// TestTokenFileUsedForGitLabURLHost vérifie que le repli fichier sert bien vers l'hôte de DEPLOY_GITLAB_URL.
func TestTokenFileUsedForGitLabURLHost(t *testing.T) {
	fake := &fakeGitLab{t: t}
	srv := httptest.NewServer(fake)
	defer srv.Close()

	client := newTestGitLab(t, srv).WithConnection(func() Connection {
		return Connection{BaseURL: srv.URL, Project: testProject, Branch: "main"}
	})
	if _, err := client.PutFile(context.Background(), testPath, []byte("image: x\n"), "m", "a"); err != nil {
		t.Fatalf("PutFile: %v", err)
	}
	if len(fake.commits) != 1 {
		t.Fatalf("commits = %d, want 1", len(fake.commits))
	}
}

// TestStoredTokenNotSentToOtherHost vérifie qu'un jeton enregistré pour un hôte ne part pas vers un autre, et qu'aucun repli n'a lieu.
func TestStoredTokenNotSentToOtherHost(t *testing.T) {
	var appels atomic.Int32
	autre := httptest.NewServer(compteur(&appels))
	defer autre.Close()
	base := httptest.NewServer(compteur(&appels))
	defer base.Close()

	client := NewGitLab(base.URL, testProject, "").WithConnection(func() Connection {
		return Connection{BaseURL: autre.URL, Project: testProject, Branch: "main", Token: testToken, TokenHost: HostOf(base.URL)}
	})
	if err := client.ProbeBranch(context.Background()); !errors.Is(err, ErrTokenMismatch) {
		t.Fatalf("err = %v, want ErrTokenMismatch", err)
	}
	if _, err := client.TokenExpiry(context.Background()); !errors.Is(err, ErrTokenMismatch) {
		t.Fatalf("TokenExpiry: err = %v, want ErrTokenMismatch", err)
	}
	if appels.Load() != 0 {
		t.Fatalf("%d request(s) sent, want 0", appels.Load())
	}
}

// TestStoredTokenWithoutHostIsRefused vérifie qu'un jeton sans hôte enregistré (ancien Secret) n'est pas utilisé.
func TestStoredTokenWithoutHostIsRefused(t *testing.T) {
	var appels atomic.Int32
	srv := httptest.NewServer(compteur(&appels))
	defer srv.Close()

	client := NewGitLab(srv.URL, testProject, "").WithConnection(func() Connection {
		return Connection{BaseURL: srv.URL, Project: testProject, Branch: "main", Token: testToken}
	})
	if err := client.ProbeBranch(context.Background()); !errors.Is(err, ErrTokenMismatch) {
		t.Fatalf("err = %v, want ErrTokenMismatch", err)
	}
	if appels.Load() != 0 {
		t.Fatal("request sent with a token without recorded host")
	}
}

// TestStoredTokenUsedForSameHost vérifie que le jeton enregistré sert vers son hôte, avec la casse ignorée.
func TestStoredTokenUsedForSameHost(t *testing.T) {
	fake := &fakeGitLab{t: t}
	srv := httptest.NewServer(fake)
	defer srv.Close()

	client := NewGitLab("", testProject, "").WithConnection(func() Connection {
		return Connection{BaseURL: srv.URL, Project: testProject, Branch: "main", Token: testToken, TokenHost: HostOf(srv.URL)}
	})
	if _, err := client.PutFile(context.Background(), testPath, []byte("image: x\n"), "m", "a"); err != nil {
		t.Fatalf("PutFile: %v", err)
	}
	if fake.badToken || len(fake.commits) != 1 {
		t.Fatalf("token refused or commit missing: badToken=%v commits=%d", fake.badToken, len(fake.commits))
	}
}

// TestGitLabDoesNotFollowRedirect vérifie qu'une redirection 307 n'est pas suivie : l'écriture échoue sans appel vers la cible.
func TestGitLabDoesNotFollowRedirect(t *testing.T) {
	var cible atomic.Int32
	autre := httptest.NewServer(compteur(&cible))
	defer autre.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, autre.URL+r.URL.Path, http.StatusTemporaryRedirect)
	}))
	defer srv.Close()

	_, err := newTestGitLab(t, srv).PutFile(context.Background(), testPath, []byte("x"), "m", "a")
	if !errors.Is(err, ErrGitLab) {
		t.Fatalf("err = %v, want ErrGitLab", err)
	}
	if cible.Load() != 0 {
		t.Fatal("the redirect was followed")
	}
}

// TestHostOf vérifie la normalisation de l'hôte : minuscules, port conservé, URL illisible vide.
func TestHostOf(t *testing.T) {
	if got := HostOf("https://GitLab.Devzone.Internal:8443/api"); got != "gitlab.devzone.internal:8443" {
		t.Fatalf("HostOf = %q", got)
	}
	if got := HostOf("%%%"); got != "" {
		t.Fatalf("HostOf(unreadable) = %q", got)
	}
}
