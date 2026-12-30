// Package updates compare les versions en service aux versions disponibles et applique une mise à jour à la demande.
// Jamais d'office : les versions disponibles viennent de l'installeur (ConfigMap) ou de la dernière publication
// (Online), et l'administrateur lance la mise à jour.
package updates

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"

	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/clusters"
	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/events"
)

// Clés de la ConfigMap des versions disponibles, écrites par l'installeur.
const (
	KeyAgent    = "agent"
	KeySentinel = "sentinel"
	KeyWeb      = "web"
)

var keys = []string{KeyAgent, KeySentinel, KeyWeb}

// ErrNothingToApply : aucune version plus récente n'est disponible.
var ErrNothingToApply = errors.New("no update available")

// versionPattern : seules les versions publiées (tags vX.Y.Z) comptent ; une autre valeur est ignorée.
var versionPattern = regexp.MustCompile(`^v(\d{1,4})\.(\d{1,4})\.(\d{1,4})$`)

// Component est une pièce de la plateforme : version en service, version disponible, mise à jour possible.
type Component struct {
	Current   string `json:"current"`
	Available string `json:"available"`
	Update    bool   `json:"update"`
}

// AgentComponent est l'agent d'un cluster enregistré.
type AgentComponent struct {
	Component
	ClusterID string `json:"clusterId"`
	Cluster   string `json:"cluster"`
	Connected bool   `json:"connected"`
}

// Status est l'état des versions de la plateforme.
type Status struct {
	Console Component        `json:"console"`
	Web     Component        `json:"web"`
	Agents  []AgentComponent `json:"agents"`
	// Available : au moins une pièce a une version plus récente à appliquer.
	Available bool `json:"available"`
}

// Upgrader envoie l'instruction signée de mise à jour à l'agent d'un cluster.
type Upgrader func(ctx context.Context, clusterID, actor, version string) error

// Clusters liste les clusters enregistrés avec la version de leur agent.
type Clusters interface {
	List(ctx context.Context) ([]clusters.View, error)
}

// Options nomme la ConfigMap des versions et les déploiements de la console (manifeste devzonectl console install).
type Options struct {
	Namespace         string
	ReleaseConfigMap  string
	ConsoleDeployment string
	ConsoleContainer  string
	WebDeployment     string
	WebContainer      string
}

// Service lit les versions et applique une mise à jour.
type Service struct {
	client   kubernetes.Interface
	opts     Options
	clusters Clusters
	upgrader Upgrader
	bus      events.Publisher
	online   *Online
}

// NewService renvoie le service ; clusters, upgrader et bus peuvent être nil (pas d'agent ni d'activité).
func NewService(client kubernetes.Interface, opts Options, cl Clusters, up Upgrader, bus events.Publisher) *Service {
	return &Service{client: client, opts: opts, clusters: cl, upgrader: up, bus: bus}
}

// WithOnline ajoute les versions publiées à celles de l'installeur.
func (s *Service) WithOnline(o *Online) *Service {
	s.online = o
	return s
}

// Status lit les versions en service et disponibles.
func (s *Service) Status(ctx context.Context) (Status, error) {
	consoleImage, err := s.image(ctx, s.opts.ConsoleDeployment, s.opts.ConsoleContainer)
	if err != nil {
		return Status{}, err
	}
	release, err := s.release(ctx, consoleImage)
	if err != nil {
		return Status{}, err
	}
	webImage, err := s.image(ctx, s.opts.WebDeployment, s.opts.WebContainer)
	if err != nil {
		return Status{}, err
	}
	st := Status{
		Console: component(Tag(consoleImage), release[KeySentinel]),
		Web:     component(Tag(webImage), release[KeyWeb]),
		Agents:  []AgentComponent{},
	}
	if s.clusters != nil {
		views, err := s.clusters.List(ctx)
		if err != nil {
			return Status{}, err
		}
		for _, v := range views {
			a := AgentComponent{
				Component: component(v.AgentVersion, release[KeyAgent]),
				ClusterID: v.ID,
				Cluster:   v.Name,
				Connected: v.Status == clusters.StatusConnected,
			}
			// Pourquoi exiger la connexion : l'instruction ne part que vers un agent joignable.
			a.Update = a.Update && a.Connected
			st.Agents = append(st.Agents, a)
		}
	}
	st.Available = st.Console.Update || st.Web.Update
	for _, a := range st.Agents {
		st.Available = st.Available || a.Update
	}
	return st, nil
}

// Result résume une mise à jour lancée.
type Result struct {
	Agents  int  `json:"agents"`
	Web     bool `json:"web"`
	Console bool `json:"console"`
}

// Apply lance la mise à jour : les agents en retard d'abord, puis l'interface, puis la console, qui redémarre en
// dernier (sa réponse part avant que le nouveau pod ne la remplace).
func (s *Service) Apply(ctx context.Context, actor string) (Result, error) {
	st, err := s.Status(ctx)
	if err != nil {
		return Result{}, err
	}
	if !st.Available {
		return Result{}, ErrNothingToApply
	}
	var res Result
	for _, a := range st.Agents {
		if !a.Update || s.upgrader == nil {
			continue
		}
		if err := s.upgrader(ctx, a.ClusterID, actor, a.Available); err != nil {
			s.publish(events.SeverityWarning, fmt.Sprintf("agent upgrade of cluster %q not sent: %v", a.Cluster, err))
			continue
		}
		res.Agents++
	}
	if st.Web.Update {
		if err := s.setTag(ctx, s.opts.WebDeployment, s.opts.WebContainer, st.Web.Available); err != nil {
			return res, err
		}
		res.Web = true
	}
	if st.Console.Update {
		if err := s.setTag(ctx, s.opts.ConsoleDeployment, s.opts.ConsoleContainer, st.Console.Available); err != nil {
			return res, err
		}
		res.Console = true
	}
	s.publish(events.SeverityInfo, fmt.Sprintf("platform update started by %s: %d agent(s), web %t, console %t",
		actorOrUnknown(actor), res.Agents, res.Web, res.Console))
	return res, nil
}

// publicImages : registre où chaque version publiée existe.
const publicImages = "ghcr.io/simbienvenuehoulboumi/"

// release renvoie les versions disponibles, de l'installeur ou publiées. Une console installée depuis le registre
// d'une organisation (paquet hors ligne) ne suit que son installeur : les images publiées n'y sont pas forcément.
func (s *Service) release(ctx context.Context, consoleImage string) (map[string]string, error) {
	installer, err := s.installerRelease(ctx)
	if err != nil || s.online == nil || !strings.HasPrefix(consoleImage, publicImages) {
		return installer, err
	}
	return newest(installer, s.online.Latest()), nil
}

// installerRelease lit les versions déposées par l'installeur ; absente, la ConfigMap ne propose rien.
func (s *Service) installerRelease(ctx context.Context) (map[string]string, error) {
	cm, err := s.client.CoreV1().ConfigMaps(s.opts.Namespace).Get(ctx, s.opts.ReleaseConfigMap, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return map[string]string{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("configmap %s: %w", s.opts.ReleaseConfigMap, err)
	}
	return cm.Data, nil
}

// image renvoie l'image du conteneur d'un déploiement de la console ; absent, une chaîne vide.
func (s *Service) image(ctx context.Context, deployment, container string) (string, error) {
	d, err := s.client.AppsV1().Deployments(s.opts.Namespace).Get(ctx, deployment, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("deployment %s: %w", deployment, err)
	}
	for _, c := range d.Spec.Template.Spec.Containers {
		if c.Name == container {
			return c.Image, nil
		}
	}
	return "", nil
}

// setTag passe le conteneur au tag version, dans le même dépôt (registre du paquet hors ligne compris).
func (s *Service) setTag(ctx context.Context, deployment, container, version string) error {
	current, err := s.image(ctx, deployment, container)
	if err != nil {
		return err
	}
	repo := Repository(current)
	if repo == "" || !versionPattern.MatchString(version) {
		return fmt.Errorf("deployment %s: cannot move %q to %q", deployment, current, version)
	}
	patch, err := json.Marshal(map[string]any{
		"spec": map[string]any{"template": map[string]any{"spec": map[string]any{
			"containers": []map[string]string{{"name": container, "image": repo + ":" + version}},
		}}},
	})
	if err != nil {
		return err
	}
	_, err = s.client.AppsV1().Deployments(s.opts.Namespace).Patch(ctx, deployment, types.StrategicMergePatchType, patch, metav1.PatchOptions{})
	if err != nil {
		return fmt.Errorf("patch deployment %s: %w", deployment, err)
	}
	return nil
}

func (s *Service) publish(severity events.Severity, message string) {
	if s.bus == nil {
		return
	}
	s.bus.Publish(events.Event{Source: events.SourceSentinel, Kind: events.KindSettings, Severity: severity,
		Subject: "platform/update", Message: message})
}

func actorOrUnknown(actor string) string {
	if strings.TrimSpace(actor) == "" {
		return "an administrator"
	}
	return actor
}

// component compare une version en service à la version disponible : mise à jour seulement vers plus récent.
func component(current, available string) Component {
	c := Component{Current: current}
	if versionPattern.MatchString(available) {
		c.Available = available
		c.Update = Newer(available, current)
	}
	return c
}

// Newer indique si a est une version publiée plus récente que b ; b illisible (dev, vide), jamais.
func Newer(a, b string) bool {
	va, okA := parse(a)
	vb, okB := parse(b)
	if !okA || !okB {
		return false
	}
	for i := range va {
		if va[i] != vb[i] {
			return va[i] > vb[i]
		}
	}
	return false
}

func parse(v string) ([3]int, bool) {
	m := versionPattern.FindStringSubmatch(v)
	if m == nil {
		return [3]int{}, false
	}
	var out [3]int
	for i := range out {
		out[i], _ = strconv.Atoi(m[i+1])
	}
	return out, true
}

// Tag renvoie le tag d'une image (sans empreinte) ; sans tag, une chaîne vide.
func Tag(image string) string {
	if i := strings.Index(image, "@"); i >= 0 {
		image = image[:i]
	}
	slash := strings.LastIndex(image, "/")
	if i := strings.LastIndex(image, ":"); i > slash {
		return image[i+1:]
	}
	return ""
}

// Repository renvoie l'image sans tag ni empreinte ; le port éventuel du registre est gardé.
func Repository(image string) string {
	if i := strings.Index(image, "@"); i >= 0 {
		image = image[:i]
	}
	slash := strings.LastIndex(image, "/")
	if i := strings.LastIndex(image, ":"); i > slash {
		image = image[:i]
	}
	return image
}
