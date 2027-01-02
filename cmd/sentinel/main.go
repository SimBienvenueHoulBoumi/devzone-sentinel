package main

import (
	"context"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"

	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/activity"
	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/alertmanager"
	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/api"
	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/audit"
	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/clusters"
	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/config"
	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/deploy"
	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/events"
	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/kube"
	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/links"
	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/localreg"
	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/members"
	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/metrics"
	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/remote"
	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/repair"
	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/saturation"
	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/settings"
	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/updates"
	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/watch"
)

var version = "dev"

func main() {
	logger := slog.New(slog.NewTextHandler(os.Stdout, nil))
	slog.SetDefault(logger)
	logger.Info("starting devzone-sentinel", "version", version)

	cfg, err := config.Load()
	if err != nil {
		logger.Error("failed to load config", "err", err)
		os.Exit(1)
	}

	restCfg, outOfCluster, err := kube.Load()
	if err != nil {
		logger.Error("failed to load kubernetes config", "err", err)
		os.Exit(1)
	}
	if outOfCluster {
		cfg.DryRun = kube.DryRun(cfg.DryRun, true, os.LookupEnv)
		logger.Info("running outside a cluster: kubeconfig in use", "host", restCfg.Host, "dryRun", cfg.DryRun)
	}
	client, err := kubernetes.NewForConfig(restCfg)
	if err != nil {
		logger.Error("failed to create kubernetes client", "err", err)
		os.Exit(1)
	}

	// Événements : le bus est partagé par les producteurs (watch, repair, saturation) et par l'API.
	bus := events.NewBus(events.DefaultCapacity, time.Now)
	// Les événements sont persistés dans METRICS_DIR, à côté des métriques, et rechargés avant tout producteur.
	eventsPersister := events.NewPersister(cfg.MetricsDir, bus, logger)
	if err := eventsPersister.Load(); err != nil {
		// Un instantané illisible ne doit pas empêcher le démarrage : on repart à vide.
		logger.Warn("events snapshot ignored", "err", err)
	}
	if n := bus.CloseOpen("closed at console restart, raised again if it persists"); n > 0 {
		logger.Info("open alerts closed at start-up", "count", n)
	}

	store := watch.NewStore()
	watcher := watch.NewWatcher(client, store, cfg.NotReadyAfter).WithEvents(bus)
	history := repair.NewHistory(500)
	restarter := repair.NewKubeRestarter(client)
	recorder := repair.NewKubeEventRecorder(client)
	ownNamespace := os.Getenv("POD_NAMESPACE")
	rep := repair.NewRepairer(store, history, restarter, recorder, cfg, ownNamespace).WithEvents(bus).
		WithIdentityNamespace(identityNamespace(os.Getenv("ZITADEL_URL")))

	// Métriques : le magasin est rechargé avant la première collecte pour que les courbes reprennent où elles s'étaient arrêtées.
	metricsStore := metrics.NewStore(cfg.MetricsRetention, cfg.MetricsInterval)
	persister := metrics.NewPersister(cfg.MetricsDir, metricsStore, logger)
	if err := persister.Load(time.Now()); err != nil {
		// Un instantané illisible ne doit pas empêcher le démarrage : on repart à vide.
		logger.Warn("metrics snapshot ignored", "err", err)
	}
	collector := metrics.NewCollector(metrics.NewKubeSource(client), metricsStore, cfg.MetricsInterval, logger)
	// Saturation : lit les mesures du magasin et publie les débuts et fins de saturation des nœuds.
	detector := saturation.NewDetector(metricsStore, bus, cfg.SaturationPercent, cfg.SaturationSamples, cfg.MetricsInterval, time.Now())

	// Déploiement : les écritures passent par GitLab (jamais par Kubernetes) ; le jeton n'est lu qu'au moment d'écrire.
	dynClient, err := dynamic.NewForConfig(restCfg)
	if err != nil {
		logger.Error("failed to create dynamic kubernetes client", "err", err)
		os.Exit(1)
	}
	// Réglages : le magasin part des variables d'environnement ; la ConfigMap et le Secret les remplacent dès leur lecture.
	// Le client GitLab lit URL, projet, branche et jeton à chaque écriture ; le mode de réparation suit le magasin à chaud.
	settingsStore := settings.NewStore(settings.FromEnv(cfg))
	settingsStore.OnChange(func(snap settings.Snapshot) { rep.SetMode(repair.Mode(snap.Settings.Repair.Mode)) })
	gitlab := deploy.NewGitLab(cfg.DeployGitLabURL, cfg.DeployProject, cfg.DeployTokenFile).
		WithConnection(func() deploy.Connection { return settings.GitLabConnection(settingsStore) })
	settingsSvc := settings.NewService(client, dynClient, settings.Options{
		Namespace:     ownNamespace,
		ConfigMapName: os.Getenv("SETTINGS_CONFIGMAP"),
		SecretName:    os.Getenv("SETTINGS_SECRET"),
		// Hôtes admis pour gitops.url et registry.url ; vide, seuls les hôtes des valeurs d'environnement le sont.
		AllowedHosts: settings.ParseHosts(os.Getenv("SETTINGS_ALLOWED_HOSTS")),
	}, settingsStore, gitlab, bus, logger)

	// Registre des clusters : la ConfigMap est lue et écrite dans le namespace du pod, jamais créée.
	// PLATFORM_URL figure dans la commande d'installation donnée à l'utilisateur.
	clusterStore := clusters.NewStore(client, ownNamespace, os.Getenv("CLUSTERS_CONFIGMAP"), logger)
	clusterRegistry := clusters.NewRegistry(clusterStore, bus, logger, time.Now).WithLocal(os.Getenv("LOCAL_CLUSTER_NAME"))
	platformURL := os.Getenv("PLATFORM_URL")
	logger.Info("cluster registry", "configmap", os.Getenv("CLUSTERS_CONFIGMAP"), "platform_configured", platformURL != "")

	// Signed instructions: without a key file, audit routes stay unavailable and the agent learns no key.
	var auditSvc *audit.Service
	if cfg.AgentSigningKeyFile != "" {
		signer, err := audit.LoadSigner(cfg.AgentSigningKeyFile)
		if err != nil {
			// Never log the key or its content.
			logger.Error("unreadable instruction signing key", "err", err)
			os.Exit(1)
		}
		auditSvc = audit.NewService(clusterRegistry, signer, bus, logger, time.Now)
	}
	logger.Info("signed instructions", "enabled", auditSvc != nil)
	// Réparations confiées à l'agent du cluster qui héberge la console (#233).
	if name := os.Getenv("LOCAL_CLUSTER_NAME"); name != "" && auditSvc != nil {
		rep.WithAgent(audit.NewLocalAgent(auditSvc, clusterRegistry, name))
	}

	logger.Info("deployment API", "gitlab_configured", cfg.DeployGitLabURL != "" && cfg.DeployProject != "" && cfg.DeployTokenFile != "")
	deployDeps := api.DeployDeps{
		Git:            gitlab,
		Apps:           deploy.NewArgoReader(dynClient),
		Cluster:        deploy.NewClusterReader(cfg.ClusterName, client),
		Options:        deploy.Options{Registry: cfg.DeployRegistry, Namespaces: cfg.DeployNamespaces, Roles: cfg.DeployRoles},
		Domain:         cfg.DeployDomain,
		RegistryPrefix: settingsSvc.RegistryPrefix,
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Liens du portail : Ingress, plus les IngressRoute Traefik si leur CRD est présent.
	linkSources := []links.LinkSource{links.NewIngressLinkSource(watcher.IngressLister())}
	if ok, err := links.IngressRouteAvailable(client.Discovery()); err != nil {
		logger.Warn("IngressRoute discovery failed, source ignored", "err", err)
	} else if ok {
		linkSources = append(linkSources, links.NewIngressRouteLinkSource(links.StartIngressRouteLister(ctx, dynClient)))
	} else {
		logger.Info("IngressRoute CRD absent, source ignored")
	}

	// Le jeton des sondes n'est jamais journalisé : on indique seulement si la route est active.
	logger.Info("POST /api/events", "enabled", cfg.EventsToken != "")
	handler := api.NewHandler(store, history, links.NewMergedLinkSource(linkSources...), cfg.GroupsHeader).
		WithMetrics(metricsStore).
		WithEvents(bus, cfg.EventsToken).
		WithDeploy(deployDeps).
		WithSettings(settingsSvc).
		WithRepairs(rep).
		WithClusters(clusterRegistry, platformURL).
		// Autorité privée du certificat de la plateforme : publiée aux agents, son empreinte dans la commande.
		WithPlatformCA(os.Getenv("PLATFORM_CA_FILE")).
		WithAudit(auditSvc)
	// Clusters distants (#291) : leur agent rapporte leur état, la console ne s'y connecte jamais.
	var supervisor *remote.Supervisor
	if auditSvc != nil {
		supervisor = remote.New(clusterRegistry, auditSvc, remote.Options{
			NotReadyAfter: cfg.NotReadyAfter, Retention: cfg.MetricsRetention,
			SaturationPercent: cfg.SaturationPercent, SaturationSamples: cfg.SaturationSamples,
		}, logger, time.Now)
		auditSvc.WithSupervision(supervisor.Handle)
		handler = handler.WithRemote(supervisor)
	}
	// Mises à jour à la demande (#220) : seulement dans le cluster, où vivent les déploiements de la console.
	var online *updates.Online
	if ownNamespace != "" {
		var upgrader updates.Upgrader
		if auditSvc != nil {
			upgrader = func(ctx context.Context, clusterID, actor, version string) error {
				_, err := auditSvc.RequestUpgrade(ctx, clusterID, actor, version)
				return err
			}
		}
		if cfg.UpdateCheckURL != "" {
			online = updates.NewOnline(cfg.UpdateCheckURL, logger)
		}
		handler = handler.WithUpdates(updates.NewService(client, updates.Options{
			Namespace:         ownNamespace,
			ReleaseConfigMap:  cfg.ReleaseConfigMap,
			ConsoleDeployment: cfg.ConsoleDeployment,
			ConsoleContainer:  cfg.ConsoleDeployment,
			WebDeployment:     cfg.WebDeployment,
			WebContainer:      cfg.WebDeployment,
		}, clusterRegistry, upgrader, bus).WithOnline(online))
	}
	// En local sans registre, le cluster du kubeconfig compte comme connecté : la console s'ouvre (#99).
	if outOfCluster && os.Getenv("CLUSTERS_CONFIGMAP") == "" {
		handler = handler.WithLocalCluster()
		logger.Info("local run without cluster registry: kubeconfig cluster reported connected")
	}
	// Gestion des membres : active seulement si Zitadel est réglé (adresse, projet, jeton du compte de service).
	if zitadelURL := os.Getenv("ZITADEL_URL"); zitadelURL != "" && os.Getenv("ZITADEL_PROJECT_ID") != "" && os.Getenv("ZITADEL_TOKEN_FILE") != "" {
		dir, err := members.NewZitadelDirectory(zitadelURL, os.Getenv("ZITADEL_HOST"), os.Getenv("ZITADEL_PROJECT_ID"),
			os.Getenv("ZITADEL_TOKEN_FILE"), os.Getenv("ZITADEL_CA_FILE"))
		if err != nil {
			logger.Error("members disabled: zitadel client", "err", err)
		} else {
			handler = handler.WithMembers(members.NewService(dir))
		}
	}
	logger.Info("members API", "enabled", os.Getenv("ZITADEL_URL") != "")
	srv := &http.Server{Addr: cfg.ListenAddr, Handler: handler}

	transitions := watcher.Subscribe()
	go collector.Run(ctx)
	if supervisor != nil {
		go supervisor.Run(ctx)
	}
	if online != nil {
		go online.Run(ctx)
	}
	go detector.Run(ctx)
	go persister.Run(ctx)
	go eventsPersister.Run(ctx)
	// Alertes du module facultatif « monitoring » ; hors du cluster, son service n'est pas joignable.
	if !outOfCluster {
		go alertmanager.New(alertmanager.DefaultURL, bus, logger).Run(ctx)
	}
	go func() {
		logger.Info("starting watcher")
		if err := watcher.Run(ctx); err != nil {
			logger.Error("watcher stopped with error", "err", err)
			cancel()
		}
	}()
	go rep.Run(ctx, transitions)
	// Rechargement à chaud : ConfigMap et Secret sont suivis par des informers filtrés sur leur nom.
	go settingsSvc.Run(ctx)
	// Ménage de l'activité : retire ce qui est résolu depuis plus que le délai réglé (relu à chaque passage).
	pruner := activity.NewPruner(bus, history,
		func() int { return settingsStore.Snapshot().Settings.Activity.RetentionDays },
		cfg.ActivityPruneInterval, eventsPersister.Save, logger)
	go pruner.Run(ctx)
	// Balayage des agents : publie l'injoignabilité des clusters qui ne donnent plus signe de vie.
	go clusterRegistry.Run(ctx)
	// Cluster qui héberge la console (#168) : son propriétaire reçoit un jeton d'enregistrement sans onboarding.
	if name := os.Getenv("LOCAL_CLUSTER_NAME"); name != "" && ownNamespace != "" {
		env := os.Getenv("LOCAL_CLUSTER_ENVIRONMENT")
		if env == "" {
			env = "dev"
		}
		secret := os.Getenv("LOCAL_REGISTRATION_SECRET")
		if secret == "" {
			secret = "sentinel-local-registration"
		}
		keeper := &localreg.Keeper{Registry: clusterRegistry, Secrets: client.CoreV1().Secrets(ownNamespace),
			SecretName: secret, Name: name, Environment: env, Log: logger}
		go keeper.Run(ctx)
		logger.Info("local cluster registration", "cluster", name, "secret", secret)
	}

	go func() {
		logger.Info("starting http server", "addr", cfg.ListenAddr)
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			logger.Error("http server error", "err", err)
			cancel()
		}
	}()

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGTERM, syscall.SIGINT)
	<-sigCh
	logger.Info("shutdown requested")
	cancel()

	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer shutdownCancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		logger.Error("http server shutdown error", "err", err)
	}
	// Dernier instantané à l'arrêt : sans lui, jusqu'à 5 min de courbes seraient perdues.
	if err := persister.Save(); err != nil {
		logger.Error("final metrics save failed", "err", err)
	}
	// Même principe pour les événements : le dernier état du journal doit survivre à l'arrêt.
	if err := eventsPersister.Save(); err != nil {
		logger.Error("final events save failed", "err", err)
	}
}

// identityNamespace lit le namespace de Zitadel dans son adresse interne (http://zitadel.<namespace>.svc…) ; vide si
// l'adresse n'est pas celle d'un Service du cluster.
func identityNamespace(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	parts := strings.Split(u.Hostname(), ".")
	if len(parts) < 3 || parts[2] != "svc" {
		return ""
	}
	return parts[1]
}
