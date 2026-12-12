package contract

import (
	"reflect"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/okf"
)

func TestForeignToolNames(t *testing.T) {
	parse := func(raw string) *okf.Frontmatter {
		t.Helper()
		fm, err := okf.ParseFrontmatter(raw)
		if err != nil {
			t.Fatal(err)
		}
		return fm
	}
	cases := []struct {
		name string
		fm   string
		want []ForeignTool
	}{
		{"flow list", "tools: [Read, run_command, Bash]", []ForeignTool{{"run_command", []string{"antigravity"}}}},
		{"block list", "tools:\n  - fs_unknown\n  - execute_bash\n  - Grep", []ForeignTool{{"execute_bash", []string{"kiro"}}}},
		{"scalar", "tools: Read,  write_file , write_file", []ForeignTool{{"write_file", []string{"antigravity"}}}},
		{"two clients", "tools: [read_file]", []ForeignTool{{"read_file", []string{"antigravity", "kiro"}}}},
		{"claude names only", "tools: [Read, Write, Edit, Bash, Grep, Glob]", nil},
		{"neither a string nor a list", "tools:\n  a: run_command", nil},
		{"empty value", "tools:", nil},
		{"no tools", "name: x", nil},
		{"providers entry is not top level", "providers:\n  antigravity:\n    tools: [run_command]", nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := ForeignToolNames(parse(c.fm)); !reflect.DeepEqual(got, c.want) {
				t.Fatalf("got %+v, want %+v", got, c.want)
			}
		})
	}
	if ForeignToolNames(nil) != nil {
		t.Fatal("nil frontmatter must give nil")
	}
}
