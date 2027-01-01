package clusters

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
)

// DefaultConfigMapName est le nom de la ConfigMap du registre quand CLUSTERS_CONFIGMAP est vide.
const DefaultConfigMapName = "sentinel-clusters"

// Clés de la ConfigMap : chacune contient un tableau JSON. Les deux tiennent dans une seule écriture,
// ce qui rend la consommation d'un jeton d'enregistrement et la création du cluster indivisibles.
const (
	keyClusters      = "clusters"
	keyRegistrations = "registrations"
)

var (
	// ErrUnauthorized signale un jeton inconnu, expiré, déjà utilisé ou sans agent associé (401, sans détail).
	ErrUnauthorized = errors.New("unauthorized")
	// ErrConflict signale une écriture refusée parce que la ConfigMap a changé depuis la lecture (409 ou 401 à l'échange).
	ErrConflict = errors.New("version conflict")
	// ErrUnavailable signale que la ConfigMap du registre est absente ou illisible (503).
	ErrUnavailable = errors.New("registry unavailable")
	// ErrInvalid signale une demande hors règles (nom ou environnement incorrect).
	ErrInvalid = errors.New("invalid request")
)

// Cluster est un cluster enregistré. TokenHash est l'empreinte du jeton propre à l'agent : jamais le jeton.
type Cluster struct {
	ID          string    `json:"id"`
	Name        string    `json:"name"`
	Environment string    `json:"environment"`
	TokenHash   string    `json:"tokenHash"`
	CreatedAt   time.Time `json:"createdAt"`
	// Installed : son socle a été sain au moins une fois. La console reste alors ouverte, même en panne.
	Installed bool `json:"installed,omitempty"`
}

// Registration est un enregistrement en attente. Il n'est valable qu'une fois, jusqu'à ExpiresAt.
type Registration struct {
	ID          string    `json:"registrationId"`
	Name        string    `json:"name"`
	Environment string    `json:"environment"`
	TokenHash   string    `json:"tokenHash"`
	ExpiresAt   time.Time `json:"expiresAt"`
	Used        bool      `json:"used"`
}

// state est le contenu du registre, tel qu'il est lu et écrit dans la ConfigMap.
type state struct {
	Clusters      []Cluster
	Registrations []Registration
}

// Store lit et écrit le registre dans une ConfigMap nommée. Il ne crée jamais la ConfigMap (elle est posée par Ansible),
// et n'écrit qu'avec Update : le resourceVersion lu garantit qu'une écriture concurrente donne un conflit.
type Store struct {
	client    kubernetes.Interface
	namespace string
	name      string
	log       *slog.Logger
}

// NewStore crée le magasin. Un nom vide prend la valeur par défaut DefaultConfigMapName.
func NewStore(client kubernetes.Interface, namespace, name string, log *slog.Logger) *Store {
	if name == "" {
		name = DefaultConfigMapName
	}
	if log == nil {
		log = slog.Default()
	}
	return &Store{client: client, namespace: namespace, name: name, log: log}
}

// load lit la ConfigMap et son contenu. Le détail d'une erreur reste dans les journaux, jamais dans la réponse.
func (s *Store) load(ctx context.Context) (*corev1.ConfigMap, state, error) {
	cm, err := s.client.CoreV1().ConfigMaps(s.namespace).Get(ctx, s.name, metav1.GetOptions{})
	if err != nil {
		return nil, state{}, s.mapErr(err, "read the registry ConfigMap")
	}
	var st state
	if raw := cm.Data[keyClusters]; raw != "" {
		if err := json.Unmarshal([]byte(raw), &st.Clusters); err != nil {
			s.log.Error("unreadable cluster registry", "key", keyClusters, "err", err)
			return nil, state{}, ErrUnavailable
		}
	}
	if raw := cm.Data[keyRegistrations]; raw != "" {
		if err := json.Unmarshal([]byte(raw), &st.Registrations); err != nil {
			s.log.Error("unreadable pending registrations", "key", keyRegistrations, "err", err)
			return nil, state{}, ErrUnavailable
		}
	}
	return cm, st, nil
}

// save écrit l'état dans la ConfigMap lue par load. Les enregistrements expirés sont retirés à chaque écriture.
// Pourquoi retirer ici : le registre reste petit sans tâche de nettoyage séparée, et un jeton expiré n'a plus d'usage.
func (s *Store) save(ctx context.Context, cm *corev1.ConfigMap, st state, now time.Time) error {
	kept := st.Registrations[:0]
	for _, r := range st.Registrations {
		if now.Before(r.ExpiresAt) {
			kept = append(kept, r)
		}
	}
	st.Registrations = kept

	clustersRaw, err := json.Marshal(nonNilClusters(st.Clusters))
	if err != nil {
		return fmt.Errorf("serialize clusters: %w", err)
	}
	regsRaw, err := json.Marshal(nonNilRegistrations(st.Registrations))
	if err != nil {
		return fmt.Errorf("serialize registrations: %w", err)
	}
	if cm.Data == nil {
		cm.Data = map[string]string{}
	}
	cm.Data[keyClusters] = string(clustersRaw)
	cm.Data[keyRegistrations] = string(regsRaw)
	if _, err := s.client.CoreV1().ConfigMaps(s.namespace).Update(ctx, cm, metav1.UpdateOptions{}); err != nil {
		return s.mapErr(err, "write the registry ConfigMap")
	}
	return nil
}

// mapErr traduit une erreur de l'API Kubernetes. Le détail est journalisé, pas renvoyé.
func (s *Store) mapErr(err error, what string) error {
	switch {
	case apierrors.IsConflict(err):
		return ErrConflict
	case apierrors.IsNotFound(err):
		s.log.Error(what+" failed: object absent", "err", err)
		return ErrUnavailable
	default:
		s.log.Error(what+" failed", "err", err)
		return fmt.Errorf("%s: %w", what, err)
	}
}

// nonNilClusters et nonNilRegistrations garantissent un tableau JSON "[]" et non "null".
func nonNilClusters(c []Cluster) []Cluster {
	if c == nil {
		return []Cluster{}
	}
	return c
}

func nonNilRegistrations(r []Registration) []Registration {
	if r == nil {
		return []Registration{}
	}
	return r
}
