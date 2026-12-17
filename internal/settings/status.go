package settings

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/deploy"
)

const (
	// checkTimeout borne chaque vérification d'état : au-delà, elle échoue sans attendre.
	checkTimeout = 5 * time.Second
	// appSetName est l'ApplicationSet qui génère les Applications de déploiement.
	appSetName = "applications"
	// harborPingPath est la sonde de disponibilité de Harbor.
	harborPingPath = "/api/v2.0/ping"
)

// appSetGVR désigne les ApplicationSet Argo CD.
var appSetGVR = schema.GroupVersionResource{Group: "argoproj.io", Version: "v1alpha1", Resource: "applicationsets"}

// CheckResult est le résultat d'une vérification : un drapeau et un message court pour l'utilisateur.
type CheckResult struct {
	OK      bool   `json:"ok"`
	Message string `json:"message"`
}

// Status regroupe les quatre vérifications de GET /api/settings/status.
type Status struct {
	Cluster  CheckResult `json:"cluster"`
	GitOps   CheckResult `json:"gitops"`
	Registry CheckResult `json:"registry"`
	ArgoCD   CheckResult `json:"argocd"`
}

// Status lance les quatre vérifications en parallèle, chacune bornée à checkTimeout.
// Pourquoi en parallèle : un dépôt lent ne doit pas retarder le contrôle du cluster.
func (s *Service) Status(ctx context.Context) Status {
	snap := s.store.Snapshot()
	var st Status
	var wg sync.WaitGroup
	run := func(dst *CheckResult, fn func(ctx context.Context) CheckResult) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			cctx, cancel := context.WithTimeout(ctx, checkTimeout)
			defer cancel()
			*dst = fn(cctx)
		}()
	}
	run(&st.Cluster, s.checkCluster)
	run(&st.GitOps, func(c context.Context) CheckResult { return s.checkGitOps(c, snap) })
	run(&st.Registry, func(c context.Context) CheckResult { return s.checkRegistry(c, snap.Settings.Registry.URL) })
	run(&st.ArgoCD, s.checkArgo)
	wg.Wait()
	return st
}

// checkCluster vérifie que l'API Kubernetes répond.
func (s *Service) checkCluster(ctx context.Context) CheckResult {
	err := callWithContext(ctx, func() error {
		_, err := s.client.Discovery().ServerVersion()
		return err
	})
	if err != nil {
		s.log.Debug("contrôle du cluster en échec", "err", err)
		return failure(err, "API Kubernetes injoignable")
	}
	return CheckResult{OK: true, Message: "API Kubernetes joignable"}
}

// checkGitOps vérifie le dépôt : joignable avec le jeton, et branche présente.
func (s *Service) checkGitOps(ctx context.Context, snap Snapshot) CheckResult {
	g := snap.Settings.GitOps
	if g.URL == "" || g.Project == "" || s.git == nil {
		return CheckResult{Message: "dépôt GitOps non configuré"}
	}
	if !snap.TokenPresent {
		return CheckResult{Message: "jeton GitLab absent"}
	}
	err := s.git.ProbeBranch(ctx)
	if err != nil {
		s.log.Debug("contrôle du dépôt GitOps en échec", "err", err)
		switch {
		case errors.Is(err, deploy.ErrTokenMismatch):
			// Aucune requête n'est partie : le jeton n'est pas autorisé vers cet hôte.
			return CheckResult{Message: "Jeton à saisir à nouveau"}
		case errors.Is(err, deploy.ErrNotFound):
			return CheckResult{Message: fmt.Sprintf("branche « %s » introuvable dans le dépôt", g.Branch)}
		case errors.Is(err, deploy.ErrUnavailable):
			return CheckResult{Message: "dépôt GitOps non configuré"}
		}
		return failure(err, "dépôt GitOps injoignable ou jeton refusé")
	}
	// L'expiration est rafraîchie au passage, sans bloquer le résultat.
	s.refreshExpiry(ctx)
	return CheckResult{OK: true, Message: fmt.Sprintf("dépôt joignable, branche « %s » trouvée", g.Branch)}
}

// checkRegistry vérifie que Harbor répond à sa sonde de disponibilité.
func (s *Service) checkRegistry(ctx context.Context, baseURL string) CheckResult {
	if baseURL == "" {
		return CheckResult{Message: "registre non configuré"}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(baseURL, "/")+harborPingPath, nil)
	if err != nil {
		return CheckResult{Message: "registre Harbor injoignable"}
	}
	// Pas de suivi de redirection : une 3xx donne un échec, jamais un appel vers un autre hôte.
	client := &http.Client{Timeout: checkTimeout, CheckRedirect: deploy.NoRedirect}
	resp, err := client.Do(req)
	if err != nil {
		s.log.Debug("contrôle du registre en échec", "err", err)
		return failure(err, "registre Harbor injoignable")
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
	if resp.StatusCode != http.StatusOK {
		s.log.Debug("contrôle du registre : statut inattendu", "statut", resp.StatusCode)
		return CheckResult{Message: "registre Harbor injoignable"}
	}
	return CheckResult{OK: true, Message: "registre joignable"}
}

// checkArgo vérifie que l'ApplicationSet de déploiement existe dans le namespace du pod.
func (s *Service) checkArgo(ctx context.Context) CheckResult {
	if s.dyn == nil {
		return CheckResult{Message: "Argo CD non configuré"}
	}
	err := callWithContext(ctx, func() error {
		_, err := s.dyn.Resource(appSetGVR).Namespace(s.opt.Namespace).Get(ctx, appSetName, metav1.GetOptions{})
		return err
	})
	if err != nil {
		s.log.Debug("contrôle d'Argo CD en échec", "err", err)
		if apierrors.IsNotFound(err) {
			return CheckResult{Message: "ApplicationSet « applications » introuvable"}
		}
		return failure(err, "Argo CD injoignable")
	}
	return CheckResult{OK: true, Message: "ApplicationSet « applications » présente"}
}

// failure traduit une erreur en résultat d'échec. Un dépassement de délai a son message propre ; le reste reçoit fallback.
// Pourquoi ne pas exposer l'erreur : elle contient des détails internes (adresses, statuts) réservés aux journaux.
func failure(err error, fallback string) CheckResult {
	if errors.Is(err, context.DeadlineExceeded) {
		return CheckResult{Message: "délai de 5 s dépassé"}
	}
	return CheckResult{Message: fallback}
}

// callWithContext exécute fn et abandonne dès que ctx est terminé. Pour les appels sans contexte natif (Discovery).
func callWithContext(ctx context.Context, fn func() error) error {
	ch := make(chan error, 1)
	go func() { ch <- fn() }()
	select {
	case err := <-ch:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}
