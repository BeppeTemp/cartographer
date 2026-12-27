package plugin

import (
	"bytes"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/plugin/core"
)

// AC-plugin-path-spellings-5
func TestReservedAndDuplicateUnderOtherSpellings(t *testing.T) {
	_, problems := loadHooks([]core.TreeFile{{Path: "hooks/cartographer-boot\ufb06rap/hook.json", Content: []byte("{}")}})
	if !strings.Contains(strings.Join(problems, "\n"), "the name is reserved") {
		t.Errorf("problems = %q", problems)
	}
}

// AC-plugin-path-spellings-6
func TestPreviewAndDiffEscapeOddLetters(t *testing.T) {
	var b bytes.Buffer
	PreviewPermissions(&b, "client", core.SideClient, &core.Permissions{Files: &core.Files{Read: []string{"{documents}/Stra\u00dfen/\u00e8/*"}}})
	DiffPrint(&b, "Stra\u00dfe", Delta{PermissionsAdded: []string{"files read: {documents}/Stra\u00dfen/\u00e8/*"}})
	out := b.String()
	if strings.Count(out, "{documents}/Stra\\u00dfen/\u00e8/*") != 2 || !strings.Contains(out, "changes in Stra\u00dfe,") {
		t.Errorf("output:\n%s", out)
	}
}
