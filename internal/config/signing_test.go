package config

import "testing"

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
