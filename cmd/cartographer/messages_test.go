package main

import (
	"bytes"
	"crypto/ed25519"
	"errors"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/clientconfig"
	"github.com/BeppeTemp/cartographer/internal/provisioning"
	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
)

// AC-guide-and-messages-4
func TestPendingNoticeNamesYes(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	printApplySummary(&out, t.TempDir(), map[string]provisioning.AppliedResult{
		"claude": {NeedsApproval: []contract.Artifact{{Kind: "hook", Name: "h", Source: "kb:kb-a"}}},
	}, false, nil)
	if !strings.Contains(out.String(), "without a terminal add --yes") {
		t.Errorf("notice:\n%s", out.String())
	}
}

// AC-guide-and-messages-4
func TestBareProblemNamesEachKBOnce(t *testing.T) {
	t.Parallel()
	cfg := &clientconfig.Config{
		Servers:    []clientconfig.Server{{Name: "s1", URL: "https://a.example.com"}, {Name: "s2", URL: "https://b.example.com"}},
		ServerName: "s1", ServerURL: "https://a.example.com",
		Clients: map[string]clientconfig.ClientBinding{"claude": {KBs: []string{"kb-a", "s2/kb-a"}, KBsSet: true}},
	}
	err := bareProblem(cfg, map[string][]string{"s1": {"kb-a"}, "s2": {"kb-a"}}, "claude")
	if err == nil {
		t.Fatal("no problem reported")
	}
	msg := err.Error()
	if strings.Count(msg, "client bind claude s2/kb-a") != 0 || !strings.Contains(msg, "client bind claude s1/kb-a") {
		t.Errorf("message: %s", msg)
	}
}

// AC-guide-and-messages-4
func TestBareProblemNamesEachKBOnceForAFolder(t *testing.T) {
	t.Parallel()
	cfg := &clientconfig.Config{
		Servers:    []clientconfig.Server{{Name: "s1", URL: "https://a.example.com"}, {Name: "s2", URL: "https://b.example.com"}},
		ServerName: "s1", ServerURL: "https://a.example.com",
		Workspaces: map[string][]clientconfig.WorkspaceBinding{"claude": {{Path: t.TempDir(), KBs: []string{"kb-a", "s2/kb-a"}}}},
	}
	err := bareProblem(cfg, map[string][]string{"s1": {"kb-a"}, "s2": {"kb-a"}}, "claude")
	if err == nil {
		t.Fatal("no problem reported")
	}
	msg := err.Error()
	if strings.Contains(msg, "s2/kb-a,s2/kb-a") || !strings.Contains(msg, "s2/kb-a") || !strings.Contains(msg, "s1/kb-a,s2/kb-a") {
		t.Errorf("message: %s", msg)
	}
}

// The suggested --unpin-key must remove the pin when two servers serve the name.
// The pins come from a real config, where PinsFor copies a bare one.
func TestUnsignedPin_SuggestsANameUnpinKeyAccepts(t *testing.T) {
	t.Parallel()
	m := contract.Manifest{Artifacts: []contract.Artifact{{Kind: "skill", Name: "s", Source: "kb:s2/shared"}}}
	homes := map[string]serverKB{"s2/shared": {Server: "s2", KB: "shared"}}
	key := strings.Repeat("00", ed25519.PublicKeySize)
	// The last case stores the same key under both names: not a copy.
	for _, names := range [][]string{{"s2/shared"}, {"shared"}, {"s2/shared", "shared"}} {
		stored, signing := names[0], map[string][]string{}
		for _, n := range names {
			signing[n] = []string{key}
		}
		cfg := &clientconfig.Config{
			Servers:     []clientconfig.Server{{Name: "s1", URL: "https://a.example.com"}, {Name: "s2", URL: "https://b.example.com"}},
			KnownKBs:    []string{"s1/shared", "s2/shared"},
			SigningKeys: signing,
		}
		pins, err := pinnedPublicKeys(cfg)
		if err != nil {
			t.Fatal(err)
		}
		_, err = verifiedManifest(m, pins, cfg.SigningKeys, homes)
		if !errors.Is(err, provisioning.ErrSignature) || !strings.Contains(err.Error(), "--unpin-key "+stored+"`") {
			t.Errorf("pin under %s: %v", stored, err)
		}
		if !cfg.RemoveSigningKeys(stored) || len(cfg.SigningKeys) != len(names)-1 {
			t.Errorf("--unpin-key %s left %v", stored, cfg.SigningKeys)
		}
	}
}
