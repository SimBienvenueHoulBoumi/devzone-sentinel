// Package members gère les membres de la plateforme depuis la console : invitation, rôles, activation.
// Zitadel reste la source de vérité ; ce paquet ne garde aucun état. Les rôles sont ceux du projet Zitadel
// de la plateforme (claim « groups »), l'accès d'un membre est son autorisation (grant) sur ce projet.
package members

import (
	"context"
	"errors"
	"fmt"
	"net/mail"
	"sort"
	"strings"

	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/clusters"
)

// SuperadminRole : rôle qui ouvre la gestion des membres ; un superadmin ne peut pas se le retirer.
const SuperadminRole = "superadmin"

// Limite de longueur des noms saisis (Zitadel accepte 200 caractères).
const maxNameLength = 200

// State : état d'un membre, lu dans Zitadel.
type State string

const (
	// StateActive : compte actif.
	StateActive State = "active"
	// StateInactive : compte désactivé, aucune connexion possible.
	StateInactive State = "inactive"
	// StateInvited : invitation envoyée, compte pas encore initialisé par le membre.
	StateInvited State = "invited"
)

// Role : rôle du projet de la plateforme.
type Role struct {
	Key         string `json:"key"`
	DisplayName string `json:"displayName"`
	// Service et Level : service que le rôle ouvre et niveau d'accès ; vides pour un rôle que la console ne connaît pas.
	Service string `json:"service,omitempty"`
	Level   Level  `json:"level,omitempty"`
	// ServiceTitle : nom affiché du service. Installed : il est en place ; absent tant qu'on ne le sait pas.
	ServiceTitle *clusters.Text `json:"serviceTitle,omitempty"`
	Installed    *bool          `json:"installed,omitempty"`
}

// Member : utilisateur qui a un accès (grant) au projet de la plateforme.
type Member struct {
	ID          string   `json:"id"`
	UserName    string   `json:"userName"`
	Email       string   `json:"email"`
	DisplayName string   `json:"displayName"`
	Roles       []string `json:"roles"`
	State       State    `json:"state"`
	// Self : le membre est l'utilisateur connecté.
	Self bool `json:"self,omitempty"`
	// grantID : autorisation du membre sur le projet ; jamais exposée.
	grantID string
}

// Invitation : nouveau membre à inviter par e-mail, avec ses rôles.
type Invitation struct {
	Email      string   `json:"email"`
	GivenName  string   `json:"givenName"`
	FamilyName string   `json:"familyName"`
	Roles      []string `json:"roles"`
}

// Change : modification d'un membre ; un champ nil reste inchangé.
type Change struct {
	Roles  *[]string `json:"roles,omitempty"`
	Active *bool     `json:"active,omitempty"`
}

// Actor : utilisateur connecté qui fait la demande, tel que transmis par le proxy d'authentification.
type Actor struct {
	User  string
	Email string
}

// Directory : port vers Zitadel. Implémenté par ZitadelDirectory, remplacé par un faux dans les tests.
type Directory interface {
	Roles(ctx context.Context) ([]Role, error)
	Members(ctx context.Context) ([]Member, error)
	Invite(ctx context.Context, inv Invitation) (string, error)
	SetRoles(ctx context.Context, m Member, roles []string) error
	SetActive(ctx context.Context, userID string, active bool) error
	Remove(ctx context.Context, m Member) error
}

var (
	// ErrInvalid : demande invalide (champs signalés par ValidationError).
	ErrInvalid = errors.New("invalid member request")
	// ErrNotFound : aucun membre de la plateforme avec cet identifiant.
	ErrNotFound = errors.New("member not found")
	// ErrSelfLockout : le superadmin se retirerait lui-même l'accès à la gestion.
	ErrSelfLockout = errors.New("self lockout refused")
	// ErrExists : un compte existe déjà pour cet e-mail.
	ErrExists = errors.New("member already exists")
	// ErrDirectory : échec de l'appel à Zitadel ; le détail reste dans les journaux.
	ErrDirectory = errors.New("directory call failed")
)

// ValidationError liste les champs refusés, par nom de champ JSON.
type ValidationError struct {
	Fields []string
}

func (e *ValidationError) Error() string {
	return fmt.Sprintf("%v: %s", ErrInvalid, strings.Join(e.Fields, ","))
}

// Unwrap rattache l'erreur à ErrInvalid.
func (e *ValidationError) Unwrap() error { return ErrInvalid }

// Service applique les règles de la console avant d'appeler Zitadel.
type Service struct {
	dir Directory
}

// NewService crée le service des membres.
func NewService(dir Directory) *Service {
	return &Service{dir: dir}
}

// Overview : rôles proposés et membres, triés par nom affiché puis e-mail.
type Overview struct {
	Roles   []Role   `json:"roles"`
	Members []Member `json:"members"`
}

// List renvoie les rôles du projet et les membres de la plateforme.
func (s *Service) List(ctx context.Context, actor Actor) (Overview, error) {
	roles, err := s.dir.Roles(ctx)
	if err != nil {
		return Overview{}, err
	}
	members, err := s.dir.Members(ctx)
	if err != nil {
		return Overview{}, err
	}
	sort.Slice(roles, func(i, j int) bool { return roles[i].Key < roles[j].Key })
	sort.Slice(members, func(i, j int) bool {
		a, b := strings.ToLower(members[i].DisplayName), strings.ToLower(members[j].DisplayName)
		if a != b {
			return a < b
		}
		return members[i].Email < members[j].Email
	})
	for i := range members {
		if members[i].Roles == nil {
			members[i].Roles = []string{}
		}
		members[i].Self = isSelf(actor, members[i])
	}
	if roles == nil {
		roles = []Role{}
	}
	if members == nil {
		members = []Member{}
	}
	return Overview{Roles: roles, Members: members}, nil
}

// Invite valide l'invitation, crée le compte (Zitadel envoie l'e-mail) et renvoie le membre créé.
func (s *Service) Invite(ctx context.Context, inv Invitation) (Member, error) {
	inv.Email = strings.TrimSpace(inv.Email)
	inv.GivenName = strings.TrimSpace(inv.GivenName)
	inv.FamilyName = strings.TrimSpace(inv.FamilyName)
	var fields []string
	if addr, err := mail.ParseAddress(inv.Email); err != nil || addr.Address != inv.Email || len(inv.Email) > maxNameLength {
		fields = append(fields, "email")
	}
	if inv.GivenName == "" || len(inv.GivenName) > maxNameLength {
		fields = append(fields, "givenName")
	}
	if inv.FamilyName == "" || len(inv.FamilyName) > maxNameLength {
		fields = append(fields, "familyName")
	}
	roles, err := s.checkRoles(ctx, inv.Roles)
	if err != nil {
		if !errors.Is(err, ErrInvalid) {
			return Member{}, err
		}
		fields = append(fields, "roles")
	}
	if len(fields) > 0 {
		return Member{}, &ValidationError{Fields: fields}
	}
	inv.Roles = roles
	id, err := s.dir.Invite(ctx, inv)
	if err != nil {
		return Member{}, err
	}
	return Member{
		ID: id, UserName: inv.Email, Email: inv.Email,
		DisplayName: inv.GivenName + " " + inv.FamilyName, Roles: roles, State: StateInvited,
	}, nil
}

// Update change les rôles et/ou l'activation d'un membre.
func (s *Service) Update(ctx context.Context, actor Actor, id string, ch Change) (Member, error) {
	if ch.Roles == nil && ch.Active == nil {
		return Member{}, &ValidationError{Fields: []string{"roles", "active"}}
	}
	m, err := s.find(ctx, id)
	if err != nil {
		return Member{}, err
	}
	self := isSelf(actor, m)
	m.Self = self
	if ch.Roles != nil {
		roles, err := s.checkRoles(ctx, *ch.Roles)
		if err != nil {
			if errors.Is(err, ErrInvalid) {
				return Member{}, &ValidationError{Fields: []string{"roles"}}
			}
			return Member{}, err
		}
		if self && !contains(roles, SuperadminRole) {
			return Member{}, ErrSelfLockout
		}
		if err := s.dir.SetRoles(ctx, m, roles); err != nil {
			return Member{}, err
		}
		m.Roles = roles
	}
	if ch.Active != nil {
		if self && !*ch.Active {
			return Member{}, ErrSelfLockout
		}
		// Invitation pas encore acceptée : rien à activer ni désactiver, Zitadel refuserait.
		if m.State == StateInvited {
			return Member{}, &ValidationError{Fields: []string{"active"}}
		}
		if err := s.dir.SetActive(ctx, m.ID, *ch.Active); err != nil {
			return Member{}, err
		}
		switch {
		case !*ch.Active:
			m.State = StateInactive
		case m.State == StateInactive:
			m.State = StateActive
		}
	}
	return m, nil
}

// Remove retire l'accès du membre à la plateforme ; son compte Zitadel reste (il peut servir ailleurs).
func (s *Service) Remove(ctx context.Context, actor Actor, id string) error {
	m, err := s.find(ctx, id)
	if err != nil {
		return err
	}
	if isSelf(actor, m) {
		return ErrSelfLockout
	}
	return s.dir.Remove(ctx, m)
}

func (s *Service) find(ctx context.Context, id string) (Member, error) {
	members, err := s.dir.Members(ctx)
	if err != nil {
		return Member{}, err
	}
	for _, m := range members {
		if m.ID == id {
			return m, nil
		}
	}
	return Member{}, ErrNotFound
}

// checkRoles : au moins un rôle, tous parmi ceux du projet ; renvoie la liste sans doublon, triée.
func (s *Service) checkRoles(ctx context.Context, wanted []string) ([]string, error) {
	known, err := s.dir.Roles(ctx)
	if err != nil {
		return nil, err
	}
	allowed := map[string]bool{}
	for _, r := range known {
		allowed[r.Key] = true
	}
	seen := map[string]bool{}
	out := []string{}
	for _, r := range wanted {
		if !allowed[r] {
			return nil, ErrInvalid
		}
		if !seen[r] {
			seen[r] = true
			out = append(out, r)
		}
	}
	if len(out) == 0 {
		return nil, ErrInvalid
	}
	sort.Strings(out)
	return out, nil
}

// isSelf : le membre visé est l'utilisateur connecté (nom, identifiant ou e-mail transmis par le proxy).
func isSelf(actor Actor, m Member) bool {
	if actor.Email != "" && strings.EqualFold(actor.Email, m.Email) {
		return true
	}
	return actor.User != "" && (actor.User == m.ID || strings.EqualFold(actor.User, m.UserName))
}

func contains(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}
