package mcpserver

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/kb"
)

// AC-asset-check-6: asset_write judges the decoded bytes, not the base64 text.
func TestAssetWriteChecksDecodedBytes(t *testing.T) {
	t.Parallel()
	freshnessBackends(t, func(t *testing.T, k *kb.KB, s *Server) {
		expandOwner(t, k)
		// "hello" under .png: refused, and the text names the extension and the detected type.
		res := callTool(t, s, "asset_write", `{"concept_id":"`+assetOwner+`","path":"a.png","content":"aGVsbG8=","encoding":"base64"}`)
		if !res.IsError || !strings.Contains(resultText(res), "the content is text, not a png file (extension .png)") {
			t.Fatalf("mismatch: %+v", res)
		}
		if res := callTool(t, s, "asset_read", `{"concept_id":"`+assetOwner+`","path":"a.png"}`); !res.IsError {
			t.Fatalf("a refused asset was written: %+v", res)
		}
		// The PNG signature as base64 passes.
		callOK(t, s, "asset_write", `{"concept_id":"`+assetOwner+`","path":"a.png","content":"iVBORw0KGgo=","encoding":"base64"}`)
		// The same letters as a text body are not a PNG.
		res = callTool(t, s, "asset_write", `{"concept_id":"`+assetOwner+`","path":"b.png","content":"iVBORw0KGgo="}`)
		if !res.IsError {
			t.Fatalf("text body accepted: %+v", res)
		}
	})
}

// AC-asset-check-10
func TestConceptTransfer_RefusesAMislabelledAssetWhole(t *testing.T) {
	t.Parallel()
	f := newTransferFixture(t)
	xferWrite(t, f.a, "notes/dossier/index.md", "---\ntype: Note\ntitle: Dossier\n---\n![d](diagram.png)\n")
	xferWrite(t, f.a, "notes/dossier/diagram.png", "SECRETTEXT, not a png")
	xferWrite(t, f.a, "notes/dossier/data.csv", "a,b\n")
	xferCommit(t, f.a)
	headA, headB := xferHead(t, f.a), xferHead(t, f.b)

	res := f.transfer(t, `{"target_kb":"kb-b","moves":[{"source_id":"notes/dossier","target_id":"wiki/dossier"}]}`)
	text := xferText(res)
	if !res.IsError || !strings.Contains(text, "diagram.png") || !strings.Contains(text, "not a png file") || strings.Contains(text, "SECRET") {
		t.Fatalf("want a refusal naming the file and no content: %s", text)
	}
	if xferHead(t, f.a) != headA || xferHead(t, f.b) != headB {
		t.Error("a refused transfer committed")
	}
	if _, err := os.Stat(filepath.Join(f.b.DataRoot(), "wiki", "dossier")); !os.IsNotExist(err) {
		t.Error("the target holds a partial copy")
	}
	if _, err := os.Stat(filepath.Join(f.a.DataRoot(), "notes", "dossier", "diagram.png")); err != nil {
		t.Errorf("the source lost the file: %v", err)
	}
	xferClean(t, f.a)
	xferClean(t, f.b)
}
