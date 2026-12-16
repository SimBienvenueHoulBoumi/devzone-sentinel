package config

import "testing"

func TestLoadSaturationAndEventsDefaults(t *testing.T) {
	clearConfigEnv(t)

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() unexpected error: %v", err)
	}
	if cfg.SaturationPercent != 90 {
		t.Errorf("SaturationPercent = %v, want 90", cfg.SaturationPercent)
	}
	if cfg.SaturationSamples != 3 {
		t.Errorf("SaturationSamples = %d, want 3", cfg.SaturationSamples)
	}
	// Sans jeton, la route POST /api/events est désactivée.
	if cfg.EventsToken != "" {
		t.Errorf("EventsToken = %q, want empty (route disabled)", cfg.EventsToken)
	}
}

func TestLoadSaturationAndEventsFromEnv(t *testing.T) {
	clearConfigEnv(t)
	t.Setenv("SATURATION_PERCENT", "85.5")
	t.Setenv("SATURATION_SAMPLES", "5")
	t.Setenv("EVENTS_TOKEN", "s3cret-token")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() unexpected error: %v", err)
	}
	if cfg.SaturationPercent != 85.5 {
		t.Errorf("SaturationPercent = %v, want 85.5", cfg.SaturationPercent)
	}
	if cfg.SaturationSamples != 5 {
		t.Errorf("SaturationSamples = %d, want 5", cfg.SaturationSamples)
	}
	if cfg.EventsToken != "s3cret-token" {
		t.Errorf("EventsToken non chargé depuis l'environnement")
	}
}

func TestLoadSaturationAndEventsInvalidValues(t *testing.T) {
	tests := []struct {
		name string
		env  map[string]string
	}{
		{name: "percent not a number", env: map[string]string{"SATURATION_PERCENT": "high"}},
		{name: "percent zero", env: map[string]string{"SATURATION_PERCENT": "0"}},
		{name: "percent negative", env: map[string]string{"SATURATION_PERCENT": "-5"}},
		{name: "percent above 100", env: map[string]string{"SATURATION_PERCENT": "101"}},
		{name: "samples not an integer", env: map[string]string{"SATURATION_SAMPLES": "three"}},
		{name: "samples zero", env: map[string]string{"SATURATION_SAMPLES": "0"}},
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
