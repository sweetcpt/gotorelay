package config

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestPublicExampleUsesLoopbackAndRequiresCredentials(t *testing.T) {
	path := filepath.Join("..", "..", "..", "..", "configs", "examples", "go.yaml")
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.APIListen != "127.0.0.1:8765" || cfg.OpsUIListen != "127.0.0.1:8766" {
		t.Fatal("public example must bind the API and WebUI to loopback")
	}
	if cfg.Token != "" || cfg.APIHash != "" || cfg.APIID != 0 || cfg.APIToken != "" {
		t.Fatal("public example must leave credentials empty")
	}
	if err := cfg.ValidateStartup(); err == nil || !strings.Contains(err.Error(), "missing required config") {
		t.Fatal("public example must require credentials before startup")
	}
}
