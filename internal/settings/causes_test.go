package settings

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	clienttesting "k8s.io/client-go/testing"

	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/deploy"
)

// TestCheckCauses vérifie le message de chaque cause de la conception, avec de vraies erreurs réseau ou des clients factices.
func TestCheckCauses(t *testing.T) {
	ctx := context.Background()

	cases := []struct {
		name string
		run  func(t *testing.T) CheckResult
		want string
	}{
		{
			name: "certificat non reconnu",
			run: func(t *testing.T) CheckResult {
				// Certificat auto-signé : l'autorité n'est pas dans les racines de confiance.
				srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.WriteHeader(http.StatusOK)
				}))
				t.Cleanup(srv.Close)
				return newFixture(t).svc.checkRegistry(ctx, srv.URL)
			},
			want: msgTLS,
		},
		{
			name: "hôte inexistant",
			run: func(t *testing.T) CheckResult {
				// Le domaine .invalid reste réservé : aucune résolution DNS ne doit aboutir.
				return newFixture(t).svc.checkRegistry(ctx, "https://harbor.devzone.invalid")
			},
			want: msgDNS,
		},
		{
			name: "délai dépassé",
			run: func(t *testing.T) CheckResult {
				release := make(chan struct{})
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					<-release
				}))
				t.Cleanup(srv.Close)
				// Fermé avant srv.Close (ordre LIFO) pour ne pas bloquer l'arrêt du serveur.
				t.Cleanup(func() { close(release) })
				short, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
				t.Cleanup(cancel)
				return newFixture(t).svc.checkRegistry(short, srv.URL)
			},
			want: msgTimeout,
		},
		{
			name: "401 du service",
			run: func(t *testing.T) CheckResult {
				return serveStatus(t, http.StatusUnauthorized)
			},
			want: msgAuth,
		},
		{
			name: "403 du service",
			run: func(t *testing.T) CheckResult {
				return serveStatus(t, http.StatusForbidden)
			},
			want: msgAuth,
		},
		{
			name: "argo forbidden",
			run: func(t *testing.T) CheckResult {
				return argoCheck(t, apierrors.NewForbidden(appSetGVR.GroupResource(), appSetName, errors.New("rbac")))
			},
			want: msgArgoDroit,
		},
		{
			name: "argo notfound",
			run: func(t *testing.T) CheckResult {
				return argoCheck(t, apierrors.NewNotFound(appSetGVR.GroupResource(), appSetName))
			},
			want: msgArgoAbsent,
		},
		{
			name: "autre",
			run: func(t *testing.T) CheckResult {
				return serveStatus(t, http.StatusInternalServerError)
			},
			want: msgOther,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res := tc.run(t)
			if res.OK || res.Message != tc.want {
				t.Fatalf("résultat = %+v, attendu échec « %s »", res, tc.want)
			}
		})
	}
}

// TestCheckArgoForbiddenThenNotFound vérifie qu'un même contrôle classe deux réponses successives du client Kubernetes.
func TestCheckArgoForbiddenThenNotFound(t *testing.T) {
	forbidden := apierrors.NewForbidden(appSetGVR.GroupResource(), appSetName, errors.New("rbac"))
	notFound := apierrors.NewNotFound(appSetGVR.GroupResource(), appSetName)
	f := newFixture(t)
	var calls atomic.Int32
	dyn := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme())
	dyn.PrependReactor("get", "applicationsets", func(clienttesting.Action) (bool, runtime.Object, error) {
		if calls.Add(1) == 1 {
			return true, nil, forbidden
		}
		return true, nil, notFound
	})
	f.svc.dyn = dyn

	if res := f.svc.checkArgo(context.Background()); res.Message != msgArgoDroit {
		t.Fatalf("premier appel = %+v, attendu droits insuffisants", res)
	}
	if res := f.svc.checkArgo(context.Background()); res.Message != msgArgoAbsent {
		t.Fatalf("second appel = %+v, attendu socle absent", res)
	}
}

// TestClassifyStatusError vérifie la lecture du statut GitLab par errors.As, y compris à travers un enrobage.
func TestClassifyStatusError(t *testing.T) {
	if got := classifyError(&deploy.StatusError{Code: http.StatusUnauthorized}); got != causeAuth {
		t.Fatalf("401 GitLab = %v, attendu causeAuth", got)
	}
	wrapped := errors.Join(errors.New("contexte"), &deploy.StatusError{Code: http.StatusForbidden})
	if got := classifyError(wrapped); got != causeAuth {
		t.Fatalf("403 GitLab enrobé = %v, attendu causeAuth", got)
	}
	if got := classifyError(&deploy.StatusError{Code: http.StatusBadGateway}); got != causeOther {
		t.Fatalf("502 GitLab = %v, attendu causeOther", got)
	}
}

// serveStatus renvoie le résultat du contrôle Harbor face à un service qui répond code.
func serveStatus(t *testing.T, code int) CheckResult {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(code)
	}))
	t.Cleanup(srv.Close)
	return newFixture(t).svc.checkRegistry(context.Background(), srv.URL)
}

// argoCheck renvoie le résultat du contrôle Argo CD face à un client Kubernetes qui répond err.
func argoCheck(t *testing.T, err error) CheckResult {
	t.Helper()
	f := newFixture(t)
	dyn := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme())
	dyn.PrependReactor("get", "applicationsets", func(clienttesting.Action) (bool, runtime.Object, error) {
		return true, nil, err
	})
	f.svc.dyn = dyn
	return f.svc.checkArgo(context.Background())
}
