// Package kbregistry lists KBs. It reads the KB whose pages list the served KBs.
package kbregistry

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/BeppeTemp/cartographer/internal/config"
	"github.com/BeppeTemp/cartographer/internal/kb"
	"github.com/BeppeTemp/cartographer/internal/okf"
)

const entryType, entryPrefix, maxText = "kb-entry", "kbs/", 200

var lifecycles, visibilities = []string{"active", "archived", "revoked"}, []string{"private", "internal", "public"}

// GuideText is what the guide of the registry KB says of an entry: the format
// Read accepts. Its addresses are placeholders, never one from a configuration.
const GuideText = "\n## This KB is the registry\n\n" +
	"Each served KB is one page `kbs/<name>` (`<name>` is the mount name) of type `" + entryType + "`. " +
	"Required: `type`, and `remote` (the git remote, with no password, under a prefix of the server's `registry.remotes`) while `lifecycle` is `active` (the default). " +
	"`grants` lists `<role>:<r|rw>` and opens the KB to those roles. Example frontmatter:\n\n" +
	"```yaml\ntype: " + entryType + "\nremote: https://git.example.com/projects/kb-p1\ngrants: [\"app:rw\"]\n```\n\n" +
	"The server mounts it on its next pass: `kb_status` `registry` shows `entries`, `mounted` and the `findings` of a refused entry.\n"

type Grant struct{ Role, Access string } // Access is "r" or "rw"

type Entry struct {
	Name, Remote, Branch, Owner string
	Parent, Visibility, Project string
	Lifecycle                   string
	Grants                      []Grant
	// DeclaredGrants are the "<role>:<access>" strings as written, those of
	// an unknown role included.
	DeclaredGrants []string
}

type Severity string

const (
	SeverityError   Severity = "error"   // the entry is ignored
	SeverityWarning Severity = "warning" // the entry is used
)

// Finding is one thing wrong with an entry, naming no server path or remote.
type Finding struct {
	Code, Entry, Detail string
	Severity            Severity
	Other               string // another entry Detail names, "" for none
}

func (f Finding) String() string {
	return fmt.Sprintf("registry entry %q: %s: %s", f.Entry, f.Code, f.Detail)
}

// Load is config.Load that also refuses a `registry:` block serve would not start on.
func Load(path string) (*config.Config, error) {
	cfg, err := config.Load(path)
	if err != nil {
		return nil, err
	}
	return cfg, checkFile(cfg)
}

func checkFile(cfg *config.Config) error {
	if cfg.Registry.KB == "" {
		return cfg.RegistryErr
	}
	_, err := ParseRemotes(cfg.Registry.Remotes)
	return err
}

// CheckConfig also wants data and http, which may come from the environment or a flag.
func CheckConfig(cfg *config.Config) error {
	if err := checkFile(cfg); err != nil || cfg.Registry.KB == "" {
		return err
	}
	if cfg.Data == "" {
		return fmt.Errorf("registry requires data: (registry KBs are cloned under the data directory)")
	}
	if cfg.HTTP == "" {
		return fmt.Errorf("registry needs the HTTP server (stdio serves one KB)")
	}
	return nil
}

// Read returns the valid entries of k, by name, and what is wrong with the others.
// A grant to a role existing (nil: every role) does not know is left out.
func Read(k *kb.KB, registryName string, remotes Remotes, existing func(role string) bool) (entries []Entry, findings []Finding, err error) {
	catalog, err := k.ConceptCatalog()
	if err != nil {
		return nil, nil, err
	}
	type page struct {
		name string
		fm   *okf.Frontmatter
		code string // why the page cannot be judged
		err  error
	}
	var pages []page
	names := map[string]bool{}
	for _, c := range catalog {
		// A file whose frontmatter does not parse has no type in the catalog.
		if !strings.HasPrefix(string(c.ID), entryPrefix) || (c.Type != entryType && c.Type != "") {
			continue
		}
		p := page{name: strings.TrimPrefix(string(c.ID), entryPrefix)}
		// kbs/x.md and kbs/x/index.md share one id: one entry.
		if names[p.name] {
			continue
		}
		data, err := k.ReadConcept(c.ID)
		if err != nil {
			// One page must not hide the others; err may name a server path.
			p.code, p.err = "unreadable", errors.New("the page cannot be read")
			pages, names[p.name] = append(pages, p), true
			continue
		}
		raw, _, has := okf.SplitFrontmatter(data.Content)
		if !has && !strings.HasPrefix(strings.TrimPrefix(data.Content, "\ufeff"), "---") {
			continue
		}
		p.code = "bad_frontmatter"
		p.fm, p.err = okf.ParseFrontmatter(raw)
		if !has {
			p.err = errors.New("the frontmatter is not closed")
		} else if p.err == nil {
			if t, _ := p.fm.Get("type"); t != entryType {
				continue
			}
		}
		pages = append(pages, p)
		names[p.name] = true
	}
	slices.SortFunc(pages, func(a, b page) int { return strings.Compare(a.name, b.name) })
	served := map[string]string{} // remote key → the entry that serves it
	for _, p := range pages {
		bad := false
		report := func(severity Severity, code, format string, args ...any) {
			bad = bad || severity == SeverityError
			findings = append(findings, Finding{Code: code, Entry: p.name, Detail: fmt.Sprintf(format, args...), Severity: severity})
		}
		fail := func(code, format string, args ...any) { report(SeverityError, code, format, args...) }
		if p.err != nil {
			fail(p.code, "%s", p.err)
			continue
		}
		text := func(key string) (value string, ok bool) {
			v, _ := p.fm.Get(key)
			s, ok := v.(string)
			if !ok && v != nil {
				return fmt.Sprint(v), false
			}
			return strings.TrimSpace(s), true
		}
		oneOf := func(key, code string, values []string, want string) string {
			v, ok := text(key)
			if v == "" {
				return values[0]
			}
			if !ok || !slices.Contains(values, v) {
				fail(code, "%q is not %s", v, want)
			}
			return v
		}
		bounded := func(key, code string) string {
			v, ok := text(key)
			if !ok || utf8.RuneCountInString(v) > maxText || strings.ContainsFunc(v, unicode.IsControl) {
				fail(code, "at most %d characters, no control character", maxText)
			}
			return v
		}
		e := Entry{Name: p.name}
		if err := config.ValidateKBName(p.name); err != nil {
			fail("bad_name", "%s", err)
		}
		switch p.name {
		case "routed":
			fail("reserved_name", `"routed" is the routed endpoint's path`)
		case registryName:
			fail("reserved_name", "the registry KB cannot have an entry of its own")
		}
		e.Lifecycle = oneOf("lifecycle", "bad_lifecycle", lifecycles, "active, archived or revoked")
		e.Visibility = oneOf("visibility", "bad_visibility", visibilities, "private, internal or public")
		e.Owner, e.Project = bounded("owner", "bad_owner"), bounded("project", "bad_project")
		var ok bool
		if e.Branch, ok = text("branch"); !ok {
			fail("bad_branch", "%q is not a branch name", e.Branch)
		} else if err := kb.ValidateBranchName(e.Branch); e.Branch != "" && err != nil {
			fail("bad_branch", "%s", err)
		}
		var key string
		e.Remote, ok = text("remote")
		if e.Lifecycle == lifecycles[0] {
			switch {
			case !ok || e.Remote == "":
				fail("missing_field", "remote is required for an active entry")
			case !remotes.Allows(e.Remote):
				fail("remote_not_allowed", "the remote is not under any prefix of registry.remotes in the server's configuration")
			default:
				key, _ = RemoteKey(e.Remote)
				if first, dup := served[key]; dup {
					fail("duplicate_remote", "%q already serves that remote", first)
					findings[len(findings)-1].Other = first
				}
			}
		}
		declared, _ := p.fm.Get("grants")
		grants, isList := declared.([]string)
		if declared != nil && !isList {
			fail("bad_grant", "%q is not <role>:<r|rw>", fmt.Sprint(declared))
		}
		if len(grants) > 0 {
			e.DeclaredGrants = grants
		}
		var unknown []string
		for _, g := range grants {
			i := strings.LastIndex(g, ":")
			if i < 1 || (g[i+1:] != "r" && g[i+1:] != "rw") {
				fail("bad_grant", "%q is not <role>:<r|rw>", g)
				continue
			}
			role := g[:i]
			if existing != nil && !existing(role) {
				unknown = append(unknown, role)
				continue
			}
			e.Grants = append(e.Grants, Grant{Role: role, Access: g[i+1:]})
		}
		e.Parent, ok = text("parent")
		if bad {
			continue
		}
		if e.Parent != "" && (!ok || e.Parent == p.name || !names[e.Parent]) {
			report(SeverityWarning, "unknown_parent", "no entry %q", e.Parent)
			findings[len(findings)-1].Other = e.Parent
		}
		for _, role := range unknown {
			report(SeverityWarning, "unknown_role", "no role %q in auth.roles; the grant is not applied", role)
		}
		if key != "" {
			served[key] = p.name
		}
		entries = append(entries, e)
	}
	return entries, findings, nil
}
