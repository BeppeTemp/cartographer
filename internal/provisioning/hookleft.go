package provisioning

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/BeppeTemp/cartographer/internal/configurator"
	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
	"github.com/BeppeTemp/cartographer/internal/safewrite"
)

// hookleft.go (#2938) — entries of a hook of ours in the settings of a directory
// that no longer installs it. v0.33.0 did not recognise its own command under a
// base dir holding a blank or a quote, so moving a hook to a workspace removed
// the script and its lock entry and left the entry; no projection of that
// directory names the hook any more, so no pass of its own can find it. The
// evidence is what another projection still records. A user's entry is never
// lost: in any doubt the line stays, and `doctor` names it.

// HookRecord is an installed Claude Code or Codex hook as one projection of the
// lockfile records it.
type HookRecord struct {
	provider configurator.Provider
	base     string
	name     string
	dir      string             // slash path of the hook directory, relative to base
	spec     *contract.HookSpec // nil when its hook.json does not load
}

// LeftHookEntry is a registration that runs a script which is not there.
type LeftHookEntry struct {
	Provider configurator.Provider
	Name     string
	File     string // the settings file, absolute
	Command  string
	base     string
	rel      string
	lines    leftLines
}

// leftLine is what a registrar writes around one command.
type leftLine struct{ name, event, matcher string }

// leftLines maps a command line (commandKey) to the registrations we write it in.
type leftLines map[string][]leftLine

var hookFileProviders = []configurator.Provider{configurator.ProviderClaudeCode, configurator.ProviderCodex}

// HookRecords reads the hooks lockFile records, dir being its own directory.
// Take it before anything prunes a projection: its lock is the evidence.
func HookRecords(lockFile LockFile, dir string) []HookRecord {
	var out []HookRecord
	for _, p := range lockFile.Projections() {
		provider := configurator.Provider(p.Provider)
		if !slices.Contains(hookFileProviders, provider) {
			continue
		}
		lock := lockFile.ForProjection(p)
		base := LockBaseDir(lock, dir)
		seen := map[string]bool{}
		for _, mf := range lock.Managed {
			if mf.Kind != "hook" || seen[mf.Name] || !ValidArtifactName(mf.Name) {
				continue
			}
			hookDir := filepath.ToSlash(contract.DestDirScoped("hook", mf.Name, provider, lock.ScopeOf()))
			if hookDir == "" || !strings.HasPrefix(filepath.ToSlash(mf.Path), hookDir+"/") {
				continue
			}
			seen[mf.Name] = true
			r := HookRecord{provider: provider, base: base, name: mf.Name, dir: hookDir}
			if spec, err := loadHookSpec(filepath.Join(base, filepath.FromSlash(hookDir))); err == nil {
				r.spec = &spec
			}
			out = append(out, r)
		}
	}
	return out
}

// hostPath is the form two paths of this host are compared in.
func hostPath(s string) string {
	if hookHostWindows {
		return strings.ToLower(strings.ReplaceAll(s, `\`, "/"))
	}
	return s
}

// commandKey is the form two command lines are compared in: on Windows the
// program's separators and case do not count, the arguments always do.
func commandKey(command string) string {
	bin, _, _ := contract.SplitHookCommand(command)
	if rest, ok := strings.CutPrefix(command, bin); ok {
		return hostPath(bin) + rest
	}
	return command
}

// commandProgram is the program a command line runs, in slash form, with a
// leading home prefix expanded.
func commandProgram(command string) string {
	bin, _, _ := contract.SplitHookCommand(strings.TrimSpace(command))
	bin = contract.UnquoteHookToken(bin)
	if hookHostWindows {
		bin = strings.ReplaceAll(bin, `\`, "/")
	}
	return expandHomePrefix(bin)
}

// scriptGone reports that script, under base, does not exist. A link or
// anything else that is not a directory on the way down, or an error, says
// nothing: what is behind it may well be there.
func scriptGone(base, script string) bool {
	rel, err := filepath.Rel(base, script)
	if err != nil || !filepath.IsLocal(rel) {
		return false
	}
	parts := strings.Split(rel, string(filepath.Separator))
	at := base
	for i, part := range parts {
		at = filepath.Join(at, part)
		info, err := os.Lstat(at)
		if err != nil {
			return errors.Is(err, fs.ErrNotExist)
		}
		if i < len(parts)-1 && !info.IsDir() {
			return false
		}
	}
	return false
}

// scriptUnder returns the file command runs when it is under dirRel of base.
func scriptUnder(command, base, dirRel string) (string, bool) {
	program := commandProgram(command)
	dir := strings.TrimRight(filepath.ToSlash(base), "/") + "/" + dirRel + "/"
	if len(program) <= len(dir) || hostPath(program[:len(dir)]) != hostPath(dir) {
		return "", false
	}
	rest := filepath.FromSlash(program[len(dir):])
	if !filepath.IsLocal(rest) {
		return "", false
	}
	return filepath.Join(base, filepath.FromSlash(dirRel), rest), true
}

// add puts in lines what a registrar writes for the hook as installed under
// base, when the script it runs is not there.
func (r HookRecord) add(lines leftLines, base string) {
	if r.spec == nil {
		return
	}
	line := expectedHookCommand(r.provider, r.name, *r.spec, filepath.Join(base, filepath.FromSlash(r.dir)))
	script, ok := scriptUnder(line, base, r.dir)
	if !ok || !scriptGone(base, script) {
		return
	}
	event := r.spec.Event
	if r.provider == configurator.ProviderCodex {
		event = codexHookEvent(event)
	}
	lines[commandKey(line)] = append(lines[commandKey(line)], leftLine{name: r.name, event: event, matcher: r.spec.Matcher})
}

// owner says which of lines the group registered under event is: one entry,
// alone, with nothing but what a registrar writes.
func (lines leftLines) owner(event string, group map[string]interface{}) (name, command string, ok bool) {
	entries, _ := group["hooks"].([]interface{})
	if len(entries) != 1 {
		return "", "", false
	}
	entry, _ := entries[0].(map[string]interface{})
	command, _ = entry["command"].(string)
	if len(entry) != 2 || entry["type"] != "command" || command == "" {
		return "", "", false
	}
	matcher, hasMatcher := group["matcher"]
	keys := 1
	if hasMatcher {
		keys = 2
	}
	if len(group) != keys {
		return "", "", false
	}
	for _, l := range lines[commandKey(command)] {
		if l.event == event && (l.matcher == "" && !hasMatcher || l.matcher != "" && matcher == l.matcher) {
			return l.name, command, true
		}
	}
	return "", "", false
}

// strip removes from settings the groups that are lines of ours and returns
// them; an event, and the hooks key, emptied by that go too.
func (lines leftLines) strip(settings map[string]interface{}) (found []LeftHookEntry) {
	hooks, _ := settings["hooks"].(map[string]interface{})
	for event, raw := range hooks {
		groups, ok := raw.([]interface{})
		if !ok {
			continue
		}
		kept := make([]interface{}, 0, len(groups))
		for _, g := range groups {
			group, _ := g.(map[string]interface{})
			if name, command, ok := lines.owner(event, group); ok {
				found = append(found, LeftHookEntry{Name: name, Command: command})
				continue
			}
			kept = append(kept, g)
		}
		switch {
		case len(kept) == len(groups):
		case len(kept) == 0:
			delete(hooks, event)
		default:
			hooks[event] = kept
		}
	}
	if len(found) > 0 && len(hooks) == 0 {
		delete(settings, "hooks")
	}
	return found
}

// hookBases is dir and every directory the records and the lockfile project
// into, once each, and which hooks each one installs.
func hookBases(records []HookRecord, lockFile LockFile, dir string) (bases []string, installed func(p configurator.Provider, base, name string) bool) {
	all := []string{dir}
	has := map[string]bool{}
	key := func(p configurator.Provider, base, name string) string {
		return string(p) + "\x00" + hostPath(filepath.Clean(base)) + "\x00" + name
	}
	for _, r := range records {
		all = append(all, r.base)
	}
	for _, p := range lockFile.Projections() {
		lock := lockFile.ForProjection(p)
		base := LockBaseDir(lock, dir)
		all = append(all, base)
		for _, mf := range lock.Managed {
			if mf.Kind == "hook" {
				has[key(configurator.Provider(p.Provider), base, mf.Name)] = true
			}
		}
	}
	done := map[string]bool{}
	for _, base := range all {
		if k := hostPath(filepath.Clean(base)); !done[k] {
			done[k] = true
			bases = append(bases, base)
		}
	}
	return bases, func(p configurator.Provider, base, name string) bool { return has[key(p, base, name)] }
}

func hookSettingsRels(p configurator.Provider) []string {
	if p == configurator.ProviderClaudeCode {
		return claudeSettingsFiles
	}
	return []string{".codex/hooks.json"}
}

// LeftHookEntries finds the entries v0.33.0 left of a hook records knows, in
// the directories that no longer install it. An entry is ours only when all of
// it is what we write for that hook under this directory's hooks folder, the
// script is gone, and the directory's path holds a blank or a quote (elsewhere
// that version removed its own entries). provider "" means every one.
func LeftHookEntries(records []HookRecord, lockFile LockFile, dir, provider string) []LeftHookEntry {
	var out []LeftHookEntry
	bases, installed := hookBases(records, lockFile, dir)
	for _, base := range bases {
		if !strings.ContainsAny(base, " \t\r\n'\"`") {
			continue
		}
		for _, p := range hookFileProviders {
			if provider != "" && provider != string(p) {
				continue
			}
			lines := leftLines{}
			for _, r := range records {
				if r.provider == p && !installed(p, base, r.name) {
					r.add(lines, base)
				}
			}
			if len(lines) == 0 {
				continue
			}
			for _, rel := range hookSettingsRels(p) {
				// A file git tracks in a repository is not edited for it, nor
				// one git cannot answer for.
				if base != dir || rel == ClaudeLocalSettings {
					if tracked, err := gitTracksFile(base, rel); err != nil || tracked {
						continue
					}
				}
				path := filepath.Join(base, filepath.FromSlash(rel))
				if !fileExists(path) {
					continue
				}
				settings, err := loadJSONObject(path)
				if err != nil {
					continue // reported by the registration checks
				}
				for _, e := range lines.strip(settings) {
					e.Provider, e.File, e.base, e.rel, e.lines = p, path, base, rel, lines
					out = append(out, e)
				}
			}
		}
	}
	return out
}

// RemoveLeftHookEntries removes what LeftHookEntries finds and returns it. A
// settings file goes with it only when it is left empty and the ledger says we
// created it.
func RemoveLeftHookEntries(records []HookRecord, lockFile LockFile, dir, provider string) ([]LeftHookEntry, error) {
	var removed []LeftHookEntry
	var failed []error
	found := LeftHookEntries(records, lockFile, dir, provider)
	done := map[string]bool{}
	for _, e := range found {
		if done[e.File] {
			continue
		}
		done[e.File] = true
		if err := removeLeftFrom(e); err != nil {
			failed = append(failed, err)
			continue
		}
		for _, other := range found {
			if other.File == e.File {
				removed = append(removed, other)
			}
		}
	}
	return removed, errors.Join(failed...)
}

// removeLeftFrom rewrites the settings file of e without its lines.
func removeLeftFrom(e LeftHookEntry) error {
	return configurator.GuardedEdit(e.File, func() error { return stripLeftFrom(e) })
}

func stripLeftFrom(e LeftHookEntry) error {
	settings, layout, err := loadOrderedJSONObject(e.File)
	if err != nil {
		return err
	}
	stripped := e.lines.strip(settings)
	if len(stripped) == 0 {
		return nil
	}
	if len(settings) == 0 && configurator.WasCreated(e.base, e.rel) {
		if err := safewrite.RemoveIfUnchanged(e.base, e.File, layout.base); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return configurator.ForgetCreated(e.base, e.rel)
	}
	if err := saveOrderedJSONObject(e.base, e.File, settings, layout); err != nil {
		return err
	}
	for _, s := range stripped {
		if err := configurator.DropOwner(e.base, e.rel, s.Name); err != nil {
			return err
		}
	}
	return nil
}

// MissingHookScripts finds the entries, whoever wrote them, that run a file
// which is not there under a hooks folder of a projected directory, for a hook
// that directory does not install and LeftHookEntries does not take. `doctor`
// reports them; nothing removes them.
func MissingHookScripts(lockFile LockFile, dir string) []LeftHookEntry {
	records := HookRecords(lockFile, dir)
	ours := map[string]bool{}
	for _, e := range LeftHookEntries(records, lockFile, dir, "") {
		ours[e.File+"\x00"+e.Command] = true
	}
	var out []LeftHookEntry
	bases, installed := hookBases(records, lockFile, dir)
	for _, base := range bases {
		for _, p := range hookFileProviders {
			hooksRel := ".codex/hooks"
			if p == configurator.ProviderClaudeCode {
				hooksRel = strings.TrimSuffix(claudeHooksPrefix, "/")
			}
			for _, rel := range hookSettingsRels(p) {
				path := filepath.Join(base, filepath.FromSlash(rel))
				if !fileExists(path) {
					continue
				}
				settings, err := loadJSONObject(path)
				if err != nil {
					continue
				}
				commands := ownedHookCommands(settings, "")
				slices.Sort(commands)
				for _, command := range slices.Compact(commands) {
					script, ok := scriptUnder(command, base, hooksRel)
					if !ok || ours[path+"\x00"+command] || !scriptGone(base, script) {
						continue
					}
					inHooks, _ := filepath.Rel(filepath.Join(base, filepath.FromSlash(hooksRel)), script)
					name, _, _ := strings.Cut(filepath.ToSlash(inHooks), "/")
					if !installed(p, base, name) {
						out = append(out, LeftHookEntry{Provider: p, Name: name, File: path, Command: command})
					}
				}
			}
		}
	}
	return out
}
