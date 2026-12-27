package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/clusters"
	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/deploy"
	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/events"
)

const (
	// deployRatePerMinute borne les écritures (POST et DELETE) de déploiement, toutes confondues.
	deployRatePerMinute = 10
	// deployBodyLimit borne le corps de POST /api/deployments : une demande tient largement dans 8 Kio.
	deployBodyLimit = 8 << 10
	// deployAuthorHeader porte l'identité de l'utilisateur, posée par le proxy d'authentification.
	deployAuthorHeader = "X-Auth-Request-User"
	// deployDefaultAuthor signe les commits quand l'identité est absente.
	deployDefaultAuthor = "console"
)

// DeployGit écrit les fichiers de déploiement dans Git (implémenté par deploy.GitLab).
type DeployGit interface {
	PutFile(ctx context.Context, path string, content []byte, message, author string) (bool, error)
	DeleteFile(ctx context.Context, path, message, author string) error
}

// DeployApps liste les Applications Argo CD de déploiement (implémenté par deploy.ArgoReader).
type DeployApps interface {
	List(ctx context.Context) ([]deploy.Application, error)
}

// DeployCluster lit les informations du cluster (implémenté par deploy.ClusterReader).
type DeployCluster interface {
	Info(ctx context.Context) (deploy.ClusterInfo, error)
}

// DeployDeps regroupe les dépendances de l'API de déploiement. Un champ nil rend la route correspondante indisponible (503).
type DeployDeps struct {
	Git     DeployGit
	Apps    DeployApps
	Cluster DeployCluster
	// Options porte les règles de validation (registre, namespaces, rôles).
	Options deploy.Options
	// Domain sert au host des applications (<name>.<domaine>).
	Domain string
	// RegistryPrefix, s'il est posé, donne le préfixe d'image courant ; il remplace Options.Registry (réglages à chaud).
	RegistryPrefix func() string
}

// WithDeploy branche l'API de déploiement. Pourquoi un setter : même raison que WithMetrics et WithEvents.
func (h *Handler) WithDeploy(d DeployDeps) *Handler {
	h.deploy = d
	return h
}

// handleClusters renvoie la liste des clusters : le cluster courant (superadmin seulement, comme avant) suivi des
// clusters enregistrés et de leur état (portail ou superadmin).
// Pourquoi la forme inchangée en tête : les clients existants lisent toujours le cluster courant en premier.
func (h *Handler) handleClusters(w http.ResponseWriter, r *http.Request) {
	groups := h.groups(r)
	if !canPortalOrSupervise(groups) {
		writeError(w, http.StatusForbidden, "forbidden")
		return
	}
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", "GET")
		writeError(w, http.StatusMethodNotAllowed, "method_not_allowed")
		return
	}
	out := []any{}
	// Le cluster courant reste réservé au superadmin : le portail ne voit que les clusters enregistrés.
	if groups["superadmin"] {
		if h.deploy.Cluster == nil {
			writeError(w, http.StatusServiceUnavailable, "unavailable")
			return
		}
		info, err := h.deploy.Cluster.Info(r.Context())
		if err != nil {
			slog.Warn("cluster read failed", "err", err)
			writeError(w, http.StatusServiceUnavailable, "unavailable")
			return
		}
		out = append(out, info)
	}
	if h.registry != nil {
		registered, err := h.registry.List(r.Context())
		// Lancement local sans registre (#99) : aucun cluster enregistré, la liste garde le seul cluster courant.
		if err != nil && h.localCluster && errors.Is(err, clusters.ErrUnavailable) {
			registered, err = nil, nil
		}
		if err != nil {
			slog.Warn("cluster registry read failed", "err", err)
			writeError(w, http.StatusServiceUnavailable, "unavailable")
			return
		}
		for _, c := range registered {
			out = append(out, c)
		}
	}
	writeJSON(w, http.StatusOK, out)
}

// handleDeployments route /api/deployments : GET liste, POST déploie.
func (h *Handler) handleDeployments(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		h.listDeployments(w, r)
	case http.MethodPost:
		h.createDeployment(w, r)
	default:
		w.Header().Set("Allow", "GET, POST")
		writeError(w, http.StatusMethodNotAllowed, "method_not_allowed")
	}
}

// handleDeploymentItem route /api/deployments/{namespace}/{name} : seul DELETE est prévu.
func (h *Handler) handleDeploymentItem(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodDelete {
		w.Header().Set("Allow", "DELETE")
		writeError(w, http.StatusMethodNotAllowed, "method_not_allowed")
		return
	}
	if !h.groups(r)["superadmin"] {
		writeError(w, http.StatusForbidden, "forbidden")
		return
	}
	namespace, name, ok := splitDeploymentPath(r.URL.Path)
	if !ok {
		writeError(w, http.StatusNotFound, "not_found")
		return
	}
	h.deleteDeployment(w, r, namespace, name)
}

// splitDeploymentPath extrait namespace et nom de /api/deployments/{namespace}/{name}.
func splitDeploymentPath(p string) (string, string, bool) {
	rest, ok := strings.CutPrefix(p, "/api/deployments/")
	if !ok {
		return "", "", false
	}
	namespace, name, ok := strings.Cut(rest, "/")
	if !ok || namespace == "" || name == "" || strings.Contains(name, "/") {
		return "", "", false
	}
	return namespace, name, true
}

// listDeployments renvoie les Applications Argo CD de déploiement. Réservé au superadmin.
func (h *Handler) listDeployments(w http.ResponseWriter, r *http.Request) {
	if !h.groups(r)["superadmin"] {
		writeError(w, http.StatusForbidden, "forbidden")
		return
	}
	// Un tableau vide doit sortir en "[]" et non en "null" : le frontend itère sur la liste.
	out := []deploy.Application{}
	if h.deploy.Apps != nil {
		apps, err := h.deploy.Apps.List(r.Context())
		if err != nil {
			slog.Warn("deployments read failed", "err", err)
			writeError(w, http.StatusServiceUnavailable, "unavailable")
			return
		}
		if apps != nil {
			out = apps
		}
	}
	writeJSON(w, http.StatusOK, out)
}

// createDeployment écrit le values.yaml de la demande dans Git.
// Pourquoi l'ordre des contrôles : droits d'abord (un appelant sans droit ne doit rien apprendre), puis le débit
// (protège GitLab), puis la validation, et seulement ensuite la configuration du jeton.
func (h *Handler) createDeployment(w http.ResponseWriter, r *http.Request) {
	if !h.groups(r)["superadmin"] {
		writeError(w, http.StatusForbidden, "forbidden")
		return
	}
	if !h.deployLimit.allow() {
		writeError(w, http.StatusTooManyRequests, "rate_limited")
		return
	}

	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, deployBodyLimit))
	if err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			writeError(w, http.StatusRequestEntityTooLarge, "payload_too_large")
			return
		}
		writeError(w, http.StatusBadRequest, "bad_request")
		return
	}
	var req deploy.Request
	if err := json.Unmarshal(raw, &req); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request")
		return
	}
	opt := h.deploy.Options
	if h.deploy.RegistryPrefix != nil {
		opt.Registry = h.deploy.RegistryPrefix()
	}
	if fields := deploy.Validate(req, opt); len(fields) > 0 {
		writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"error": "validation", "fields": fields})
		return
	}
	if h.deploy.Git == nil {
		writeError(w, http.StatusServiceUnavailable, "unavailable")
		return
	}

	content, err := deploy.RenderValues(req, h.deploy.Domain)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal")
		return
	}
	path := deploy.ValuesPath(req.Namespace, req.Name)
	message := fmt.Sprintf("deploy(%s/%s): %s", req.Namespace, req.Name, req.Image)
	created, err := h.deploy.Git.PutFile(r.Context(), path, content, message, deployAuthor(r))
	if err != nil {
		h.writeDeployError(w, err)
		return
	}
	h.publishDeployment(req.Namespace, req.Name, "deployment: "+req.Image)

	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	writeJSON(w, status, map[string]any{
		"namespace": req.Namespace,
		"name":      req.Name,
		"image":     req.Image,
		"host":      req.Name + "." + h.deploy.Domain,
	})
}

// deleteDeployment supprime le values.yaml ; Argo CD retire alors l'application. Réponse 202 : la suppression est asynchrone.
func (h *Handler) deleteDeployment(w http.ResponseWriter, r *http.Request, namespace, name string) {
	if !h.deployLimit.allow() {
		writeError(w, http.StatusTooManyRequests, "rate_limited")
		return
	}
	if fields := deploy.CheckTarget(namespace, name, h.deploy.Options); len(fields) > 0 {
		writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"error": "validation", "fields": fields})
		return
	}
	if h.deploy.Git == nil {
		writeError(w, http.StatusServiceUnavailable, "unavailable")
		return
	}
	message := fmt.Sprintf("undeploy(%s/%s)", namespace, name)
	if err := h.deploy.Git.DeleteFile(r.Context(), deploy.ValuesPath(namespace, name), message, deployAuthor(r)); err != nil {
		h.writeDeployError(w, err)
		return
	}
	h.publishDeployment(namespace, name, "deletion")
	writeJSON(w, http.StatusAccepted, map[string]string{"status": "accepted"})
}

// writeDeployError traduit une erreur d'écriture en réponse générique. Le détail GitLab reste dans les journaux.
// Pourquoi journaliser sans le jeton : l'erreur de deploy ne le contient jamais (voir GitLab.readToken).
func (h *Handler) writeDeployError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, deploy.ErrUnavailable):
		writeError(w, http.StatusServiceUnavailable, "unavailable")
	case errors.Is(err, deploy.ErrNotFound):
		writeError(w, http.StatusNotFound, "not_found")
	case errors.Is(err, deploy.ErrGitLab):
		slog.Error("GitLab write failed", "err", err)
		writeError(w, http.StatusBadGateway, "upstream_error")
	default:
		slog.Error("deployment write failed", "err", err)
		writeError(w, http.StatusInternalServerError, "internal")
	}
}

// publishDeployment publie sur le bus l'événement d'un déploiement réussi. Sans bus, rien n'est publié.
func (h *Handler) publishDeployment(namespace, name, message string) {
	if h.bus == nil {
		return
	}
	h.bus.Publish(events.Event{
		Source:   events.SourceConsole,
		Kind:     events.KindDeployment,
		Severity: events.SeverityInfo,
		Subject:  namespace + "/" + name,
		Message:  message,
	})
}

// deployAuthor renvoie l'auteur du commit : l'utilisateur du proxy, ou « console » à défaut.
func deployAuthor(r *http.Request) string {
	if v := strings.TrimSpace(r.Header.Get(deployAuthorHeader)); v != "" {
		return v
	}
	return deployDefaultAuthor
}

// newDeployLimit crée le seau à jetons des écritures de déploiement.
func newDeployLimit(now func() time.Time) *tokenBucket {
	return newTokenBucket(deployRatePerMinute, time.Minute, now)
}
