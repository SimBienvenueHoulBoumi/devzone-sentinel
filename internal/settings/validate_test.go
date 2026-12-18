package settings

import (
	"strings"
	"testing"

	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/config"
)

// TestValidateValuesTable couvre la validation de chaque clé du contrat, valide et invalide.
func TestValidateValuesTable(t *testing.T) {
	cases := []struct {
		name    string
		key     string
		value   string
		wantErr bool
	}{
		{"gitops.url https valide", KeyGitOpsURL, "https://gitlab.devzone.internal", false},
		{"gitops.url http refusé", KeyGitOpsURL, "http://gitlab.devzone.internal", true},
		{"gitops.url avec chemin refusé", KeyGitOpsURL, "https://gitlab.devzone.internal/api", true},
		{"gitops.url sans hôte refusé", KeyGitOpsURL, "https://", true},
		{"gitops.url avec identifiants refusé", KeyGitOpsURL, "https://user@gitlab.devzone.internal", true},
		{"gitops.url avec requête refusée", KeyGitOpsURL, "https://gitlab.devzone.internal?x=1", true},
		{"gitops.url vide refusé", KeyGitOpsURL, "", true},
		{"gitops.project groupe/projet valide", KeyGitOpsProject, "plateforme/deploiements", false},
		{"gitops.project sous-groupes valides", KeyGitOpsProject, "a/b/c", false},
		{"gitops.project sans groupe refusé", KeyGitOpsProject, "deploiements", true},
		{"gitops.project double slash refusé", KeyGitOpsProject, "a//b", true},
		{"gitops.project espace refusé", KeyGitOpsProject, "a/b c", true},
		{"gitops.branch main valide", KeyGitOpsBranch, "main", false},
		{"gitops.branch avec tiret et point valide", KeyGitOpsBranch, "release/1.2-rc", false},
		{"gitops.branch double point refusé", KeyGitOpsBranch, "a..b", true},
		{"gitops.branch tiret initial refusé", KeyGitOpsBranch, "-x", true},
		{"gitops.branch slash final refusé", KeyGitOpsBranch, "x/", true},
		{"gitops.branch suffixe .lock refusé", KeyGitOpsBranch, "x.lock", true},
		{"gitops.branch espace refusé", KeyGitOpsBranch, "a b", true},
		{"registry.url https valide", KeyRegistryURL, "https://harbor.devzone.internal", false},
		{"registry.url avec port valide", KeyRegistryURL, "https://harbor.devzone.internal:8443", false},
		{"registry.url http refusé", KeyRegistryURL, "http://harbor.devzone.internal", true},
		{"registry.project valide", KeyRegistryProj, "apps", false},
		{"registry.project avec séparateurs valide", KeyRegistryProj, "my-app.v2", false},
		{"registry.project majuscules refusées", KeyRegistryProj, "Apps", true},
		{"registry.project double tiret refusé", KeyRegistryProj, "a--b", true},
		{"repair.mode dry-run valide", KeyRepairMode, "dry-run", false},
		{"repair.mode active valide", KeyRepairMode, "active", false},
		{"repair.mode apply refusé", KeyRepairMode, "apply", true},
		{"repair.mode vide refusé", KeyRepairMode, "", true},
		{"clé inconnue ignorée", "autre.cle", "n'importe quoi", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			errs := ValidateValues(map[string]string{tc.key: tc.value})
			if got := len(errs) > 0; got != tc.wantErr {
				t.Fatalf("ValidateValues(%s=%q) : erreur=%v, attendu %v (%v)", tc.key, tc.value, got, tc.wantErr, errs)
			}
			if len(errs) > 0 && errs[0].Field != tc.key {
				t.Fatalf("champ en erreur = %q, attendu %q", errs[0].Field, tc.key)
			}
		})
	}
}

// TestValidateValuesCollectsEveryField vérifie que toutes les erreurs sont renvoyées d'un coup.
func TestValidateValuesCollectsEveryField(t *testing.T) {
	errs := ValidateValues(map[string]string{
		KeyGitOpsURL:    "http://x",
		KeyRepairMode:   "apply",
		KeyGitOpsBranch: "ok",
	})
	if len(errs) != 2 {
		t.Fatalf("attendu 2 erreurs, reçu %d : %v", len(errs), errs)
	}
}

// TestValidateTokenTable couvre les bornes de longueur et les espaces du jeton.
func TestValidateTokenTable(t *testing.T) {
	cases := []struct {
		name    string
		value   string
		wantErr bool
	}{
		{"19 caractères refusés", strings.Repeat("a", 19), true},
		{"20 caractères acceptés", strings.Repeat("a", 20), false},
		{"255 caractères acceptés", strings.Repeat("a", 255), false},
		{"256 caractères refusés", strings.Repeat("a", 256), true},
		{"espace refusé", strings.Repeat("a", 19) + " ", true},
		{"retour à la ligne refusé", strings.Repeat("a", 20) + "\n", true},
		{"vide refusé", "", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			errs := ValidateToken(tc.value)
			if got := len(errs) > 0; got != tc.wantErr {
				t.Fatalf("ValidateToken : erreur=%v, attendu %v", got, tc.wantErr)
			}
			for _, fe := range errs {
				// Le message ne doit jamais reprendre la valeur saisie.
				if tc.value != "" && strings.Contains(fe.Message, tc.value) {
					t.Fatal("le message d'erreur contient la valeur du jeton")
				}
			}
		})
	}
}

// TestFromEnvRegistryPrefix vérifie le découpage de DEPLOY_REGISTRY et le préfixe d'image qui en résulte.
func TestFromEnvRegistryPrefix(t *testing.T) {
	cases := []struct {
		name       string
		registry   string
		dryRun     bool
		wantURL    string
		wantProj   string
		wantPrefix string
		wantMode   string
	}{
		{"projet dans le chemin", "harbor.devzone.internal/apps/", false, "https://harbor.devzone.internal", "apps", "harbor.devzone.internal/apps/", ModeActive},
		{"sans projet", "harbor.devzone.internal/", true, "https://harbor.devzone.internal", "", "harbor.devzone.internal/", ModeDryRun},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := FromEnv(config.Config{DeployRegistry: tc.registry, DryRun: tc.dryRun, DeployGitLabURL: "https://gitlab.devzone.internal"})
			if s.Registry.URL != tc.wantURL || s.Registry.Project != tc.wantProj {
				t.Fatalf("registre = %+v", s.Registry)
			}
			if got := s.RegistryPrefix(); got != tc.wantPrefix {
				t.Fatalf("préfixe = %q, attendu %q", got, tc.wantPrefix)
			}
			if s.Repair.Mode != tc.wantMode || s.DryRun() != (tc.wantMode == ModeDryRun) {
				t.Fatalf("mode = %q", s.Repair.Mode)
			}
		})
	}
}

// TestRegistryPrefixVideSansURL vérifie qu'un registre non réglé n'accepte aucune image.
func TestRegistryPrefixVideSansURL(t *testing.T) {
	if got := (Registry{}).RegistryPrefix(); got != "" {
		t.Fatalf("préfixe sans URL = %q, attendu vide", got)
	}
}

// TestValidateActivityRetention vérifie les bornes du délai : 0 (jamais) à 3650 jours, entier.
func TestValidateActivityRetention(t *testing.T) {
	for _, tc := range []struct {
		value   string
		wantErr bool
	}{
		{"0", false}, {"7", false}, {"3650", false},
		{"abc", true}, {"-1", true}, {"3651", true}, {"7.5", true}, {"", true},
	} {
		errs := ValidateValues(map[string]string{KeyActivityRetention: tc.value})
		if got := len(errs) > 0; got != tc.wantErr {
			t.Errorf("value %q: error = %v, want %v (%v)", tc.value, got, tc.wantErr, errs)
		}
	}
}

// TestFromEnvActivityRetention vérifie que la valeur initiale vient de la configuration d'environnement.
func TestFromEnvActivityRetention(t *testing.T) {
	s := FromEnv(config.Config{ActivityRetentionDays: 30})
	if s.Activity.RetentionDays != 30 {
		t.Fatalf("Activity.RetentionDays = %d, want 30", s.Activity.RetentionDays)
	}
}
