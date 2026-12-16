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
	} {
		t.Setenv(k, "")
	}
}
