package settings

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	dynamicfake "k8s.io/client-go/dynamic/fake"

	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/deploy"
	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/events"
)

// autreHote est un second hôte GitLab, admis par la liste de ces tests.
const autreHote = "gitlab2.devzone.internal"

// admettre ajoute des hôtes à la liste admise du service de test.
func admettre(f *fixture, hosts ...string) {
	for _, h := range hosts {
		f.svc.allowed[h] = true
	}
}

// TestChangeHostClearsToken vérifie qu'un changement d'hôte de gitops.url efface le jeton, dans le Secret comme dans le magasin.
func TestChangeHostClearsToken(t *testing.T) {
	f := newFixture(t)
	admettre(f, autreHote)
	ctx := context.Background()
	if _, _, err := f.svc.SetToken(ctx, "bob", testToken); err != nil {
		t.Fatal(err)
	}

	// Casse différente de l'hôte : la comparaison ne doit pas en tenir compte, mais le changement d'hôte reste réel.
	fields, err := f.svc.Update(ctx, "alice", map[string]string{KeyGitOpsURL: "https://GITLAB2.devzone.internal"})
	if err != nil || len(fields) > 0 {
		t.Fatalf("Update = %v, %v", fields, err)
	}
	sec, _ := f.client.CoreV1().Secrets(testNS).Get(ctx, SecretName, metav1.GetOptions{})
	if len(sec.Data[TokenKey]) != 0 {
		t.Fatal("le jeton subsiste dans le Secret après changement d'hôte")
	}
	if _, ok := sec.Data[TokenHostKey]; ok {
		t.Fatal("l'hôte d'enregistrement subsiste dans le Secret")
	}
	if f.store.Token() != "" || f.store.Snapshot().TokenPresent {
		t.Fatal("le jeton subsiste dans le magasin")
	}
	if view := f.svc.View(); view.Secrets.GitLabToken.Present {
		t.Fatalf("vue : present = true après effacement")
	}
	evs := f.bus.all()
	last := evs[len(evs)-1]
	if last.Kind != events.KindSettings || !strings.Contains(last.Message, "jeton GitLab effacé") {
		t.Fatalf("événement d'effacement absent : %+v", last)
	}
	if strings.Contains(f.logs.String(), testToken) || strings.Contains(last.Message, testToken) {
		t.Fatal("le jeton apparaît dans les journaux ou les événements")
	}
}

// TestSameHostKeepsToken vérifie qu'un changement de projet, sur le même hôte, conserve le jeton.
func TestSameHostKeepsToken(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	if _, _, err := f.svc.SetToken(ctx, "bob", testToken); err != nil {
		t.Fatal(err)
	}
	fields, err := f.svc.Update(ctx, "alice", map[string]string{
		KeyGitOpsProject: "autre/projet",
		KeyGitOpsURL:     "https://GitLab.devzone.internal",
	})
	if err != nil || len(fields) > 0 {
		t.Fatalf("Update = %v, %v", fields, err)
	}
	if f.store.Token() != testToken {
		t.Fatal("le jeton a été effacé alors que l'hôte ne change pas")
	}
	if !f.svc.View().Secrets.GitLabToken.Present {
		t.Fatal("présence du jeton perdue")
	}
	for _, e := range f.bus.all() {
		if strings.Contains(e.Message, "effacé") {
			t.Fatalf("événement d'effacement inattendu : %q", e.Message)
		}
	}
}

// TestUpdateRefusesHostOutsideList vérifie le 422 « Hôte non autorisé » sur gitops.url et registry.url, sans écriture.
func TestUpdateRefusesHostOutsideList(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	fields, err := f.svc.Update(ctx, "alice", map[string]string{
		KeyGitOpsURL:   "https://evil.exemple.net",
		KeyRegistryURL: "https://autre.exemple.net",
	})
	if err != nil {
		t.Fatalf("erreur inattendue : %v", err)
	}
	if len(fields) != 2 || fields[0].Field != KeyGitOpsURL || fields[1].Field != KeyRegistryURL {
		t.Fatalf("champs = %+v", fields)
	}
	for _, fe := range fields {
		if fe.Message != "Hôte non autorisé" {
			t.Fatalf("message = %q", fe.Message)
		}
	}
	cm, _ := f.client.CoreV1().ConfigMaps(testNS).Get(ctx, ConfigMapName, metav1.GetOptions{})
	if cm.Data[KeyGitOpsURL] != "https://gitlab.devzone.internal" {
		t.Fatal("la ConfigMap a été modifiée malgré un hôte refusé")
	}
}

// TestEmptyAllowedListUsesInitialHostsOnly vérifie que, sans SETTINGS_ALLOWED_HOSTS, seuls les hôtes initiaux sont admis.
func TestEmptyAllowedListUsesInitialHostsOnly(t *testing.T) {
	f := newFixture(t)
	if len(f.svc.allowed) != 2 || !f.svc.allowed["gitlab.devzone.internal"] || !f.svc.allowed["harbor.devzone.internal"] {
		t.Fatalf("hôtes admis = %v, attendu les hôtes initiaux seulement", f.svc.allowed)
	}
	fields, err := f.svc.Update(context.Background(), "alice", map[string]string{KeyRegistryURL: "https://harbor.devzone.internal"})
	if err != nil || len(fields) > 0 {
		t.Fatalf("hôte initial refusé : %v, %v", fields, err)
	}
}

// TestExplicitAllowedListReplacesInitialHosts vérifie que la liste posée remplace la liste implicite.
func TestExplicitAllowedListReplacesInitialHosts(t *testing.T) {
	client := newFixture(t).client
	store := NewStore(initialSettings())
	svc := NewService(client, nil, Options{Namespace: testNS, AllowedHosts: []string{"GitLab.devzone.internal", " "}}, store, nil, nil, nil)
	fields := svc.checkAllowedHosts(map[string]string{KeyRegistryURL: "https://harbor.devzone.internal"})
	if len(fields) != 1 || fields[0].Message != "Hôte non autorisé" {
		t.Fatalf("harbor admis alors qu'absent de la liste : %+v", fields)
	}
	if fields := svc.checkAllowedHosts(map[string]string{KeyGitOpsURL: "https://gitlab.devzone.internal"}); len(fields) != 0 {
		t.Fatalf("gitlab refusé malgré la liste : %+v", fields)
	}
}

// TestRegistryRedirectNotFollowed vérifie qu'une redirection 302 de Harbor n'est pas suivie : le contrôle échoue.
func TestRegistryRedirectNotFollowed(t *testing.T) {
	var cible atomic.Int32
	autre := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cible.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer autre.Close()
	harbor := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, autre.URL+"/api/v2.0/ping", http.StatusFound)
	}))
	defer harbor.Close()

	f := newFixture(t)
	res := f.svc.checkRegistry(context.Background(), harbor.URL)
	if res.OK || res.Message != "registre Harbor injoignable" {
		t.Fatalf("registre = %+v, attendu un échec", res)
	}
	if n := cible.Load(); n != 0 {
		t.Fatalf("la redirection a été suivie (%d appel(s))", n)
	}
}

// TestStatusNoRequestWhenTokenHostDiffers vérifie, de bout en bout avec le vrai client GitLab, qu'aucune requête
// ne part vers l'hôte de la connexion quand le jeton a été saisi pour un autre hôte.
func TestStatusNoRequestWhenTokenHostDiffers(t *testing.T) {
	var appels atomic.Int32
	gitlab := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		appels.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer gitlab.Close()

	f := newFixture(t)
	f.svc.dyn = dynamicfake.NewSimpleDynamicClient(runtime.NewScheme(), appSetObject())
	f.store.SetSettings(Settings{
		GitOps:   GitOps{URL: gitlab.URL, Project: "plateforme/deploiements", Branch: "main"},
		Registry: Registry{URL: "", Project: "apps"},
		Repair:   Repair{Mode: ModeDryRun},
	})
	f.svc.git = deploy.NewGitLab("", "", "").WithConnection(func() deploy.Connection { return GitLabConnection(f.store) })

	// Jeton saisi pour un autre hôte : aucun appel, statut explicite.
	f.store.SetToken(testToken, "gitlab-ancien.devzone.internal")
	st := f.svc.Status(context.Background())
	if st.GitOps.OK || st.GitOps.Message != "Jeton à saisir à nouveau" {
		t.Fatalf("gitops = %+v", st.GitOps)
	}
	if n := appels.Load(); n != 0 {
		t.Fatalf("%d requête(s) envoyée(s) vers un hôte différent de celui du jeton", n)
	}

	// Témoin : même hôte, le contrôle interroge bien GitLab.
	f.store.SetToken(testToken, deploy.HostOf(gitlab.URL))
	if st := f.svc.Status(context.Background()); !st.GitOps.OK {
		t.Fatalf("témoin en échec : %+v", st.GitOps)
	}
	if appels.Load() == 0 {
		t.Fatal("le témoin n'a envoyé aucune requête")
	}
	if strings.Contains(f.logs.String(), testToken) {
		t.Fatal("le jeton apparaît dans les journaux")
	}
}

// TestTokenAbsentFromViewsAndLogsAfterHostChange vérifie qu'aucune réponse ni aucun journal ne contient le jeton.
func TestTokenAbsentFromViewsAndLogsAfterHostChange(t *testing.T) {
	f := newFixture(t)
	admettre(f, autreHote)
	ctx := context.Background()
	if _, _, err := f.svc.SetToken(ctx, "bob", testToken); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.Update(ctx, "alice", map[string]string{KeyGitOpsURL: "https://" + autreHote}); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(f.svc.View())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), testToken) || strings.Contains(f.logs.String(), testToken) {
		t.Fatal("le jeton apparaît dans une vue ou un journal")
	}
	for _, e := range f.bus.all() {
		if strings.Contains(e.Message, testToken) || strings.Contains(e.Subject, testToken) {
			t.Fatal("le jeton apparaît dans un événement")
		}
	}
}

// TestParseHosts vérifie le découpage de SETTINGS_ALLOWED_HOSTS.
func TestParseHosts(t *testing.T) {
	got := ParseHosts(" GitLab.devzone.internal, ,harbor.devzone.internal ")
	if len(got) != 2 || got[0] != "gitlab.devzone.internal" || got[1] != "harbor.devzone.internal" {
		t.Fatalf("ParseHosts = %v", got)
	}
	if len(ParseHosts("")) != 0 {
		t.Fatal("liste vide attendue")
	}
}
