package api

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
	clienttesting "k8s.io/client-go/testing"

	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/settings"
)

const (
	settingsTestToken = "dummy-test-token-value-aaa"
	settingsTestNS    = "devzone"
	groupsHeader      = "X-Auth-Request-Groups"
)

// logBuf est un tampon de journal sûr entre goroutines.
type logBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *logBuf) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *logBuf) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// settingsEnv regroupe le handler, le clientset factice et les journaux capturés.
type settingsEnv struct {
	handler *Handler
	client  *fake.Clientset
	logs    *logBuf
}

// newSettingsEnv monte l'API avec un service de réglages sur un clientset factice, sans liste d'hôtes explicite.
func newSettingsEnv(t *testing.T, objs ...runtime.Object) settingsEnv {
	t.Helper()
	return newSettingsEnvWith(t, nil, objs...)
}

// newSettingsEnvWith est newSettingsEnv avec une liste d'hôtes admis (SETTINGS_ALLOWED_HOSTS) : vide, seuls les hôtes initiaux le sont.
// Il remplace le journal par défaut pour capturer aussi les erreurs journalisées par le handler ; le test le restaure.
func newSettingsEnvWith(t *testing.T, hosts []string, objs ...runtime.Object) settingsEnv {
	t.Helper()
	if len(objs) == 0 {
		objs = []runtime.Object{
			&corev1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{Name: settings.ConfigMapName, Namespace: settingsTestNS},
				Data: map[string]string{
					settings.KeyGitOpsURL:     "https://gitlab.devzone.internal",
					settings.KeyGitOpsProject: "plateforme/deploiements",
					settings.KeyGitOpsBranch:  "main",
					settings.KeyRegistryURL:   "https://harbor.devzone.internal",
					settings.KeyRegistryProj:  "apps",
					settings.KeyRepairMode:    settings.ModeDryRun,
				},
			},
			&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: settings.SecretName, Namespace: settingsTestNS}},
		}
	}
	logs := &logBuf{}
	journal := slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	prev := slog.Default()
	slog.SetDefault(journal)
	t.Cleanup(func() { slog.SetDefault(prev) })

	client := fake.NewSimpleClientset(objs...)
	store := settings.NewStore(settings.Settings{
		GitOps: settings.GitOps{URL: "https://gitlab.devzone.internal", Project: "plateforme/deploiements", Branch: "main"},
		// Registre vide : le contrôle d'état ne contacte ainsi aucun réseau pendant le test.
		Repair: settings.Repair{Mode: settings.ModeDryRun},
	})
	dyn := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme())
	svc := settings.NewService(client, dyn, settings.Options{Namespace: settingsTestNS, AllowedHosts: hosts}, store, nil, nil, journal)
	h := NewHandler(nil, nil, nil, groupsHeader).WithSettings(svc)
	return settingsEnv{handler: h, client: client, logs: logs}
}

// call envoie une requête à l'API avec les groupes et l'utilisateur donnés.
func (e settingsEnv) call(method, path, body, groups string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if groups != "" {
		req.Header.Set(groupsHeader, groups)
	}
	req.Header.Set("X-Auth-Request-User", "alice")
	rec := httptest.NewRecorder()
	e.handler.ServeHTTP(rec, req)
	return rec
}

// TestSettingsForbiddenWithoutSuperadmin vérifie le 403 sur toutes les routes sans le groupe superadmin.
func TestSettingsForbiddenWithoutSuperadmin(t *testing.T) {
	e := newSettingsEnv(t)
	routes := []struct{ method, path, body string }{
		{http.MethodGet, "/api/settings", ""},
		{http.MethodPut, "/api/settings", `{"repair":{"mode":"active"}}`},
		{http.MethodGet, "/api/settings/status", ""},
		{http.MethodPut, "/api/settings/secrets/gitlab-token", `{"value":"` + settingsTestToken + `"}`},
	}
	for _, groups := range []string{"", "portail", "portail,devs"} {
		for _, r := range routes {
			rec := e.call(r.method, r.path, r.body, groups)
			if rec.Code != http.StatusForbidden {
				t.Fatalf("%s %s (groups %q): status %d, want 403", r.method, r.path, groups, rec.Code)
			}
		}
	}
}

// TestGetSettingsMasksToken vérifie que GET ne renvoie jamais la valeur du jeton, même après son écriture.
func TestGetSettingsMasksToken(t *testing.T) {
	e := newSettingsEnv(t)
	put := e.call(http.MethodPut, "/api/settings/secrets/gitlab-token", `{"value":"`+settingsTestToken+`"}`, "superadmin")
	if put.Code != http.StatusOK {
		t.Fatalf("PUT jeton: statut %d", put.Code)
	}
	get := e.call(http.MethodGet, "/api/settings", "", "superadmin")
	if get.Code != http.StatusOK {
		t.Fatalf("GET: statut %d", get.Code)
	}
	if strings.Contains(get.Body.String(), settingsTestToken) {
		t.Fatalf("GET exposes the token: %s", get.Body.String())
	}
	if !strings.Contains(get.Body.String(), `"present":true`) {
		t.Fatalf("token presence missing: %s", get.Body.String())
	}
}

// TestPutSettingsOK vérifie une mise à jour réussie : 200 et réglages renvoyés.
func TestPutSettingsOK(t *testing.T) {
	e := newSettingsEnv(t)
	rec := e.call(http.MethodPut, "/api/settings", `{"repair":{"mode":"active"},"gitops":{"branch":"release"}}`, "superadmin")
	if rec.Code != http.StatusOK {
		t.Fatalf("statut %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"mode":"active"`) || !strings.Contains(rec.Body.String(), `"branch":"release"`) {
		t.Fatalf("answer without the updated settings: %s", rec.Body.String())
	}
}

// TestPutSettingsValidation422 vérifie le refus de valeurs invalides, avec la liste des champs fautifs.
func TestPutSettingsValidation422(t *testing.T) {
	e := newSettingsEnv(t)
	rec := e.call(http.MethodPut, "/api/settings", `{"gitops":{"url":"http://gitlab.devzone.internal"},"repair":{"mode":"apply"}}`, "superadmin")
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status %d, want 422", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, `"error":"validation"`) || !strings.Contains(body, settings.KeyGitOpsURL) || !strings.Contains(body, settings.KeyRepairMode) {
		t.Fatalf("champs fautifs absents: %s", body)
	}
}

// TestPutSettingsHostOutsideList422 vérifie le 422 « Hôte non autorisé » pour un gitops.url hors de la liste admise.
func TestPutSettingsHostOutsideList422(t *testing.T) {
	e := newSettingsEnv(t)
	rec := e.call(http.MethodPut, "/api/settings", `{"gitops":{"url":"https://evil.exemple.net"}}`, "superadmin")
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status %d, want 422", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, settings.KeyGitOpsURL) || !strings.Contains(body, "Host not allowed") {
		t.Fatalf("field or message missing: %s", body)
	}
}

// TestPutSettingsHostChangeClearsToken vérifie que changer l'hôte efface le jeton : la réponse indique present:false.
func TestPutSettingsHostChangeClearsToken(t *testing.T) {
	e := newSettingsEnvWith(t, []string{"gitlab.devzone.internal", "gitlab2.devzone.internal"})
	if rec := e.call(http.MethodPut, "/api/settings/secrets/gitlab-token", `{"value":"`+settingsTestToken+`"}`, "superadmin"); rec.Code != http.StatusOK {
		t.Fatalf("PUT jeton: statut %d", rec.Code)
	}
	rec := e.call(http.MethodPut, "/api/settings", `{"gitops":{"url":"https://gitlab2.devzone.internal"}}`, "superadmin")
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT host: status %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"present":false`) {
		t.Fatalf("token presence not cleared: %s", rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), settingsTestToken) || strings.Contains(e.logs.String(), settingsTestToken) {
		t.Fatal("the token appears in the answer or the logs")
	}
	sec, _ := e.client.CoreV1().Secrets(settingsTestNS).Get(context.Background(), settings.SecretName, metav1.GetOptions{})
	if len(sec.Data[settings.TokenKey]) != 0 {
		t.Fatal("token left in the Secret after a host change")
	}
}

// TestPutSettingsConflict409 vérifie le 409 quand la ConfigMap a changé entre la lecture et l'écriture.
func TestPutSettingsConflict409(t *testing.T) {
	e := newSettingsEnv(t)
	e.client.PrependReactor("update", "configmaps", func(clienttesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewConflict(corev1.Resource("configmaps"), settings.ConfigMapName, nil)
	})
	rec := e.call(http.MethodPut, "/api/settings", `{"repair":{"mode":"active"}}`, "superadmin")
	if rec.Code != http.StatusConflict {
		t.Fatalf("status %d, want 409", rec.Code)
	}
}

// TestPutSettingsRejectsUnknownFields vérifie qu'un champ inconnu donne 400 sans écho de la demande.
func TestPutSettingsRejectsUnknownFields(t *testing.T) {
	e := newSettingsEnv(t)
	rec := e.call(http.MethodPut, "/api/settings", `{"secrets":{"gitlabToken":"x"}}`, "superadmin")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status %d, want 400", rec.Code)
	}
}

// TestPutTokenOK vérifie l'écriture du jeton : 200 sans la valeur, et absence du jeton dans les journaux.
func TestPutTokenOK(t *testing.T) {
	e := newSettingsEnv(t)
	rec := e.call(http.MethodPut, "/api/settings/secrets/gitlab-token", `{"value":"`+settingsTestToken+`"}`, "superadmin")
	if rec.Code != http.StatusOK {
		t.Fatalf("statut %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"present":true`) {
		t.Fatalf("answer without presence: %s", rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), settingsTestToken) {
		t.Fatal("the answer contains the token")
	}
	if strings.Contains(e.logs.String(), settingsTestToken) {
		t.Fatal("the token appears in the logs")
	}
	sec, _ := e.client.CoreV1().Secrets(settingsTestNS).Get(context.Background(), settings.SecretName, metav1.GetOptions{})
	if string(sec.Data[settings.TokenKey]) != settingsTestToken {
		t.Fatal("token missing from the Secret")
	}
}

// TestPutTokenValidation422 vérifie le refus d'un jeton trop court, sans écho de la valeur.
func TestPutTokenValidation422(t *testing.T) {
	e := newSettingsEnv(t)
	rec := e.call(http.MethodPut, "/api/settings/secrets/gitlab-token", `{"value":"court"}`, "superadmin")
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status %d, want 422", rec.Code)
	}
	if strings.Contains(rec.Body.String(), "court") || strings.Contains(e.logs.String(), "court") {
		t.Fatal("the refused value appears in the answer or the logs")
	}
}

// TestPutTokenConflict409 vérifie le 409 pour le Secret.
func TestPutTokenConflict409(t *testing.T) {
	e := newSettingsEnv(t)
	e.client.PrependReactor("update", "secrets", func(clienttesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewConflict(corev1.Resource("secrets"), settings.SecretName, nil)
	})
	rec := e.call(http.MethodPut, "/api/settings/secrets/gitlab-token", `{"value":"`+settingsTestToken+`"}`, "superadmin")
	if rec.Code != http.StatusConflict {
		t.Fatalf("status %d, want 409", rec.Code)
	}
}

// TestSettingsStatusEndpoint vérifie la forme de la réponse de statut.
func TestSettingsStatusEndpoint(t *testing.T) {
	e := newSettingsEnv(t)
	rec := e.call(http.MethodGet, "/api/settings/status", "", "superadmin")
	if rec.Code != http.StatusOK {
		t.Fatalf("statut %d", rec.Code)
	}
	for _, key := range []string{`"cluster"`, `"gitops"`, `"registry"`, `"argocd"`} {
		if !strings.Contains(rec.Body.String(), key) {
			t.Fatalf("key %s missing: %s", key, rec.Body.String())
		}
	}
}

// TestSettingsUnavailableWithoutService vérifie le 503 quand le service de réglages n'est pas branché.
func TestSettingsUnavailableWithoutService(t *testing.T) {
	h := NewHandler(nil, nil, nil, groupsHeader)
	req := httptest.NewRequest(http.MethodGet, "/api/settings", nil)
	req.Header.Set(groupsHeader, "superadmin")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status %d, want 503", rec.Code)
	}
}

// TestSettingsMethodNotAllowed vérifie le 405 sur une méthode non prévue.
func TestSettingsMethodNotAllowed(t *testing.T) {
	e := newSettingsEnv(t)
	if rec := e.call(http.MethodDelete, "/api/settings", "", "superadmin"); rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("DELETE /api/settings: statut %d", rec.Code)
	}
	if rec := e.call(http.MethodPost, "/api/settings/status", "", "superadmin"); rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST /api/settings/status: statut %d", rec.Code)
	}
}

// TestPutSettingsActivityRetention vérifie l'écriture du délai et sa relecture par GET.
func TestPutSettingsActivityRetention(t *testing.T) {
	e := newSettingsEnv(t)
	rec := e.call(http.MethodPut, "/api/settings", `{"activity":{"retentionDays":30}}`, "superadmin")
	if rec.Code != http.StatusOK {
		t.Fatalf("statut %d: %s", rec.Code, rec.Body.String())
	}
	rec = e.call(http.MethodGet, "/api/settings", "", "superadmin")
	if !strings.Contains(rec.Body.String(), `"activity":{"retentionDays":30}`) {
		t.Fatalf("retention missing from GET: %s", rec.Body.String())
	}
}

// TestPutSettingsActivityRetentionInvalid422 vérifie le refus d'un délai négatif, avec le champ fautif.
func TestPutSettingsActivityRetentionInvalid422(t *testing.T) {
	e := newSettingsEnv(t)
	rec := e.call(http.MethodPut, "/api/settings", `{"activity":{"retentionDays":-1}}`, "superadmin")
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status %d, want 422", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), settings.KeyActivityRetention) {
		t.Fatalf("failing field missing: %s", rec.Body.String())
	}
}
