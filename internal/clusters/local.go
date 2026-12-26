package clusters

import (
	"context"
	"crypto/subtle"
	"fmt"
	"time"

	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/events"
)

// EnsureLocalRegistration garde un enregistrement valable pour le cluster qui héberge la console (#168).
// current est le jeton déjà remis au propriétaire (vide sinon) : il est gardé tant que son enregistrement est
// inutilisé et vaut encore au moins minLeft, sinon un nouveau est créé. registered vaut true dès qu'un cluster
// de ce nom est enregistré : plus aucun jeton n'est alors nécessaire.
func (r *Registry) EnsureLocalRegistration(ctx context.Context, name, environment, current string, minLeft time.Duration) (token string, registered bool, err error) {
	if err := ValidateNameEnv(name, environment); err != nil {
		return "", false, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	cm, st, err := r.store.load(ctx)
	if err != nil {
		return "", false, err
	}
	for _, c := range st.Clusters {
		if c.Name == name {
			return "", true, nil
		}
	}
	now := r.now()
	if current != "" {
		hash := hashToken(current)
		valid := false
		for _, reg := range st.Registrations {
			if subtle.ConstantTimeCompare([]byte(reg.TokenHash), []byte(hash)) == 1 && !reg.Used && reg.ExpiresAt.Sub(now) >= minLeft {
				valid = true
			}
		}
		if valid {
			return current, false, nil
		}
	}
	token, err = newToken()
	if err != nil {
		return "", false, err
	}
	id, err := newID()
	if err != nil {
		return "", false, err
	}
	st.Registrations = append(st.Registrations, Registration{
		ID: id, Name: name, Environment: environment, TokenHash: hashToken(token), ExpiresAt: now.Add(RegistrationTTL),
	})
	if err := r.store.save(ctx, cm, st, now); err != nil {
		return "", false, err
	}
	r.log.Info("enregistrement du cluster local créé", "registrationId", id, "cluster", name, "environnement", environment)
	r.publish(events.SourceConsole, events.SeverityInfo, name,
		fmt.Sprintf("enregistrement du cluster local « %s » (%s) préparé pour son propriétaire", name, environment))
	return token, false, nil
}
