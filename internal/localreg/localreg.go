// Package localreg remet au propriétaire du cluster qui héberge la console un jeton d'enregistrement de ce
// cluster (#168), sans passer par l'onboarding : le jeton est écrit dans un Secret du namespace de la console,
// que seul un administrateur du cluster peut lire. devzonectl console connect le lit et installe l'agent.
package localreg

import (
	"context"
	"log/slog"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	corev1client "k8s.io/client-go/kubernetes/typed/core/v1"
)

// TokenKey : clé du jeton dans le Secret.
const TokenKey = "token"

const (
	// minLeft : un jeton qui expire dans moins de 20 min est remplacé, le propriétaire a le temps de s'en servir.
	minLeft = 20 * time.Minute
	every   = 5 * time.Minute
)

// Registry : ce que localreg demande au registre des clusters.
type Registry interface {
	EnsureLocalRegistration(ctx context.Context, name, environment, current string, minLeft time.Duration) (string, bool, error)
}

// Keeper tient le Secret à jour.
type Keeper struct {
	Registry    Registry
	Secrets     corev1client.SecretInterface
	SecretName  string
	Name        string
	Environment string
	Log         *slog.Logger
}

// Sync met le Secret en accord avec le registre : jeton valable tant que le cluster n'est pas enregistré, vide après.
// Le Secret est créé par devzonectl console install ; absent, rien n'est fait.
func (k *Keeper) Sync(ctx context.Context) error {
	s, err := k.Secrets.Get(ctx, k.SecretName, metav1.GetOptions{})
	if err != nil {
		return err
	}
	current := string(s.Data[TokenKey])
	token, registered, err := k.Registry.EnsureLocalRegistration(ctx, k.Name, k.Environment, current, minLeft)
	if err != nil {
		return err
	}
	if registered {
		token = ""
	}
	if token == current {
		return nil
	}
	if s.Data == nil {
		s.Data = map[string][]byte{}
	}
	if token == "" {
		delete(s.Data, TokenKey)
	} else {
		s.Data[TokenKey] = []byte(token)
	}
	_, err = k.Secrets.Update(ctx, s, metav1.UpdateOptions{})
	return err
}

// Run synchronise tout de suite, puis toutes les 5 min, jusqu'à l'arrêt.
func (k *Keeper) Run(ctx context.Context) {
	for {
		if err := k.Sync(ctx); err != nil {
			k.Log.Warn("enregistrement du cluster local", "cluster", k.Name, "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(every):
		}
	}
}
