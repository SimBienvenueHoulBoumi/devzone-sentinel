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
		{"gitops.url http refused", KeyGitOpsURL, "http://gitlab.devzone.internal", true},
		{"gitops.url with path refused", KeyGitOpsURL, "https://gitlab.devzone.internal/api", true},
		{"gitops.url without host refused", KeyGitOpsURL, "https://", true},
		{"gitops.url with credentials refused", KeyGitOpsURL, "https://user@gitlab.devzone.internal", true},
		{"gitops.url with query refused", KeyGitOpsURL, "https://gitlab.devzone.internal?x=1", true},
		{"empty gitops.url refused", KeyGitOpsURL, "", true},
		{"gitops.project groupe/projet valide", KeyGitOpsProject, "plateforme/deploiements", false},
		{"gitops.project sous-groupes valides", KeyGitOpsProject, "a/b/c", false},
		{"gitops.project without group refused", KeyGitOpsProject, "deploiements", true},
		{"gitops.project double slash refused", KeyGitOpsProject, "a//b", true},
		{"gitops.project with space refused", KeyGitOpsProject, "a/b c", true},
		{"gitops.branch main valide", KeyGitOpsBranch, "main", false},
		{"gitops.branch with dash and dot valid", KeyGitOpsBranch, "release/1.2-rc", false},
		{"gitops.branch double dot refused", KeyGitOpsBranch, "a..b", true},
		{"gitops.branch leading dash refused", KeyGitOpsBranch, "-x", true},
		{"gitops.branch trailing slash refused", KeyGitOpsBranch, "x/", true},
		{"gitops.branch .lock suffix refused", KeyGitOpsBranch, "x.lock", true},
		{"gitops.branch with space refused", KeyGitOpsBranch, "a b", true},
		{"registry.url https valide", KeyRegistryURL, "https://harbor.devzone.internal", false},
		{"registry.url with port valid", KeyRegistryURL, "https://harbor.devzone.internal:8443", false},
		{"registry.url http refused", KeyRegistryURL, "http://harbor.devzone.internal", true},
		{"registry.project valide", KeyRegistryProj, "apps", false},
		{"registry.project with separators valid", KeyRegistryProj, "my-app.v2", false},
		{"registry.project uppercase refused", KeyRegistryProj, "Apps", true},
		{"registry.project double dash refused", KeyRegistryProj, "a--b", true},
		{"repair.mode dry-run valide", KeyRepairMode, "dry-run", false},
		{"repair.mode active valide", KeyRepairMode, "active", false},
		{"repair.mode apply refused", KeyRepairMode, "apply", true},
		{"empty repair.mode refused", KeyRepairMode, "", true},
		{"unknown key ignored", "autre.cle", "n'importe quoi", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			errs := ValidateValues(map[string]string{tc.key: tc.value})
			if got := len(errs) > 0; got != tc.wantErr {
				t.Fatalf("ValidateValues(%s=%q): error=%v, want %v (%v)", tc.key, tc.value, got, tc.wantErr, errs)
			}
			if len(errs) > 0 && errs[0].Field != tc.key {
				t.Fatalf("failing field = %q, want %q", errs[0].Field, tc.key)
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
		t.Fatalf("want 2 errors, got %d: %v", len(errs), errs)
	}
}

// TestValidateTokenTable couvre les bornes de longueur et les espaces du jeton.
func TestValidateTokenTable(t *testing.T) {
	cases := []struct {
		name    string
		value   string
		wantErr bool
	}{
		{"19 characters refused", strings.Repeat("a", 19), true},
		{"20 characters accepted", strings.Repeat("a", 20), false},
		{"255 characters accepted", strings.Repeat("a", 255), false},
		{"256 characters refused", strings.Repeat("a", 256), true},
		{"space refused", strings.Repeat("a", 19) + " ", true},
		{"newline refused", strings.Repeat("a", 20) + "\n", true},
		{"empty refused", "", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			errs := ValidateToken(tc.value)
			if got := len(errs) > 0; got != tc.wantErr {
				t.Fatalf("ValidateToken: error=%v, want %v", got, tc.wantErr)
			}
			for _, fe := range errs {
				// Le message ne doit jamais reprendre la valeur saisie.
				if tc.value != "" && strings.Contains(fe.Message, tc.value) {
					t.Fatal("the error message contains the token value")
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
		{"project in the path", "harbor.devzone.internal/apps/", false, "https://harbor.devzone.internal", "apps", "harbor.devzone.internal/apps/", ModeActive},
		{"without project", "harbor.devzone.internal/", true, "https://harbor.devzone.internal", "", "harbor.devzone.internal/", ModeDryRun},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := FromEnv(config.Config{DeployRegistry: tc.registry, DryRun: tc.dryRun, DeployGitLabURL: "https://gitlab.devzone.internal"})
			if s.Registry.URL != tc.wantURL || s.Registry.Project != tc.wantProj {
				t.Fatalf("registre = %+v", s.Registry)
			}
			if got := s.RegistryPrefix(); got != tc.wantPrefix {
				t.Fatalf("prefix = %q, want %q", got, tc.wantPrefix)
			}
			if s.Repair.Mode != tc.wantMode || s.DryRun() != (tc.wantMode == ModeDryRun) {
				t.Fatalf("mode = %q", s.Repair.Mode)
			}
		})
	}
}

// TestRegistryPrefixEmptyWithoutURL vérifie qu'un registre non réglé n'accepte aucune image.
func TestRegistryPrefixEmptyWithoutURL(t *testing.T) {
	if got := (Registry{}).RegistryPrefix(); got != "" {
		t.Fatalf("prefix without URL = %q, want empty", got)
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
