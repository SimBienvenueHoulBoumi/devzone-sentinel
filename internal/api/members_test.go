package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/members"
)

// memoryDirectory : annuaire minimal pour l'API ; members couvre déjà les règles en détail.
type memoryDirectory struct {
	list   []members.Member
	writes int
}

func (d *memoryDirectory) Roles(context.Context) ([]members.Role, error) {
	return []members.Role{{Key: "portal", DisplayName: "Portal"}, {Key: "superadmin", DisplayName: "Superadmin"}}, nil
}
func (d *memoryDirectory) Members(context.Context) ([]members.Member, error) { return d.list, nil }
func (d *memoryDirectory) Invite(_ context.Context, inv members.Invitation) (string, error) {
	if inv.Email == "taken@example.org" {
		return "", members.ErrExists
	}
	d.writes++
	return "u-new", nil
}
func (d *memoryDirectory) SetRoles(context.Context, members.Member, []string) error {
	d.writes++
	return nil
}
func (d *memoryDirectory) SetActive(context.Context, string, bool) error { d.writes++; return nil }
func (d *memoryDirectory) Remove(context.Context, members.Member) error  { d.writes++; return nil }

func membersHandler() (*Handler, *memoryDirectory) {
	dir := &memoryDirectory{list: []members.Member{
		{ID: "u1", UserName: "admin", Email: "admin@example.org", DisplayName: "Admin", Roles: []string{"superadmin"}, State: members.StateActive},
		{ID: "u2", UserName: "ada", Email: "ada@example.org", DisplayName: "Ada", Roles: []string{"portal"}, State: members.StateActive},
	}}
	return NewHandler(nil, nil, nil, groupsHeader).WithMembers(members.NewService(dir)), dir
}

func membersRequest(h http.Handler, method, path, body, groups string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set(groupsHeader, groups)
	req.Header.Set("X-Auth-Request-User", "admin")
	req.Header.Set("X-Auth-Request-Email", "admin@example.org")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// La console marque la ligne de l'utilisateur connecté, d'après les en-têtes du proxy.
func TestMembersMarksTheCaller(t *testing.T) {
	h, _ := membersHandler()
	var overview members.Overview
	rec := membersRequest(h, http.MethodGet, "/api/members", "", "superadmin")
	if err := json.Unmarshal(rec.Body.Bytes(), &overview); err != nil {
		t.Fatal(err)
	}
	for _, m := range overview.Members {
		if m.Self != (m.ID == "u1") {
			t.Errorf("%s self = %v", m.ID, m.Self)
		}
	}
}

func TestMembersListAndInvite(t *testing.T) {
	h, dir := membersHandler()
	rec := membersRequest(h, http.MethodGet, "/api/members", "", "superadmin")
	var overview members.Overview
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &overview) != nil || len(overview.Members) != 2 || len(overview.Roles) != 2 {
		t.Fatalf("GET = %d %s", rec.Code, rec.Body)
	}
	if strings.Contains(rec.Body.String(), "grant") {
		t.Errorf("grant id leaked: %s", rec.Body)
	}

	rec = membersRequest(h, http.MethodPost, "/api/members", `{"email":"grace@example.org","givenName":"Grace","familyName":"Hopper","roles":["portal"]}`, "superadmin")
	if rec.Code != http.StatusCreated || !strings.Contains(rec.Body.String(), `"state":"invited"`) {
		t.Errorf("POST = %d %s", rec.Code, rec.Body)
	}
	for body, want := range map[string]string{
		`{"email":"bad","givenName":"","familyName":"x","roles":[]}`:                        `"fields":[{"field":"email","message":"invalid"},{"field":"givenName","message":"invalid"},{"field":"roles","message":"invalid"}]`,
		`{"email":"taken@example.org","givenName":"T","familyName":"K","roles":["portal"]}`: `"error":"member_exists"`,
		`{"email":"grace@example.org","role":"root"}`:                                       `"error":"bad_request"`,
	} {
		if rec := membersRequest(h, http.MethodPost, "/api/members", body, "superadmin"); !strings.Contains(rec.Body.String(), want) {
			t.Errorf("POST %s = %d %s, want %s", body, rec.Code, rec.Body, want)
		}
	}
	if dir.writes != 1 {
		t.Errorf("writes = %d", dir.writes)
	}
}

func TestMembersUpdateRemoveAndGuards(t *testing.T) {
	h, dir := membersHandler()
	cases := []struct {
		method, path, body, groups string
		code                       int
	}{
		{http.MethodGet, "/api/members", "", "portal", http.StatusForbidden},
		{http.MethodPatch, "/api/members/u2", `{"roles":["portal","superadmin"]}`, "superadmin", http.StatusOK},
		{http.MethodPatch, "/api/members/u2", `{"active":false}`, "superadmin", http.StatusOK},
		{http.MethodPatch, "/api/members/u1", `{"roles":["portal"]}`, "superadmin", http.StatusConflict},
		{http.MethodDelete, "/api/members/u1", "", "superadmin", http.StatusConflict},
		{http.MethodDelete, "/api/members/nobody", "", "superadmin", http.StatusNotFound},
		{http.MethodDelete, "/api/members/u2", "", "superadmin", http.StatusNoContent},
		{http.MethodPut, "/api/members/u2", "{}", "superadmin", http.StatusMethodNotAllowed},
		{http.MethodDelete, "/api/members/u2/x", "", "superadmin", http.StatusNotFound},
	}
	for _, c := range cases {
		if rec := membersRequest(h, c.method, c.path, c.body, c.groups); rec.Code != c.code {
			t.Errorf("%s %s %s = %d %s, want %d", c.method, c.path, c.body, rec.Code, rec.Body, c.code)
		}
	}
	if dir.writes != 3 {
		t.Errorf("writes = %d", dir.writes)
	}
	if rec := membersRequest(h, http.MethodDelete, "/api/members/u1", "", "superadmin"); !strings.Contains(rec.Body.String(), "self_lockout") {
		t.Errorf("self removal = %s", rec.Body)
	}
}

func TestMembersUnavailableWithoutZitadel(t *testing.T) {
	h := NewHandler(nil, nil, nil, groupsHeader)
	if rec := membersRequest(h, http.MethodGet, "/api/members", "", "superadmin"); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("GET = %d", rec.Code)
	}
}
