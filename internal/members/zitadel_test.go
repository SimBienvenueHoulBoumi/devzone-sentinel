package members

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
)

// fakeZitadel : faux Zitadel qui retient chaque appel (méthode, chemin, corps) et répond selon le chemin.
type fakeZitadel struct {
	mu    sync.Mutex
	calls []string
	t     *testing.T
}

func (f *fakeZitadel) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	f.mu.Lock()
	f.calls = append(f.calls, r.Method+" "+r.URL.Path+" "+strings.TrimSpace(string(raw)))
	f.mu.Unlock()
	if r.Header.Get("Authorization") != "Bearer secret-token" || r.Host != "zitadel.example.org" {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	switch r.URL.Path {
	case "/management/v1/projects/p1/roles/_search":
		_, _ = io.WriteString(w, `{"result":[{"key":"portail","displayName":"Portal"}]}`)
	case "/management/v1/users/grants/_search":
		_, _ = io.WriteString(w, `{"result":[{"id":"g1","userId":"u1","userName":"ada","email":"ada@example.org","displayName":"Ada","roleKeys":["portail"]},{"id":"g2","userId":"u2","userName":"bob","email":"bob@example.org","displayName":"Bob","roleKeys":["portail"]}]}`)
	case "/management/v1/users/_search":
		_, _ = io.WriteString(w, `{"result":[{"id":"u1","state":"USER_STATE_ACTIVE"},{"id":"u2","state":"USER_STATE_INITIAL"}]}`)
	case "/v2/users/human":
		if strings.Contains(string(raw), "taken@example.org") {
			w.WriteHeader(http.StatusConflict)
			return
		}
		_, _ = io.WriteString(w, `{"userId":"u9"}`)
	default:
		_, _ = io.WriteString(w, `{}`)
	}
}

func newDirectory(t *testing.T) (*ZitadelDirectory, *fakeZitadel) {
	t.Helper()
	fake := &fakeZitadel{t: t}
	srv := httptest.NewServer(fake)
	t.Cleanup(srv.Close)
	token := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(token, []byte("secret-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	dir, err := NewZitadelDirectory(srv.URL, "zitadel.example.org", "p1", token, "")
	if err != nil {
		t.Fatal(err)
	}
	return dir, fake
}

func TestZitadelMembersJoinGrantsAndStates(t *testing.T) {
	dir, fake := newDirectory(t)
	roles, err := dir.Roles(context.Background())
	if err != nil || len(roles) != 1 || roles[0].Key != "portail" {
		t.Fatalf("roles = %v, err = %v", roles, err)
	}
	members, err := dir.Members(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if members[0].State != StateActive || members[1].State != StateInvited || members[1].grantID != "g2" {
		t.Errorf("members = %+v", members)
	}
	var search map[string]any
	_ = json.Unmarshal([]byte(strings.SplitN(fake.calls[1], " ", 3)[2]), &search)
	query := search["queries"].([]any)[0].(map[string]any)["projectIdQuery"].(map[string]any)
	if query["projectId"] != "p1" {
		t.Errorf("grant search = %v", search)
	}
}

func TestZitadelInviteCreatesSendsCodeAndGrants(t *testing.T) {
	dir, fake := newDirectory(t)
	id, err := dir.Invite(context.Background(), Invitation{Email: "grace@example.org", GivenName: "Grace", FamilyName: "Hopper", Roles: []string{"portail"}})
	if err != nil || id != "u9" {
		t.Fatalf("id = %q, err = %v", id, err)
	}
	var paths []string
	for _, c := range fake.calls {
		paths = append(paths, strings.SplitN(c, " ", 3)[1])
	}
	want := []string{"/v2/users/human", "/v2/users/u9/invite_code", "/management/v1/users/u9/grants"}
	if !reflect.DeepEqual(paths, want) {
		t.Errorf("paths = %v", paths)
	}
	if !strings.Contains(fake.calls[2], `"roleKeys":["portail"]`) || !strings.Contains(fake.calls[2], `"projectId":"p1"`) {
		t.Errorf("grant call = %s", fake.calls[2])
	}
	if _, err := dir.Invite(context.Background(), Invitation{Email: "taken@example.org"}); !errors.Is(err, ErrExists) {
		t.Errorf("existing account: %v", err)
	}
}

func TestZitadelWritesTargetTheGrant(t *testing.T) {
	dir, fake := newDirectory(t)
	m := Member{ID: "u1", grantID: "g1"}
	_ = dir.SetRoles(context.Background(), m, []string{"portail", "superadmin"})
	_ = dir.SetActive(context.Background(), "u1", false)
	_ = dir.SetActive(context.Background(), "u1", true)
	_ = dir.Remove(context.Background(), m)
	want := []string{
		`PUT /management/v1/users/u1/grants/g1 {"roleKeys":["portail","superadmin"]}`,
		"POST /v2/users/u1/deactivate {}",
		"POST /v2/users/u1/reactivate {}",
		"DELETE /management/v1/users/u1/grants/g1 ",
	}
	for i := range want {
		if strings.TrimSpace(fake.calls[i]) != strings.TrimSpace(want[i]) {
			t.Errorf("call %d = %q, want %q", i, fake.calls[i], want[i])
		}
	}
}

func TestZitadelFailureKeepsDetailsOutOfTheError(t *testing.T) {
	dir, _ := newDirectory(t)
	dir.TokenFile = filepath.Join(t.TempDir(), "missing")
	if _, err := dir.Roles(context.Background()); !errors.Is(err, ErrDirectory) {
		t.Errorf("missing token: %v", err)
	}
}
