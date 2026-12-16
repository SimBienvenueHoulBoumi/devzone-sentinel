package config

import (
	"fmt"
	"os"
	"strconv"
	"time"
)

// Config holds sentinel settings loaded from environment variables.
// Defaults match the design (docs/conception.md).
type Config struct {
	// NotReadyAfter is how long an unready app must stay unready before being considered in error.
	NotReadyAfter time.Duration
	// RepairAfter is how long an app must stay in error before a repair is attempted.
	RepairAfter time.Duration
	// RepairMaxPerHour is the max repairs per app per hour (0 disables repairs).
	RepairMaxPerHour int
	// DryRun decides and logs without mutating the cluster.
	DryRun bool
	// ListenAddr is the HTTP listen address (e.g. ":8080").
	ListenAddr string
	// GroupsHeader is the HTTP header carrying auth middleware groups.
	GroupsHeader string
	// MetricsInterval is the period between two collections of node and pod usage.
	MetricsInterval time.Duration
	// MetricsRetention is the window kept in memory and in the snapshot.
	MetricsRetention time.Duration
	// MetricsDir is where the metrics snapshot is persisted; empty disables persistence.
	MetricsDir string
}

// Load reads configuration from environment variables.
// An absent or empty variable keeps its default value.
func Load() (Config, error) {
	cfg := Config{
		NotReadyAfter:    10 * time.Minute,
		RepairAfter:      10 * time.Minute,
		RepairMaxPerHour: 3,
		DryRun:           false,
		ListenAddr:       ":8080",
		GroupsHeader:     "X-Auth-Request-Groups",
		MetricsInterval:  30 * time.Second,
		MetricsRetention: 24 * time.Hour,
	}

	var err error
	if cfg.NotReadyAfter, err = durationEnv("NOT_READY_AFTER", cfg.NotReadyAfter); err != nil {
		return Config{}, err
	}
	if cfg.RepairAfter, err = durationEnv("REPAIR_AFTER", cfg.RepairAfter); err != nil {
		return Config{}, err
	}
	if cfg.RepairMaxPerHour, err = intEnv("REPAIR_MAX_PER_HOUR", cfg.RepairMaxPerHour); err != nil {
		return Config{}, err
	}
	if cfg.RepairMaxPerHour < 0 {
		return Config{}, fmt.Errorf("REPAIR_MAX_PER_HOUR must be >= 0, got %d", cfg.RepairMaxPerHour)
	}
	if cfg.DryRun, err = boolEnv("DRY_RUN", cfg.DryRun); err != nil {
		return Config{}, err
	}
	if v := os.Getenv("LISTEN_ADDR"); v != "" {
		cfg.ListenAddr = v
	}
	if v := os.Getenv("GROUPS_HEADER"); v != "" {
		cfg.GroupsHeader = v
	}
	if cfg.MetricsInterval, err = durationEnv("METRICS_INTERVAL", cfg.MetricsInterval); err != nil {
		return Config{}, err
	}
	if cfg.MetricsInterval <= 0 {
		return Config{}, fmt.Errorf("METRICS_INTERVAL must be > 0, got %s", cfg.MetricsInterval)
	}
	if cfg.MetricsRetention, err = durationEnv("METRICS_RETENTION", cfg.MetricsRetention); err != nil {
		return Config{}, err
	}
	// La fenêtre doit contenir au moins une collecte, sinon la série est toujours vide.
	if cfg.MetricsRetention < cfg.MetricsInterval {
		return Config{}, fmt.Errorf("METRICS_RETENTION (%s) must be >= METRICS_INTERVAL (%s)", cfg.MetricsRetention, cfg.MetricsInterval)
	}
	if v := os.Getenv("METRICS_DIR"); v != "" {
		cfg.MetricsDir = v
	}

	return cfg, nil
}

func durationEnv(key string, def time.Duration) (time.Duration, error) {
	v := os.Getenv(key)
	if v == "" {
		return def, nil
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		return 0, fmt.Errorf("%s: invalid duration %q: %w", key, v, err)
	}
	return d, nil
}

func intEnv(key string, def int) (int, error) {
	v := os.Getenv(key)
	if v == "" {
		return def, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return 0, fmt.Errorf("%s: invalid integer %q: %w", key, v, err)
	}
	return n, nil
}

func boolEnv(key string, def bool) (bool, error) {
	v := os.Getenv(key)
	if v == "" {
		return def, nil
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		return false, fmt.Errorf("%s: invalid boolean %q: %w", key, v, err)
	}
	return b, nil
}
