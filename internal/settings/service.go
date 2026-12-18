package settings

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/informers"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/cache"

	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/deploy"
	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/events"
)

var (
	// ErrConflict signale une écriture refusée parce que l'objet a changé depuis la lecture (409).
	ErrConflict = errors.New("conflit de version")
	// ErrUnavailable signale que la ConfigMap ou le Secret de réglages n'existe pas, ou ne peut pas être lu (503).
	ErrUnavailable = errors.New("réglages indisponibles")
)

// GitProbe est le client GitLab vu par le service : contrôle de la branche et lecture de l'expiration du jeton.
// Implémentée par deploy.GitLab ; un faux la remplace dans les tests.
type GitProbe interface {
	ProbeBranch(ctx context.Context) error
	TokenExpiry(ctx context.Context) (*time.Time, error)
}

// hostAllowMessage est le message de refus d'un hôte hors de la liste autorisée.
const hostAllowMessage = "Hôte non autorisé"

// Options porte les noms d'objets et le namespace, lus depuis SETTINGS_CONFIGMAP, SETTINGS_SECRET et POD_NAMESPACE.
// AllowedHosts vient de SETTINGS_ALLOWED_HOSTS ; vide, seuls les hôtes des valeurs initiales sont admis.
type Options struct {
	Namespace     string
	ConfigMapName string
	SecretName    string
	AllowedHosts  []string
}

// Service lit et écrit les réglages dans la ConfigMap et le Secret nommés, et tient le magasin à jour.
// Le RBAC n'autorise que ces deux objets : le service ne crée jamais rien et n'accède à rien d'autre.
type Service struct {
	client  kubernetes.Interface
	dyn     dynamic.Interface
	opt     Options
	store   *Store
	git     GitProbe
	bus     events.Publisher
	log     *slog.Logger
	allowed map[string]bool
}

// NewService crée le service. bus peut être nil ; git et dyn aussi, ce qui rend les contrôles d'état « non configuré ».
// La liste des hôtes admis est figée ici : SETTINGS_ALLOWED_HOSTS si elle est posée, sinon les hôtes des valeurs initiales.
func NewService(client kubernetes.Interface, dyn dynamic.Interface, opt Options, store *Store, git GitProbe, bus events.Publisher, log *slog.Logger) *Service {
	if opt.ConfigMapName == "" {
		opt.ConfigMapName = ConfigMapName
	}
	if opt.SecretName == "" {
		opt.SecretName = SecretName
	}
	if log == nil {
		log = slog.Default()
	}
	allowed := map[string]bool{}
	if len(opt.AllowedHosts) > 0 {
		for _, h := range opt.AllowedHosts {
			allowed[strings.ToLower(strings.TrimSpace(h))] = true
		}
	} else {
		initial := store.Snapshot().Settings
		allowed[deploy.HostOf(initial.GitOps.URL)] = true
		allowed[deploy.HostOf(initial.Registry.URL)] = true
	}
	delete(allowed, "")
	return &Service{client: client, dyn: dyn, opt: opt, store: store, git: git, bus: bus, log: log, allowed: allowed}
}

// View est la forme renvoyée par GET /api/settings. Le jeton n'y figure que par sa présence et son expiration.
type View struct {
	GitOps   ViewGitOps   `json:"gitops"`
	Registry ViewRegistry `json:"registry"`
	Repair   ViewRepair   `json:"repair"`
	Activity ViewActivity `json:"activity"`
	Secrets  ViewSecrets  `json:"secrets"`
}

// ViewGitOps est le dépôt GitOps tel qu'affiché.
type ViewGitOps struct {
	URL     string `json:"url"`
	Branch  string `json:"branch"`
	Project string `json:"project"`
}

// ViewRegistry est le registre tel qu'affiché.
type ViewRegistry struct {
	URL     string `json:"url"`
	Project string `json:"project"`
}

// ViewRepair est le mode de réparation tel qu'affiché.
type ViewRepair struct {
	Mode string `json:"mode"`
}

// ViewActivity est le délai de conservation tel qu'affiché (0 : ne jamais supprimer).
type ViewActivity struct {
	RetentionDays int `json:"retentionDays"`
}

// ViewSecrets regroupe les secrets, réduits à leur état.
type ViewSecrets struct {
	GitLabToken TokenStatus `json:"gitlabToken"`
}

// TokenStatus indique si le jeton est présent et quand il expire (null si inconnu).
type TokenStatus struct {
	Present   bool       `json:"present"`
	ExpiresAt *time.Time `json:"expiresAt"`
}

// NewView construit la vue à partir d'un instantané.
func NewView(snap Snapshot) View {
	s := snap.Settings
	return View{
		GitOps:   ViewGitOps{URL: s.GitOps.URL, Branch: s.GitOps.Branch, Project: s.GitOps.Project},
		Registry: ViewRegistry{URL: s.Registry.URL, Project: s.Registry.Project},
		Repair:   ViewRepair{Mode: s.Repair.Mode},
		Activity: ViewActivity{RetentionDays: s.Activity.RetentionDays},
		Secrets: ViewSecrets{GitLabToken: TokenStatus{
			Present:   snap.TokenPresent,
			ExpiresAt: snap.TokenExpiresAt,
		}},
	}
}

// Snapshot renvoie l'état courant du magasin.
func (s *Service) Snapshot() Snapshot {
	return s.store.Snapshot()
}

// View renvoie la vue masquée des réglages.
func (s *Service) View() View {
	return NewView(s.store.Snapshot())
}

// RegistryPrefix renvoie le préfixe d'image courant, utilisé par l'API de déploiement.
func (s *Service) RegistryPrefix() string {
	return s.store.Snapshot().Settings.RegistryPrefix()
}

// GitLabConnection renvoie la connexion GitLab courante : URL, projet, branche et jeton.
// Pourquoi une fonction de paquet : le client GitLab la lit sans dépendre du service, qui dépend lui-même du client.
func GitLabConnection(st *Store) deploy.Connection {
	settings, token, tokenHost := st.gitlabState()
	return deploy.Connection{
		BaseURL:   settings.GitOps.URL,
		Project:   settings.GitOps.Project,
		Branch:    settings.GitOps.Branch,
		Token:     token,
		TokenHost: tokenHost,
	}
}

// checkAllowedHosts refuse, par un champ, toute URL dont l'hôte n'est pas dans la liste admise.
// Pourquoi : une URL arbitraire recevrait des appels sortants (et le jeton, pour GitLab).
func (s *Service) checkAllowedHosts(values map[string]string) []FieldError {
	var errs []FieldError
	for _, key := range []string{KeyGitOpsURL, KeyRegistryURL} {
		if v, ok := values[key]; ok && !s.allowed[deploy.HostOf(v)] {
			errs = append(errs, FieldError{Field: key, Message: hostAllowMessage})
		}
	}
	return errs
}

// hostChanged indique si la mise à jour change l'hôte de gitops.url. La comparaison ignore la casse.
func hostChanged(values map[string]string, currentURL string) bool {
	v, ok := values[KeyGitOpsURL]
	return ok && deploy.HostOf(v) != deploy.HostOf(currentURL)
}

// Update applique une mise à jour partielle des clés du contrat. Il renvoie les champs refusés (sans écrire),
// ErrConflict si la ConfigMap a changé entre la lecture et l'écriture, ou ErrUnavailable si elle est absente.
// Si l'hôte de gitops.url change, le jeton GitLab est effacé d'abord : il ne doit pas suivre le dépôt vers un autre hôte.
func (s *Service) Update(ctx context.Context, actor string, values map[string]string) ([]FieldError, error) {
	if fe := ValidateValues(values); len(fe) > 0 {
		return fe, nil
	}
	if fe := s.checkAllowedHosts(values); len(fe) > 0 {
		return fe, nil
	}
	if len(values) == 0 {
		return nil, nil
	}
	cur := s.store.Snapshot()
	clearToken := cur.TokenPresent && hostChanged(values, cur.Settings.GitOps.URL)
	// Le jeton est effacé avant la ConfigMap : en cas d'échec ultérieur, le plus sûr est qu'il manque.
	if clearToken {
		if err := s.clearToken(ctx); err != nil {
			return nil, err
		}
	}
	cms := s.client.CoreV1().ConfigMaps(s.opt.Namespace)
	cm, err := cms.Get(ctx, s.opt.ConfigMapName, metav1.GetOptions{})
	if err != nil {
		return nil, s.mapWriteErr(err, "lecture de la ConfigMap de réglages")
	}
	if cm.Data == nil {
		cm.Data = map[string]string{}
	}
	for k, v := range values {
		cm.Data[k] = v
	}
	// Update porte le resourceVersion lu : une écriture concurrente donne un conflit, jamais un écrasement silencieux.
	if _, err := cms.Update(ctx, cm, metav1.UpdateOptions{}); err != nil {
		return nil, s.mapWriteErr(err, "écriture de la ConfigMap de réglages")
	}

	next := s.store.Snapshot().Settings
	for k, v := range values {
		next.set(k, v)
	}
	s.store.SetSettings(next)
	fields := sortedKeys(values)
	msg := fmt.Sprintf("réglages modifiés : %s (par %s)", strings.Join(fields, ", "), actor)
	s.log.Info("réglages modifiés", "champs", strings.Join(fields, ","), "auteur", actor)
	if clearToken {
		s.log.Info("jeton GitLab effacé : hôte modifié", "champ", TokenKey, "auteur", actor)
		msg += " ; jeton GitLab effacé (hôte modifié)"
	}
	s.publish(msg)
	return nil, nil
}

// clearToken vide le jeton et son hôte dans le Secret, puis dans le magasin. Aucune valeur n'est journalisée.
func (s *Service) clearToken(ctx context.Context) error {
	secs := s.client.CoreV1().Secrets(s.opt.Namespace)
	sec, err := secs.Get(ctx, s.opt.SecretName, metav1.GetOptions{})
	if err != nil {
		return s.mapWriteErr(err, "lecture du Secret de réglages")
	}
	if sec.Data == nil {
		sec.Data = map[string][]byte{}
	}
	sec.Data[TokenKey] = []byte{}
	delete(sec.Data, TokenHostKey)
	if _, err := secs.Update(ctx, sec, metav1.UpdateOptions{}); err != nil {
		return s.mapWriteErr(err, "écriture du Secret de réglages")
	}
	s.store.SetToken("", "")
	return nil
}

// SetToken écrit le jeton GitLab et l'hôte de gitops.url courant dans le Secret, puis tente de lire son expiration (meilleur effort, 5 s).
// Le jeton n'est jamais journalisé ni renvoyé : seuls le champ et l'auteur apparaissent dans les journaux.
func (s *Service) SetToken(ctx context.Context, actor, token string) (TokenStatus, []FieldError, error) {
	if fe := ValidateToken(token); len(fe) > 0 {
		return TokenStatus{}, fe, nil
	}
	host := deploy.HostOf(s.store.Snapshot().Settings.GitOps.URL)
	secs := s.client.CoreV1().Secrets(s.opt.Namespace)
	sec, err := secs.Get(ctx, s.opt.SecretName, metav1.GetOptions{})
	if err != nil {
		return TokenStatus{}, nil, s.mapWriteErr(err, "lecture du Secret de réglages")
	}
	if sec.Data == nil {
		sec.Data = map[string][]byte{}
	}
	sec.Data[TokenKey] = []byte(token)
	sec.Data[TokenHostKey] = []byte(host)
	if _, err := secs.Update(ctx, sec, metav1.UpdateOptions{}); err != nil {
		return TokenStatus{}, nil, s.mapWriteErr(err, "écriture du Secret de réglages")
	}
	s.store.SetToken(token, host)
	s.refreshExpiry(ctx)
	s.log.Info("jeton GitLab mis à jour", "champ", TokenKey, "auteur", actor)
	s.publish("jeton GitLab mis à jour (par " + actor + ")")
	snap := s.store.Snapshot()
	return TokenStatus{Present: snap.TokenPresent, ExpiresAt: snap.TokenExpiresAt}, nil, nil
}

// refreshExpiry lit l'expiration du jeton courant et la range dans le magasin. Échec silencieux : la date reste inconnue.
func (s *Service) refreshExpiry(ctx context.Context) {
	if s.git == nil {
		return
	}
	cctx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()
	t, err := s.git.TokenExpiry(cctx)
	if err != nil {
		// Le détail reste interne : il ne contient pas le jeton (voir deploy.GitLab).
		s.log.Debug("expiration du jeton inconnue", "err", err)
		s.store.SetTokenExpiry(nil)
		return
	}
	s.store.SetTokenExpiry(t)
}

// Run charge les réglages depuis l'API, puis suit la ConfigMap et le Secret jusqu'à l'annulation de ctx.
// Les informers sont limités au namespace du pod et filtrés par metadata.name : aucun list ni watch plus large.
func (s *Service) Run(ctx context.Context) {
	s.loadInitial(ctx)

	cmFactory := informers.NewSharedInformerFactoryWithOptions(s.client, 0,
		informers.WithNamespace(s.opt.Namespace),
		informers.WithTweakListOptions(nameSelector(s.opt.ConfigMapName)))
	cmFactory.Core().V1().ConfigMaps().Informer().AddEventHandler(cache.ResourceEventHandlerFuncs{
		AddFunc:    s.onConfigMap,
		UpdateFunc: func(_, obj any) { s.onConfigMap(obj) },
	})

	secFactory := informers.NewSharedInformerFactoryWithOptions(s.client, 0,
		informers.WithNamespace(s.opt.Namespace),
		informers.WithTweakListOptions(nameSelector(s.opt.SecretName)))
	secFactory.Core().V1().Secrets().Informer().AddEventHandler(cache.ResourceEventHandlerFuncs{
		AddFunc:    s.onSecret,
		UpdateFunc: func(_, obj any) { s.onSecret(obj) },
	})

	cmFactory.Start(ctx.Done())
	secFactory.Start(ctx.Done())
	<-ctx.Done()
}

// nameSelector restreint une liste ou un watch à un seul objet.
func nameSelector(name string) func(*metav1.ListOptions) {
	return func(o *metav1.ListOptions) {
		o.FieldSelector = fields.OneTermEqualSelector("metadata.name", name).String()
	}
}

// loadInitial lit la ConfigMap et le Secret une fois au démarrage. Une absence n'est pas fatale : les valeurs d'environnement restent.
func (s *Service) loadInitial(ctx context.Context) {
	cm, err := s.client.CoreV1().ConfigMaps(s.opt.Namespace).Get(ctx, s.opt.ConfigMapName, metav1.GetOptions{})
	if err != nil {
		s.log.Warn("ConfigMap de réglages non chargée, valeurs initiales conservées", "absente", apierrors.IsNotFound(err))
	} else {
		s.applyConfigMap(cm.Data)
	}
	sec, err := s.client.CoreV1().Secrets(s.opt.Namespace).Get(ctx, s.opt.SecretName, metav1.GetOptions{})
	if err != nil {
		s.log.Warn("Secret de réglages non chargé, jeton GitLab absent", "absent", apierrors.IsNotFound(err))
	} else {
		s.applySecret(sec.Data)
	}
}

func (s *Service) onConfigMap(obj any) {
	cm, ok := obj.(*corev1.ConfigMap)
	if !ok || cm.Name != s.opt.ConfigMapName {
		return
	}
	s.applyConfigMap(cm.Data)
}

func (s *Service) onSecret(obj any) {
	sec, ok := obj.(*corev1.Secret)
	if !ok || sec.Name != s.opt.SecretName {
		return
	}
	s.applySecret(sec.Data)
}

// applyConfigMap fusionne les clés valides de la ConfigMap dans les réglages courants.
// Une clé invalide est ignorée et signalée par son nom seul : sa valeur ne sort pas dans les journaux.
func (s *Service) applyConfigMap(data map[string]string) {
	values := map[string]string{}
	for _, k := range Keys {
		if v, ok := data[k]; ok && v != "" {
			values[k] = v
		}
	}
	for _, fe := range ValidateValues(values) {
		s.log.Warn("réglage invalide ignoré", "champ", fe.Field)
		delete(values, fe.Field)
	}
	next := s.store.Snapshot().Settings
	for k, v := range values {
		next.set(k, v)
	}
	s.store.SetSettings(next)
}

// applySecret charge le jeton depuis le Secret. Un Secret vide efface le jeton.
func (s *Service) applySecret(data map[string][]byte) {
	s.store.SetToken(string(data[TokenKey]), string(data[TokenHostKey]))
}

// mapWriteErr traduit une erreur de l'API Kubernetes en erreur de service. Le détail reste dans les journaux.
func (s *Service) mapWriteErr(err error, what string) error {
	switch {
	case apierrors.IsConflict(err):
		return ErrConflict
	case apierrors.IsNotFound(err):
		s.log.Error(what+" impossible : objet absent", "err", err)
		return ErrUnavailable
	default:
		s.log.Error(what+" impossible", "err", err)
		return fmt.Errorf("%s: %w", what, err)
	}
}

// publish envoie un événement de réglage à la console. Le message ne contient que des noms de champs, jamais de valeur.
func (s *Service) publish(msg string) {
	if s.bus == nil {
		return
	}
	s.bus.Publish(events.Event{
		Source:   events.SourceConsole,
		Kind:     events.KindSettings,
		Severity: events.SeverityInfo,
		Subject:  "réglages",
		Message:  msg,
	})
}

// sortedKeys renvoie les clés triées, pour des messages stables.
func sortedKeys(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
