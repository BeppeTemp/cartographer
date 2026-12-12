package contract

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

func fm(body string) []byte { return []byte("---\nname: x\ndescription: d\n" + body + "---\nbody\n") }

// AC-secrets-run-7: a shell command string in mcpServers, mcp_servers and
// mcp-servers, at any depth and through aliases and merge keys.
func TestFrontmatterMCPShellCommands_Found(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		content []byte
		want    []ShellHit
	}{
		"mcpServers": {fm("mcpServers:\n  piped:\n    command: bash\n    args: [\"-c\", \"srv | tee log\"]\n"),
			[]ShellHit{{Server: "piped", Interpreter: "bash", Flag: "-c"}}},
		"mcp_servers flow": {fm("mcp_servers: {a: {command: /bin/sh, args: [-lc, x]}}\n"),
			[]ShellHit{{Server: "a", Interpreter: "sh", Flag: "-lc"}}},
		"mcp-servers list with name": {fm("mcp-servers:\n  - name: ps\n    command: PWSH.EXE\n    args: [-Command, x]\n"),
			[]ShellHit{{Server: "ps", Interpreter: "pwsh", Flag: "-Command"}}},
		"nested providers": {fm("providers:\n  claude:\n    mcpServers:\n      deep:\n        command: env\n        args: [FOO=1, sh, -c, x]\n"),
			[]ShellHit{{Server: "deep", Interpreter: "sh", Flag: "-c"}}},
		"alias": {fm("shared: &s\n  command: cmd\n  args: [/c, dir]\nmcpServers:\n  one: *s\n  two: *s\n"),
			[]ShellHit{{Server: "one", Interpreter: "cmd", Flag: "/c"}, {Server: "two", Interpreter: "cmd", Flag: "/c"}}},
		"command as a list": {fm("mcpServers:\n  l:\n    command: [bash, -c]\n    args: [x]\n"),
			[]ShellHit{{Server: "l", Interpreter: "bash", Flag: "-c"}}},
		"merge key": {fm("base: &b\n  command: zsh\nmcpServers:\n  m:\n    <<: *b\n    args: [-c, x]\n"),
			[]ShellHit{{Server: "m", Interpreter: "zsh", Flag: "-c"}}},
	}
	for name, c := range cases {
		got := FrontmatterMCPShellCommands(c.content)
		for i := range got {
			if got[i].Spec == "" {
				t.Errorf("%s: hit %d has no Spec", name, i)
			}
			got[i].Spec = ""
		}
		if !slices.Equal(got, c.want) {
			t.Errorf("%s: got %+v, want %+v", name, got, c.want)
		}
	}
}

func TestFrontmatterMCPShellCommands_NotFound(t *testing.T) {
	t.Parallel()
	for name, content := range map[string][]byte{
		"program and args":   fm("mcpServers:\n  s:\n    command: srv\n    args: [-c, cfg]\n"),
		"script keeps -c":    fm("mcpServers:\n  s:\n    command: bash\n    args: [run.sh, -c, x]\n"),
		"shell outside key":  fm("hooks:\n  s:\n    command: bash\n    args: [-c, x]\n"),
		"http server":        fm("mcpServers:\n  s:\n    url: https://example.com/mcp\n"),
		"no frontmatter":     []byte("# just text\n"),
		"unparsable":         []byte("---\nmcpServers: [unclosed\n---\n"),
		"never closed block": []byte("---\nmcpServers:\n  s: {command: bash, args: [-c, x]}\n"),
	} {
		if got := FrontmatterMCPShellCommands(content); len(got) != 0 {
			t.Errorf("%s: unexpected hits %+v", name, got)
		}
	}
}

// An alias cycle ends instead of looping.
func TestFrontmatterMCPShellCommands_AliasCycle(t *testing.T) {
	t.Parallel()
	_ = FrontmatterMCPShellCommands(fm("mcpServers: &a\n  loop: *a\n"))
}

// A document of aliases of aliases expands to exponentially many paths; the
// walk must stay linear, and a sequence that merges itself must end.
func TestFrontmatterMCPShellCommands_AliasBomb(t *testing.T) {
	t.Parallel()
	var b strings.Builder
	b.WriteString("l0: &l0 [x, y, z, x, y, z, x, y, z]\n")
	for i := 1; i < 12; i++ {
		fmt.Fprintf(&b, "l%d: &l%d [", i, i)
		for j := 0; j < 9; j++ {
			if j > 0 {
				b.WriteString(", ")
			}
			fmt.Fprintf(&b, "*l%d", i-1)
		}
		b.WriteString("]\n")
	}
	b.WriteString("mcpServers: *l11\n")
	done := make(chan struct{})
	go func() {
		FrontmatterMCPShellCommands(fm(b.String()))
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the walk of an alias bomb did not finish")
	}
	_ = FrontmatterMCPShellCommands(fm("m: &m [*m]\nmcpServers:\n  s:\n    <<: *m\n    command: sh\n    args: [-c, x]\n"))
}

// A merge-key bomb: each level merges two aliases of the next, so the paths
// double per level while the file stays small. The walk reads each node once,
// and a document past the budget is one unreadable hit (fail safe), never a
// hang.
func TestFrontmatterMCPShellCommands_MergeBomb(t *testing.T) {
	t.Parallel()
	var b strings.Builder
	b.WriteString("l0: &l0 {command: sh, args: [-c, x]}\n")
	for i := 1; i <= 40; i++ {
		fmt.Fprintf(&b, "l%d: &l%d {<<: [*l%d, *l%d]}\n", i, i, i-1, i-1)
	}
	b.WriteString("mcpServers:\n  s: {<<: *l40}\n")
	var got []ShellHit
	done := make(chan struct{})
	go func() {
		got = FrontmatterMCPShellCommands(fm(b.String()))
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("the walk of a merge-key bomb did not finish")
	}
	if len(got) == 0 {
		t.Fatal("a merge-key bomb with a shell server gave no hit")
	}

	// Distinct aliases of one sequence are one source.
	var c strings.Builder
	for i := 40; i >= 1; i-- {
		next := "[*a%d, *a%d]"
		if i == 40 {
			next = "[{command: sh, args: [-c, x]}]"
		} else {
			next = fmt.Sprintf(next, i+1, i+1)
		}
		fmt.Fprintf(&c, "a%d: &a%d %s\n", i, i, next)
	}
	c.WriteString("mcpServers:\n  s: {<<: *a1}\n")
	start := time.Now()
	_ = FrontmatterMCPShellCommands(fm(c.String()))
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("sequence bomb took %v", d)
	}
}
