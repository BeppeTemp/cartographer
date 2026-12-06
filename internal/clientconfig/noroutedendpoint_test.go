package clientconfig_test

import (
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/clientconfig"
)

// The wording depends on cfg.Agents, the field `sync` reads to decide it has
// something to refresh (cmd/cartographer/sync.go).
func TestNoRoutedEndpointError(t *testing.T) {
	cfg := clientconfig.Default()
	err := clientconfig.NoRoutedEndpointError(cfg)
	if !strings.Contains(err.Error(), "cartographer connect <provider>") || !strings.Contains(err.Error(), "no agent is connected") {
		t.Errorf("no agent: %v", err)
	}
	cfg.AddAgent("claude")
	err = clientconfig.NoRoutedEndpointError(cfg)
	if !strings.Contains(err.Error(), "cartographer sync") || strings.Contains(err.Error(), "connect <provider>") {
		t.Errorf("agent connected: %v", err)
	}
}
