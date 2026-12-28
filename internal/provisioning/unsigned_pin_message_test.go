package provisioning_test

import (
	"crypto/ed25519"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/provisioning"
	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
)

// AC-guide-and-messages-4
func TestVerifiedManifest_UnsignedUnderAPinNamesTheWayOut(t *testing.T) {
	t.Parallel()
	pub, _, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	m := contract.Manifest{Artifacts: []contract.Artifact{{Kind: "skill", Name: "s", Source: "kb:kb-a"}}}
	_, err = provisioning.VerifiedManifest(m, map[string][]ed25519.PublicKey{"kb-a": {pub}})
	if err == nil || !strings.HasSuffix(err.Error(), "--unpin-key kb-a` (docs/configurator.md, signing_keys)") {
		t.Errorf("err = %v", err)
	}
}
