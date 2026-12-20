package config

import (
	"testing"
	"time"
)

func TestLoadDefaults(t *testing.T) {
	// No env vars set: design defaults apply.
	clearConfigEnv(t)

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() unexpected error: %v", err)
	}

	if cfg.NotReadyAfter != 10*time.Minute {
		t.Errorf("NotReadyAfter = %v, want %v", cfg.NotReadyAfter, 10*time.Minute)
	}
	if cfg.RepairAfter != 10*time.Minute {
		t.Errorf("RepairAfter = %v, want %v", cfg.RepairAfter, 10*time.Minute)
	}
	if cfg.RepairMaxPerHour != 3 {
		t.Errorf("RepairMaxPerHour = %d, want 3", cfg.RepairMaxPerHour)
	}
	if cfg.DryRun {
		t.Errorf("DryRun = true, want false")
	}
	if cfg.ListenAddr != ":8080" {
		t.Errorf("ListenAddr = %q, want %q", cfg.ListenAddr, ":8080")
	}
	if cfg.GroupsHeader != "X-Auth-Request-Groups" {
		t.Errorf("GroupsHeader = %q, want %q", cfg.GroupsHeader, "X-Auth-Request-Groups")
	}
}

func TestLoadFromEnv(t *testing.T) {
	clearConfigEnv(t)
	t.Setenv("NOT_READY_AFTER", "5m")
	t.Setenv("REPAIR_AFTER", "2m")
	t.Setenv("REPAIR_MAX_PER_HOUR", "7")
	t.Setenv("DRY_RUN", "true")
	t.Setenv("LISTEN_ADDR", "127.0.0.1:9090")
	t.Setenv("GROUPS_HEADER", "X-Remote-Groups")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() unexpected error: %v", err)
	}

	if cfg.NotReadyAfter != 5*time.Minute {
		t.Errorf("NotReadyAfter = %v, want %v", cfg.NotReadyAfter, 5*time.Minute)
	}
	if cfg.RepairAfter != 2*time.Minute {
		t.Errorf("RepairAfter = %v, want %v", cfg.RepairAfter, 2*time.Minute)
	}
	if cfg.RepairMaxPerHour != 7 {
		t.Errorf("RepairMaxPerHour = %d, want 7", cfg.RepairMaxPerHour)
	}
	if !cfg.DryRun {
		t.Errorf("DryRun = false, want true")
	}
	if cfg.ListenAddr != "127.0.0.1:9090" {
		t.Errorf("ListenAddr = %q, want %q", cfg.ListenAddr, "127.0.0.1:9090")
	}
	if cfg.GroupsHeader != "X-Remote-Groups" {
		t.Errorf("GroupsHeader = %q, want %q", cfg.GroupsHeader, "X-Remote-Groups")
	}
}

func TestLoadInvalidValues(t *testing.T) {
	tests := []struct {
		name string
		key  string
		val  string
	}{
		{name: "invalid notReadyAfter duration", key: "NOT_READY_AFTER", val: "nope"},
		{name: "invalid repairAfter duration", key: "REPAIR_AFTER", val: "3"},
		{name: "invalid repairMaxPerHour integer", key: "REPAIR_MAX_PER_HOUR", val: "many"},
		{name: "negative repairMaxPerHour", key: "REPAIR_MAX_PER_HOUR", val: "-1"},
		{name: "invalid dryRun bool", key: "DRY_RUN", val: "maybe"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			clearConfigEnv(t)
			t.Setenv(tt.key, tt.val)

			_, err := Load()
			if err == nil {
				t.Fatalf("Load() expected error for %s=%q", tt.key, tt.val)
			}
		})
	}
}

func TestLoadRepairMaxPerHourZero(t *testing.T) {
	// Zero is valid: it disables repairs (quota reached immediately).
	clearConfigEnv(t)
	t.Setenv("REPAIR_MAX_PER_HOUR", "0")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() unexpected error: %v", err)
	}
	if cfg.RepairMaxPerHour != 0 {
		t.Errorf("RepairMaxPerHour = %d, want 0", cfg.RepairMaxPerHour)
	}
}

func TestLoadMetricsDefaults(t *testing.T) {
	clearConfigEnv(t)

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() unexpected error: %v", err)
	}
	if cfg.MetricsInterval != 30*time.Second {
		t.Errorf("MetricsInterval = %v, want 30s", cfg.MetricsInterval)
	}
	if cfg.MetricsRetention != 24*time.Hour {
		t.Errorf("MetricsRetention = %v, want 24h", cfg.MetricsRetention)
	}
	if cfg.MetricsDir != "" {
		t.Errorf("MetricsDir = %q, want empty (persistence disabled)", cfg.MetricsDir)
	}
}

func TestLoadMetricsFromEnv(t *testing.T) {
	clearConfigEnv(t)
	t.Setenv("METRICS_INTERVAL", "1m")
	t.Setenv("METRICS_RETENTION", "6h")
	t.Setenv("METRICS_DIR", "/data/metrics")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() unexpected error: %v", err)
	}
	if cfg.MetricsInterval != time.Minute {
		t.Errorf("MetricsInterval = %v, want 1m", cfg.MetricsInterval)
	}
	if cfg.MetricsRetention != 6*time.Hour {
		t.Errorf("MetricsRetention = %v, want 6h", cfg.MetricsRetention)
	}
	if cfg.MetricsDir != "/data/metrics" {
		t.Errorf("MetricsDir = %q, want /data/metrics", cfg.MetricsDir)
	}
}

func TestLoadMetricsInvalidValues(t *testing.T) {
	tests := []struct {
		name string
		env  map[string]string
	}{
		{name: "invalid interval", env: map[string]string{"METRICS_INTERVAL": "soon"}},
		{name: "zero interval", env: map[string]string{"METRICS_INTERVAL": "0s"}},
		{name: "invalid retention", env: map[string]string{"METRICS_RETENTION": "a day"}},
		{name: "retention shorter than interval", env: map[string]string{"METRICS_INTERVAL": "2m", "METRICS_RETENTION": "1m"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			clearConfigEnv(t)
			for k, v := range tt.env {
				t.Setenv(k, v)
			}
			if _, err := Load(); err == nil {
				t.Fatalf("Load() expected error for %v", tt.env)
			}
		})
	}
}

// clearConfigEnv clears config env vars to isolate each test.
// An empty value is treated as unset by Load (default applies).
func clearConfigEnv(t *testing.T) {
	t.Helper()
	for _, k := range []string{
		"NOT_READY_AFTER",
		"REPAIR_AFTER",
		"REPAIR_MAX_PER_HOUR",
		"DRY_RUN",
		"LISTEN_ADDR",
		"GROUPS_HEADER",
		"METRICS_INTERVAL",
		"METRICS_RETENTION",
		"METRICS_DIR",
		"SATURATION_PERCENT",
		"SATURATION_SAMPLES",
		"EVENTS_TOKEN",
		"AGENT_SIGNING_KEY_FILE",
		"ACTIVITY_RETENTION_DAYS",
		"ACTIVITY_PRUNE_INTERVAL",
	} {
		t.Setenv(k, "")
	}
}

// TestLoadActivityDefaults vérifie le délai de conservation par défaut (7 jours) et la fréquence du ménage (1 h).
func TestLoadActivityDefaults(t *testing.T) {
	clearConfigEnv(t)
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() unexpected error: %v", err)
	}
	if cfg.ActivityRetentionDays != 7 {
		t.Errorf("ActivityRetentionDays = %d, want 7", cfg.ActivityRetentionDays)
	}
	if cfg.ActivityPruneInterval != time.Hour {
		t.Errorf("ActivityPruneInterval = %v, want 1h", cfg.ActivityPruneInterval)
	}
}

func TestLoadActivityFromEnv(t *testing.T) {
	clearConfigEnv(t)
	t.Setenv("ACTIVITY_RETENTION_DAYS", "30")
	t.Setenv("ACTIVITY_PRUNE_INTERVAL", "15m")
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() unexpected error: %v", err)
	}
	if cfg.ActivityRetentionDays != 30 {
		t.Errorf("ActivityRetentionDays = %d, want 30", cfg.ActivityRetentionDays)
	}
	if cfg.ActivityPruneInterval != 15*time.Minute {
		t.Errorf("ActivityPruneInterval = %v, want 15m", cfg.ActivityPruneInterval)
	}
}

func TestLoadActivityInvalid(t *testing.T) {
	for _, tc := range []struct{ key, value string }{
		{"ACTIVITY_RETENTION_DAYS", "abc"},
		{"ACTIVITY_PRUNE_INTERVAL", "often"},
		{"ACTIVITY_PRUNE_INTERVAL", "0s"},
		{"ACTIVITY_PRUNE_INTERVAL", "-1m"},
		{"ACTIVITY_RETENTION_DAYS", "-1"},
	} {
		clearConfigEnv(t)
		t.Setenv(tc.key, tc.value)
		if _, err := Load(); err == nil {
			t.Errorf("Load() with %s=%q: expected error", tc.key, tc.value)
		}
	}
}

func TestLoadAgentSigningKeyFile(t *testing.T) {
	clearConfigEnv(t)
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() unexpected error: %v", err)
	}
	if cfg.AgentSigningKeyFile != "" {
		t.Errorf("AgentSigningKeyFile = %q, want empty", cfg.AgentSigningKeyFile)
	}
	t.Setenv("AGENT_SIGNING_KEY_FILE", "/var/run/signing/key")
	cfg, err = Load()
	if err != nil {
		t.Fatalf("Load() unexpected error: %v", err)
	}
	if cfg.AgentSigningKeyFile != "/var/run/signing/key" {
		t.Errorf("AgentSigningKeyFile = %q, want /var/run/signing/key", cfg.AgentSigningKeyFile)
	}
}
