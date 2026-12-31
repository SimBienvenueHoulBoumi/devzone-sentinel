package members

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/clusters"
)

// fakeDirectory : annuaire en mémoire qui retient les appels d'écriture.
type fakeDirectory struct {
	roles   []Role
	members []Member
	calls   []string
	invited Invitation
	err     error
}

func (f *fakeDirectory) Roles(context.Context) ([]Role, error) { return f.roles, f.err }
func (f *fakeDirectory) Members(context.Context) ([]Member, error) {
	return append([]Member(nil), f.members...), f.err
}
func (f *fakeDirectory) Invite(_ context.Context, inv Invitation) (string, error) {
	f.calls = append(f.calls, "invite")
	f.invited = inv
	return "u-new", nil
}
func (f *fakeDirectory) SetRoles(_ context.Context, m Member, roles []string) error {
	f.calls = append(f.calls, "roles:"+m.ID+":"+m.grantID)
	return nil
}
func (f *fakeDirectory) SetActive(_ context.Context, id string, active bool) error {
	if active {
		f.calls = append(f.calls, "reactivate:"+id)
	} else {
		f.calls = append(f.calls, "deactivate:"+id)
	}
	return nil
}
func (f *fakeDirectory) Remove(_ context.Context, m Member) error {
	f.calls = append(f.calls, "remove:"+m.ID+":"+m.grantID)
	return nil
}

func newFake() *fakeDirectory {
	return &fakeDirectory{
		roles: []Role{{Key: "superadmin", DisplayName: "Superadmin"}, {Key: "portal", DisplayName: "Portal"}},
		members: []Member{
			{ID: "u1", UserName: "admin", Email: "admin@example.org", DisplayName: "Zoe Admin", Roles: []string{"portal", "superadmin"}, State: StateActive, grantID: "g1"},
			{ID: "u2", UserName: "ada@example.org", Email: "ada@example.org", DisplayName: "Ada Lovelace", Roles: []string{"portal"}, State: StateActive, grantID: "g2"},
			{ID: "u3", UserName: "bob@example.org", Email: "bob@example.org", DisplayName: "Bob", Roles: []string{"portal"}, State: StateInvited, grantID: "g3"},
		},
	}
}

var admin = Actor{User: "admin", Email: "admin@example.org"}

func TestListSortsMembersAndRoles(t *testing.T) {
	got, err := NewService(newFake()).List(context.Background(), Actor{})
	if err != nil {
		t.Fatal(err)
	}
	if got.Roles[0].Key != "portal" || got.Members[0].ID != "u2" || got.Members[2].ID != "u1" {
		t.Errorf("overview = %+v", got)
	}
}

// Un rôle inconnu de la console reste proposé, sans service ni niveau.
func TestListTellsWhatEachRoleOpens(t *testing.T) {
	f := newFake()
	f.roles = append(f.roles, Role{Key: "nexus-read"}, Role{Key: "custom"})
	got, err := NewService(f).List(context.Background(), Actor{})
	if err != nil {
		t.Fatal(err)
	}
	Describe(got.Roles, (*clusters.Base)(nil).CatalogOrLegacy(), nil)
	want := map[string][2]string{"portal": {"console", "use"}, "superadmin": {"console", "administer"}, "nexus-read": {"nexus", "read"}, "custom": {}}
	for _, r := range got.Roles {
		if w := want[r.Key]; r.Service != w[0] || string(r.Level) != w[1] {
			t.Errorf("%s = %q %q, want %v", r.Key, r.Service, r.Level, w)
		}
	}
}

func TestInviteValidatesThenCreates(t *testing.T) {
	f := newFake()
	svc := NewService(f)
	m, err := svc.Invite(context.Background(), Invitation{
		Email: " grace@example.org ", GivenName: "Grace", FamilyName: "Hopper", Roles: []string{"portal", "portal"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if m.ID != "u-new" || m.State != StateInvited || !reflect.DeepEqual(m.Roles, []string{"portal"}) {
		t.Errorf("member = %+v", m)
	}
	if f.invited.Email != "grace@example.org" {
		t.Errorf("invited = %+v", f.invited)
	}

	_, err = svc.Invite(context.Background(), Invitation{Email: "Grace <g@x.org>", Roles: []string{"root"}})
	var verr *ValidationError
	if !errors.As(err, &verr) || !reflect.DeepEqual(verr.Fields, []string{"email", "givenName", "familyName", "roles"}) {
		t.Errorf("err = %v", err)
	}
	if len(f.calls) != 1 {
		t.Errorf("calls = %v", f.calls)
	}
}

func TestUpdateRolesAndActivation(t *testing.T) {
	f := newFake()
	svc := NewService(f)
	roles := []string{"superadmin", "portal"}
	off := false
	m, err := svc.Update(context.Background(), admin, "u2", Change{Roles: &roles, Active: &off})
	if err != nil {
		t.Fatal(err)
	}
	if m.State != StateInactive || !reflect.DeepEqual(m.Roles, []string{"portal", "superadmin"}) {
		t.Errorf("member = %+v", m)
	}
	if !reflect.DeepEqual(f.calls, []string{"roles:u2:g2", "deactivate:u2"}) {
		t.Errorf("calls = %v", f.calls)
	}
	if _, err := svc.Update(context.Background(), admin, "nobody", Change{Active: &off}); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown member: %v", err)
	}
	if _, err := svc.Update(context.Background(), admin, "u3", Change{Active: &off}); !errors.Is(err, ErrInvalid) {
		t.Errorf("deactivating an invitation: %v", err)
	}
	if _, err := svc.Update(context.Background(), admin, "u2", Change{}); !errors.Is(err, ErrInvalid) {
		t.Errorf("empty change: %v", err)
	}
	empty := []string{}
	if _, err := svc.Update(context.Background(), admin, "u2", Change{Roles: &empty}); !errors.Is(err, ErrInvalid) {
		t.Errorf("no role: %v", err)
	}
}

func TestNoSelfLockout(t *testing.T) {
	f := newFake()
	svc := NewService(f)
	portal := []string{"portal"}
	off := false
	for name, err := range map[string]error{
		"own superadmin role": func() error {
			_, err := svc.Update(context.Background(), admin, "u1", Change{Roles: &portal})
			return err
		}(),
		"own deactivation": func() error {
			_, err := svc.Update(context.Background(), admin, "u1", Change{Active: &off})
			return err
		}(),
		"own removal": svc.Remove(context.Background(), Actor{Email: "ADMIN@example.org"}, "u1"),
	} {
		if !errors.Is(err, ErrSelfLockout) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
	if len(f.calls) != 0 {
		t.Errorf("calls = %v", f.calls)
	}
	if err := svc.Remove(context.Background(), admin, "u2"); err != nil || f.calls[0] != "remove:u2:g2" {
		t.Errorf("remove: err=%v calls=%v", err, f.calls)
	}
}
