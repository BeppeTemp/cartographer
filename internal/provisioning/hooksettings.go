// hooksettings.go (D57) — registration/removal of the Claude Code entries in
// <baseDir>/.claude/settings.json for the hooks materialized by Apply/PruneManaged.
// Before D57 Apply stopped at materializing the hook's files
// (.claude/hooks/<name>/) and left the user to paste the settings.json entry by
// hand (D48); here the hook becomes effective on its own,
// idempotently (no duplicates on re-apply) and prunably (the entry disappears
// when the hook is removed). See D57, docs/sync.md
// §Agents and hooks.

package provisioning

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/BeppeTemp/cartographer/internal/blocktext"
	"github.com/BeppeTemp/cartographer/internal/configurator"
	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
	"github.com/BeppeTemp/cartographer/internal/safewrite"
)

// registerHookSettings reads the hook.json just materialized in fullDestDir and
// updates <baseDir>/.claude/settings.json (creating it if absent) with its entry
// in hooks.<Event>[] (D57). Best-effort on hook.json's content: a missing,
// unparseable file, or one lacking the required fields (event/command), does not
// fail Apply — registration is skipped and the reason is returned as a warning
// (D284); the hook stays materialized on disk anyway. An event outside the
// vocabulary is registered as declared, with a warning. This is the claude provider's registrar: hookMechanisms dispatches
// each provider to its own (codex, opencode and antigravity have theirs), so no
// provider parameter is needed here.
//
// settingsRel is the settings file, relative to baseDir: "" for
// .claude/settings.json, ClaudeLocalSettings for a derived workspace binding
// (#1198), which never edits a tracked file. Either is rewritten keeping its
// key order and final newline.
func registerHookSettings(baseDir, settingsRel, hookName, fullDestDir string) (string, bool, error) {
	return registerHookSettingsOwned(baseDir, settingsRel, hookName, fullDestDir, false)
}

// registerHookSettingsOwned is registerHookSettings; strict replaces only the
// entries hookStrictOwner takes for ours (repairHookRegistrations).
func registerHookSettingsOwned(baseDir, settingsRel, hookName, fullDestDir string, strict bool) (string, bool, error) {
	path := claudeSettingsPath(baseDir)
	if settingsRel != "" {
		path = filepath.Join(baseDir, filepath.FromSlash(settingsRel))
	}
	return guarded(path, func() (string, bool, error) {
		return registerHookSettingsOwnedOnce(baseDir, settingsRel, hookName, fullDestDir, strict)
	})
}

func registerHookSettingsOwnedOnce(baseDir, settingsRel, hookName, fullDestDir string, strict bool) (string, bool, error) {
	spec, err := loadHookSpec(fullDestDir)
	if err != nil {
		return hookSpecWarning(hookName, configurator.ProviderClaudeCode, err), false, nil
	}
	warning, skip := hookEventWarning(hookName, configurator.ProviderClaudeCode, spec.Event)
	if skip {
		return warning, false, nil
	}

	command := expectedHookCommand(configurator.ProviderClaudeCode, hookName, spec, fullDestDir)

	settingsPath := claudeSettingsPath(baseDir)
	if settingsRel != "" {
		settingsPath = filepath.Join(baseDir, filepath.FromSlash(settingsRel))
	}
	_, statErr := os.Lstat(settingsPath)
	createdFile := errors.Is(statErr, os.ErrNotExist)
	settings, layout, err := loadOrderedJSONObject(settingsPath)
	if err != nil {
		return "", false, err
	}
	rel, relErr := filepath.Rel(baseDir, settingsPath)
	if !createdFile && relErr == nil {
		// Stale provenance ends here (configurator.ReconcileCreated). An owner is
		// present when the file holds an entry stripHookEntries would remove for
		// it, not when its name merely appears somewhere in the file.
		raw, _ := json.Marshal(settings)
		if err := configurator.ReconcileCreated(baseDir, rel, func(o string) bool {
			var probe map[string]interface{}
			return json.Unmarshal(raw, &probe) == nil && stripHookEntriesIn(probe, hookOwnershipMarker(o), baseDir)
		}); err != nil {
			return "", false, err
		}
	}
	marker := hookOwnershipMarker(hookName)
	owns := func(c string) bool { return commandOwnedIn(c, marker, baseDir) }
	if strict {
		owns = hookStrictOwner(baseDir, marker, command)
	}
	upsertHookEntryOwned(settings, owns, spec.Event, spec.Matcher, command)
	err = saveOrderedJSONObject(baseDir, settingsPath, settings, layout)
	if err == nil && relErr == nil {
		err = configurator.NoteOwner(baseDir, rel, hookName, createdFile)
	}
	return warning, err == nil, err
}

// removeHookEntries strips every hooks entry owned by hookName
// (§hookOwnershipMarker) from the settings files rels names, relative to
// baseDir, or from both (claudeSettingsFiles) for a caller that does not know
// which one holds it (`disconnect`, an orphan prune). No-op — including no write
// to disk — for a file that doesn't exist or never names the hook (checked on
// the raw bytes, before any parse): safe whether or not registration ever
// succeeded for this hook.
func removeHookEntries(baseDir, hookName string, rels ...string) error {
	marker := hookOwnershipMarker(hookName)
	return removeHookEntriesOwned(baseDir, hookName, func(c string) bool { return commandOwnedIn(c, marker, baseDir) }, rels...)
}

// removeHookEntriesOwned is removeHookEntries with the ownership rule to apply.
func removeHookEntriesOwned(baseDir, hookName string, owns func(string) bool, rels ...string) error {
	if len(rels) == 0 {
		// settings.json always; settings.local.json only when git does not
		// track it, the only one Cartographer ever writes (D1198).
		rels = claudeSettingsFiles[:1]
		if tracked, err := gitTracksFile(baseDir, ClaudeLocalSettings); err == nil && !tracked {
			rels = claudeSettingsFiles
		}
	}
	for _, rel := range rels {
		err := configurator.GuardedEdit(filepath.Join(baseDir, filepath.FromSlash(rel)), func() error {
			return removeHookEntriesIn(baseDir, hookName, owns, rel)
		})
		if err != nil {
			return err
		}
	}
	return nil
}

func removeHookEntriesIn(baseDir, hookName string, owns func(string) bool, rels ...string) error {
	for _, rel := range rels {
		settingsPath := filepath.Join(baseDir, filepath.FromSlash(rel))
		data, err := os.ReadFile(settingsPath)
		if errors.Is(err, os.ErrNotExist) {
			// A refused earlier pass may have removed the file and failed on
			// its ledger record: the retry finishes that (#2237).
			if err := configurator.ForgetCreated(baseDir, rel); err != nil {
				return err
			}
			continue
		}
		if err != nil {
			return fmt.Errorf("provisioning: read %s: %w", settingsPath, err)
		}
		// Every command the marker owns names the hook; JSON may escape its
		// separators, never its name.
		if !strings.Contains(string(data), hookName) {
			// Entry already gone (a refused pass stripped it before its
			// ledger write failed): the record goes too (#2237).
			if err := configurator.DropOwner(baseDir, rel, hookName); err != nil {
				return err
			}
			continue
		}
		settings, layout, err := loadOrderedJSONObject(settingsPath)
		if err != nil {
			return err
		}
		if !stripHookEntriesFunc(settings, owns) {
			if err := configurator.DropOwner(baseDir, rel, hookName); err != nil {
				return err
			}
			continue
		}
		// A file Cartographer created and left as `{}` goes rather than staying
		// behind after a disconnect (#1269); any other key, or a file that existed
		// before us (it is not in the created ledger), keeps it.
		if len(settings) == 0 && configurator.WasCreated(baseDir, rel) {
			if err := safewrite.RemoveIfUnchanged(baseDir, settingsPath, layout.base); err != nil && !errors.Is(err, os.ErrNotExist) {
				return fmt.Errorf("provisioning: remove %s: %w", settingsPath, err)
			}
			if err := configurator.ForgetCreated(baseDir, rel); err != nil {
				return err
			}
			continue
		}
		if err := saveOrderedJSONObject(baseDir, settingsPath, settings, layout); err != nil {
			return err
		}
		if err := configurator.DropOwner(baseDir, rel, hookName); err != nil {
			return err
		}
	}
	return nil
}

// adoptCreatedSettings puts a Claude Code settings file back in the created
// ledger when an earlier version lost it there (#2919): under a home with a
// blank or a quote it did not recognise its own entries, so it dropped the file
// as somebody else's and `disconnect` would leave `{}`. All of these must hold,
// or the file stays the user's: Cartographer created the directory it is in, it
// holds nothing but entries of hooks managed (the lockfile) records, and one of
// them is there twice (the trace of that version). It runs before anything
// removes the duplicates.
func adoptCreatedSettings(baseDir string, managed []ManagedFile) error {
	names := map[string]bool{}
	for _, mf := range managed {
		if mf.Kind == "hook" && strings.HasPrefix(filepath.ToSlash(mf.Path), claudeHooksPrefix) {
			names[mf.Name] = true
		}
	}
	if len(names) == 0 {
		return nil
	}
	for _, rel := range claudeSettingsFiles {
		if configurator.WasCreated(baseDir, rel) || !configurator.WasDirCreated(baseDir, path.Dir(rel)) {
			continue
		}
		settings, err := loadJSONObject(filepath.Join(baseDir, filepath.FromSlash(rel)))
		if err != nil {
			continue
		}
		if _, ok := settings["hooks"]; !ok || len(settings) != 1 {
			continue
		}
		commands := ownedHookCommands(settings, "")
		seen := map[string]int{}
		ours, duplicated := 0, false
		for name := range names {
			owns := hookStrictOwner(baseDir, hookOwnershipMarker(name), "")
			for _, command := range commands {
				if owns(command) {
					ours++
					seen[name]++
					duplicated = duplicated || seen[name] > 1
				}
			}
		}
		if !duplicated || ours != len(commands) {
			continue
		}
		for name := range seen {
			if err := configurator.NoteOwner(baseDir, rel, name, true); err != nil {
				return err
			}
		}
	}
	return nil
}

// hookStrictOwner is the ownership rule of a pass that rewrites a registration
// nothing else changed: a command is the hook's only when it is exactly expected
// (when known), when it ends in Cartographer's own comment, or when the program
// it runs is a file of the hook's directory in this projection. A wrapper, a
// `cd` elsewhere or a variable we cannot expand makes it the user's.
func hookStrictOwner(baseDir, marker, expected string) func(command string) bool {
	base := strings.TrimRight(filepath.ToSlash(baseDir), "/")
	return func(command string) bool {
		if expected != "" && command == expected {
			return true
		}
		if strings.HasSuffix(command, "# cartographer-hook: "+marker) {
			return true
		}
		// v0.1-v0.12 wrote the path unquoted, also under a home with a blank.
		slash, literal := command, base+"/"+marker
		if hookHostWindows {
			slash = strings.ReplaceAll(command, `\`, "/")
			if len(slash) >= len(literal) && strings.EqualFold(slash[:len(literal)], literal) {
				return true
			}
		}
		if strings.HasPrefix(slash, literal) {
			return true
		}
		bin, _, _ := contract.SplitHookCommand(strings.TrimSpace(command))
		bin = contract.UnquoteHookToken(bin)
		if hookHostWindows {
			bin = strings.ReplaceAll(bin, `\`, "/")
		}
		prefix, _, ok := strings.Cut(bin, "/"+marker)
		if !ok {
			return false
		}
		dir := expandHomePrefix(prefix)
		return dir == base || hookHostWindows && strings.EqualFold(dir, base)
	}
}

// expectedHookCommand is the command the claude or codex registrar writes for
// spec, the hook materialized in hookDir.
func expectedHookCommand(provider configurator.Provider, hookName string, spec contract.HookSpec, hookDir string) string {
	command := resolveHookCommand(spec.Command, hookDir)
	marker := codexHookOwnershipMarker(hookName)
	if provider == configurator.ProviderClaudeCode {
		// Claude Code on Windows runs hooks through Git Bash (D267).
		command = posixShellHookCommand(command, hookHostWindows)
		marker = hookOwnershipMarker(hookName)
	}
	// The D57 ownership criterion is the marker's presence in the command. A
	// command that doesn't reference the hook's dir (e.g. a "jq ..." one-liner,
	// resolved via PATH) would never contain it: without the marker the entry
	// would be neither idempotent nor prunable. Append it as an inert trailing
	// shell comment.
	if !commandOwnedBy(command, marker) {
		command += " # cartographer-hook: " + marker
	}
	return command
}

// countOwnedIn counts the entries in settings["hooks"] that belong to the hook
// marker names in the projection at baseDir: the ones a register replaces.
func countOwnedIn(settings map[string]interface{}, marker, baseDir string) int {
	n := 0
	for _, command := range ownedHookCommands(settings, "") {
		if commandOwnedIn(command, marker, baseDir) {
			n++
		}
	}
	return n
}

// ClaudeLocalSettings is the settings file Claude Code reads beside
// .claude/settings.json and that a repository does not version: a derived
// workspace binding registers its hooks there (#1198), as it writes its
// instructions to CLAUDE.local.md.
const ClaudeLocalSettings = ".claude/settings.local.json"

// claudeSettingsFiles are the files, relative to a base dir, a Claude Code hook
// registration can be in.
var claudeSettingsFiles = []string{".claude/settings.json", ClaudeLocalSettings}

// claudeSettingsPath returns the path to Claude Code's settings.json under baseDir.
func claudeSettingsPath(baseDir string) string {
	return filepath.Join(baseDir, ".claude", "settings.json")
}

// loadClaudeSettings decodes every Claude Code settings file under baseDir that
// exists, settings.json first: what the registration readers inspect, since a
// hook may be registered in either.
func loadClaudeSettings(baseDir string) ([]map[string]interface{}, error) {
	var out []map[string]interface{}
	for _, rel := range claudeSettingsFiles {
		path := filepath.Join(baseDir, filepath.FromSlash(rel))
		if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
			continue
		}
		settings, err := loadJSONObject(path)
		if err != nil {
			return nil, err
		}
		out = append(out, settings)
	}
	return out, nil
}

// claudeHookToMove reports whether a derived projection must rewrite the
// installed Claude Code hook at destRel (relative to baseDir) to move its
// registration (#1198): it is not registered in strip[0], and not in a tracked
// settings.json either (strip has one file), which would make it fire twice. A
// hook the registrar skips on purpose (no usable hook.json, an event Claude Code
// never fires) never needs one.
func claudeHookToMove(baseDir, destRel, hookName string, strip []string) bool {
	spec, err := loadHookSpec(filepath.Join(baseDir, destRel))
	if err != nil {
		return false
	}
	if _, skip := hookEventWarning(hookName, configurator.ProviderClaudeCode, spec.Event); skip {
		return false
	}
	if claudeHookRegisteredIn(baseDir, strip[0], hookName) {
		return false
	}
	return len(strip) > 1 || !claudeHookRegisteredIn(baseDir, claudeSettingsFiles[0], hookName)
}

// claudeHookRegisteredIn reports whether the settings file rel (relative to
// baseDir) holds an entry owned by hookName. An unreadable file counts as
// holding one: nothing is then written beside it.
func claudeHookRegisteredIn(baseDir, rel, hookName string) bool {
	settings, err := loadJSONObject(filepath.Join(baseDir, filepath.FromSlash(rel)))
	return err != nil || countOwnedIn(settings, hookOwnershipMarker(hookName), baseDir) > 0
}

// ClaudeSettingsHookEntries counts the hook entries Cartographer wrote in
// <baseDir>/.claude/settings.json (owned by one of hookNames, or carrying
// `# cartographer-hook:`), for `doctor` (#1198). A missing file counts zero.
func ClaudeSettingsHookEntries(baseDir string, hookNames []string) (int, error) {
	settings, err := loadJSONObject(claudeSettingsPath(baseDir))
	if err != nil {
		return 0, err
	}
	n := 0
	for _, command := range ownedHookCommands(settings, "") {
		owned := strings.Contains(command, "# cartographer-hook:")
		for _, name := range hookNames {
			owned = owned || commandOwnedIn(command, hookOwnershipMarker(name), baseDir)
		}
		if owned {
			n++
		}
	}
	return n, nil
}

// A hook.json that cannot be read or parsed (loadHookSpec, hookspec.go) is never a
// fatal condition for Apply: the registrars turn the reason into a warning.

// resolveHookCommand resolves the leading token of command (the executable) against
// hookDirAbs when it is a relative path (e.g. "./notify.sh", "scripts\run.sh" —
// anything containing a separator), leaving absolute paths, $VAR-style references
// (e.g. "$HOME/...") and bare command names (e.g. "jq", resolved via PATH like in any
// shell) untouched. Any trailing arguments are passed through verbatim. hookDirAbs is
// the absolute materialized hook directory (<baseDir>/.claude/hooks/<nome>) — Claude
// Code runs hook commands as a shell command line, not necessarily from that
// directory, so a relative path in hook.json only makes sense resolved against it.
//
// Two things it must get right, both learned from Windows and both true everywhere:
//
//   - the resolved path can contain a space (C:\Users\Nome Cognome\.claude\hooks\…),
//     so the leading token is not "everything before the first space": it is quoted
//     on the way out and un-quoted on the way in, which also makes the function
//     idempotent — registerHookSettings runs on every connect/sync, and quoting an
//     already-quoted command would corrupt it;
//   - "relative" means "contains a separator", either separator: a command declared
//     as "scripts\run.sh" is as relative as "scripts/run.sh", and absoluteness is
//     judged with contract.IsAbsCommandPath (contract/mcpspec.go) rather than filepath.IsAbs, which
//     calls a Windows path relative when it runs on unix.
//
// The quotes do not disturb the ownership marker: commandOwnedBy matches a substring
// of the slash form of the whole command, and the marker sits in the middle of the
// path, so registration stays idempotent and stripHookEntries keeps finding what to
// prune.
//
// One case has no answer here and belongs to whoever writes hook.json: an *absolute*
// command whose own path contains a space must arrive already quoted. Unquoted,
// `C:\Program Files\x.exe --flag` is indistinguishable from the command `C:\Program`
// with arguments — both are a plausible reading of the same bytes — so it is left as
// declared rather than guessed at. A *relative* command has no such problem: the
// space comes from the hook directory, which this function knows.
//
// Idempotence has one hole, and it is unreachable rather than fixed: a hook dir that
// is rooted but carries no volume (`\hooks\notify`, which only Windows can produce)
// is not absolute to filepath.IsAbs or to contract.IsAbsCommandPath, so a second pass joins it
// again. A real base dir is derived from the home directory and always carries a
// drive. Widening the absoluteness test to "starts with a separator" would fix it and
// would also silently stop resolving a `\scripts\run.sh` declared in hook.json —
// a semantic change this is not the place to make.
func resolveHookCommand(command, hookDirAbs string) string {
	bin, rest, hasRest := contract.SplitHookCommand(strings.TrimSpace(command))
	bin = contract.UnquoteHookToken(bin)
	if !contract.IsAbsCommandPath(bin) && !strings.HasPrefix(bin, "$") && strings.ContainsAny(bin, `/\`) {
		bin = filepath.Join(hookDirAbs, bin)
	}
	bin = quoteHookBin(bin, hookHostWindows)
	if hasRest {
		return bin + " " + rest
	}
	return bin
}

// quoteHookBin quotes the executable token of a hook command. On a POSIX host
// the token is single-quoted (an apostrophe becomes '\”) whenever it holds a
// shell-syntax character (whitespace, quotes, `$`, backtick, `&`, `;`, `|`, redirections, brackets, globs, `#`, a leading `~`): inside double quotes `$`, a
// backtick and `\` still expand, and an unquoted `&` or apostrophe breaks the
// line. A `$VAR`-led token is the shell's to expand and is only double-quoted
// when it holds a space. On Windows the host's shells take double quotes, and
// only a space asks for them. UnquoteHookToken undoes both forms, so
// resolving twice gives the same string.
func quoteHookBin(bin string, windows bool) string {
	if windows || strings.HasPrefix(bin, "$") {
		if strings.ContainsAny(bin, " \t") {
			return `"` + bin + `"`
		}
		return bin
	}
	// Quote only what the shell would read as syntax; a non-ASCII letter or an
	// inner `~` stays bare, as registered before this rule (no churn).
	if strings.HasPrefix(bin, "~") || strings.ContainsAny(bin, " \t\r\n'\"`$&;|<>(){}[]*?!#^") {
		return `'` + strings.ReplaceAll(bin, `'`, `'\''`) + `'`
	}
	return bin
}

const claudeHooksPrefix = ".claude/hooks/"

// hookOwnershipMarker is the substring that marks a settings.json hook entry's
// command as owned by hookName: any command containing this path fragment was
// written by Cartographer for this hook (D57) and can be safely replaced/removed on
// re-apply/prune without touching hooks the user (or a differently-named
// Cartographer-managed hook) added by hand.
func hookOwnershipMarker(hookName string) string {
	return claudeHooksPrefix + hookName + "/"
}

// commandOwnedBy reports whether a settings.json command belongs to the hook
// the marker names. The marker is a slash path, while a resolved command
// carries the host's separators: on Windows the very hook Cartographer just
// materialized reads as ...\.claude\hooks\notify\notify.sh (for Codex and
// Antigravity, and for every Claude Code entry written before D267), so
// comparing the two verbatim makes every entry look like somebody else's —
// registration stops being idempotent, prune stops finding what to remove, and
// the pre-D267 entry would sit beside its slash rewrite instead of being
// replaced by it. This is filepath.ToSlash spelled out behind hookHostWindows,
// so a unix test can pin the Windows reading.
func commandOwnedBy(command, marker string) bool {
	if hookHostWindows {
		command = strings.ReplaceAll(command, `\`, "/")
	}
	return strings.Contains(command, marker)
}

// commandOwnedIn is commandOwnedBy that also asks where the marker's path is:
// a command whose path to the marker is absolute names the hook directory of
// some projection, and it is this one's only when the text before the marker is
// baseDir and begins a path token (start of the command, a blank or a quote). A
// base directory may hold blanks and quotes itself, so every such boundary is
// tried, not only the nearest one (#2905). A leading `$HOME`, `${HOME}` or `~`
// counts for the home directory it expands to and any other variable for
// nothing. A command with no path before the marker (the trailing
// `# cartographer-hook:` comment) is this projection's by construction, and
// baseDir "" asks for no check. A user's own hook that happens to share the
// hook's name in another directory is therefore never touched.
func commandOwnedIn(command, marker, baseDir string) bool {
	if hookHostWindows {
		command = strings.ReplaceAll(command, `\`, "/")
	} else {
		// quoteHookBin's spelling of an apostrophe inside single quotes.
		command = strings.ReplaceAll(command, `'\''`, `'`)
	}
	if baseDir == "" {
		return strings.Contains(command, marker)
	}
	base := strings.TrimRight(filepath.ToSlash(baseDir), "/")
	for from := 0; ; {
		i := strings.Index(command[from:], marker)
		if i < 0 {
			return false
		}
		i += from
		// No spelling of the base is longer than its expansion plus "${HOME}": going
		// further back would make a long command cost its square.
		end := len(strings.TrimRight(command[:i], "/"))
		for start := i; start >= 0 && end-start <= len(base)+len("${HOME}"); start-- {
			if start > 0 && !strings.ContainsRune(" \t\r\n'\"`", rune(command[start-1])) {
				continue
			}
			prefix := strings.TrimRight(command[start:i], "/")
			if prefix == "" {
				return true
			}
			dir := expandHomePrefix(prefix)
			if dir == base || hookHostWindows && strings.EqualFold(dir, base) {
				return true
			}
		}
		from = i + len(marker)
	}
}

// expandHomePrefix expands a leading `~`, `$HOME` or `${HOME}` of a command's
// path to the user's home directory, in slash form; any other prefix is returned
// as written, so it never equals a base directory.
func expandHomePrefix(prefix string) string {
	for _, h := range []string{"${HOME}", "$HOME", "~"} {
		if rest, ok := strings.CutPrefix(prefix, h); ok && (rest == "" || rest[0] == '/') {
			home, err := os.UserHomeDir()
			if err != nil {
				return prefix
			}
			return strings.TrimRight(filepath.ToSlash(home), "/") + rest
		}
	}
	return prefix
}

// upsertHookEntry inserts an entry (matcher + command, type "command") into
// settings["hooks"][event], after first stripping any existing entry whose command
// carries marker — idempotent: re-applying the same hook N times yields exactly one
// entry. Shared by Claude Code's settings.json and Codex's hooks.json, which use
// the same shape; each passes its own provider's ownership marker.
func upsertHookEntry(settings map[string]interface{}, marker, baseDir, event, matcher, command string) {
	upsertHookEntryOwned(settings, func(c string) bool { return commandOwnedIn(c, marker, baseDir) }, event, matcher, command)
}

// upsertHookEntryOwned is upsertHookEntry with the ownership rule to apply.
// The one entry of ours that is already as wanted is left where it stands:
// appending it again would move the hook a sync registers every time (the
// bootstrap) behind the ones it leaves alone, and every other sync would rewrite
// the file (#3041).
func upsertHookEntryOwned(settings map[string]interface{}, owns func(string) bool, event, matcher, command string) {
	if hookEntryCurrent(settings, owns, event, matcher, command) {
		return
	}
	stripHookEntriesFunc(settings, owns)

	hooksMap, _ := settings["hooks"].(map[string]interface{})
	if hooksMap == nil {
		hooksMap = map[string]interface{}{}
	}

	groups, _ := hooksMap[event].([]interface{})

	entry := map[string]interface{}{
		"hooks": []interface{}{
			map[string]interface{}{"type": "command", "command": command},
		},
	}
	if matcher != "" {
		entry["matcher"] = matcher
	}

	hooksMap[event] = append(groups, entry)
	settings["hooks"] = hooksMap
}

// hookEntryCurrent reports whether settings holds exactly one entry owns takes,
// under event and matcher, running command.
func hookEntryCurrent(settings map[string]interface{}, owns func(string) bool, event, matcher, command string) bool {
	hooksMap, _ := settings["hooks"].(map[string]interface{})
	owned, current := 0, false
	for name, groupsRaw := range hooksMap {
		groups, _ := groupsRaw.([]interface{})
		for _, groupRaw := range groups {
			group, _ := groupRaw.(map[string]interface{})
			entries, _ := group["hooks"].([]interface{})
			for _, entryRaw := range entries {
				entry, _ := entryRaw.(map[string]interface{})
				cmd, _ := entry["command"].(string)
				if entry == nil || !owns(cmd) {
					continue
				}
				owned++
				m, _ := group["matcher"].(string)
				current = name == event && m == matcher && cmd == command && entry["type"] == "command"
			}
		}
	}
	return owned == 1 && current
}

// stripHookEntries removes, from settings["hooks"], every hook entry whose command
// contains marker (a provider's ownership marker for one hook): dropped from its
// hooks[] list, the enclosing group entry dropped if that leaves it empty, the event
// key dropped if that empties the event's group list, and the "hooks" key itself
// dropped if that empties it. Returns whether anything changed. Anything that isn't
// ours — user-added hooks, hooks owned by a differently-named Cartographer hook,
// entries with an unexpected shape — is left untouched verbatim.
func stripHookEntries(settings map[string]interface{}, marker string) bool {
	return stripHookEntriesIn(settings, marker, "")
}

// stripHookEntriesIn is stripHookEntries limited to the entries commandOwnedIn
// says belong to the projection at baseDir ("" for every one).
func stripHookEntriesIn(settings map[string]interface{}, marker, baseDir string) bool {
	return stripHookEntriesFunc(settings, func(c string) bool { return commandOwnedIn(c, marker, baseDir) })
}

// stripHookEntriesFunc removes every entry whose command owns takes.
func stripHookEntriesFunc(settings map[string]interface{}, owns func(string) bool) bool {
	hooksMap, ok := settings["hooks"].(map[string]interface{})
	if !ok {
		return false
	}

	changed := false

	for event, groupsRaw := range hooksMap {
		groups, ok := groupsRaw.([]interface{})
		if !ok {
			continue
		}
		newGroups := make([]interface{}, 0, len(groups))
		for _, groupRaw := range groups {
			group, ok := groupRaw.(map[string]interface{})
			if !ok {
				newGroups = append(newGroups, groupRaw)
				continue
			}
			entries, ok := group["hooks"].([]interface{})
			if !ok {
				// Group without a hooks list (unexpected shape, not ours): don't touch it.
				newGroups = append(newGroups, groupRaw)
				continue
			}
			newEntries := make([]interface{}, 0, len(entries))
			for _, entryRaw := range entries {
				entry, ok := entryRaw.(map[string]interface{})
				if !ok {
					newEntries = append(newEntries, entryRaw)
					continue
				}
				cmd, _ := entry["command"].(string)
				if owns(cmd) {
					changed = true
					continue
				}
				newEntries = append(newEntries, entryRaw)
			}
			if len(newEntries) == 0 {
				// The group held only our entries: drop it entirely, don't
				// leave a residual {"matcher": ..., "hooks": []}.
				changed = true
				continue
			}
			if len(newEntries) != len(entries) {
				group["hooks"] = newEntries
			}
			newGroups = append(newGroups, group)
		}
		if len(newGroups) == 0 {
			delete(hooksMap, event)
			changed = true
		} else if len(newGroups) != len(groups) {
			hooksMap[event] = newGroups
		}
	}

	if len(hooksMap) == 0 {
		delete(settings, "hooks")
	}
	return changed
}

// --- Codex (D230, formerly D58) ---
//
// Codex CLI has a stable hooks engine (since v0.124.0) whose event names largely
// mirror Claude Code's. It reads hooks from two representations per layer:
// ~/.codex/hooks.json, whose shape is Claude Code's settings.json hooks, and
// inline [[hooks.<Event>]] tables in config.toml
// (https://learn.chatgpt.com/docs/hooks). A layer holding both is merged, with a
// warning at every start.
//
// Cartographer registers in hooks.json (D230): it is the file other
// integrations converge on and it holds nothing but hooks, while config.toml is
// also rewritten by Codex itself. Registration patches the JSON object by the
// hook's ownership marker, exactly as for Claude's settings.json. The D58
// config.toml blocks (codexHookMarkers) are read only to migrate them out.

// codexHookEventNames maps Claude Code hook event names (as authored in a KB's
// hook.json) to Codex's own event names, for the rare case they diverge.
// Today the common events used in practice (SessionStart, PreToolUse,
// PostToolUse, UserPromptSubmit, Stop, SubagentStop, PreCompact) are named
// identically in both engines, so this map is empty — kept as an explicit seam
// for the day a KB uses an event whose Codex name differs from Claude's.
var codexHookEventNames = map[string]string{}

// codexHookEvent translates a Claude Code hook.json event name to its Codex
// equivalent via codexHookEventNames, passing it through unchanged if absent.
func codexHookEvent(claudeEvent string) string {
	if mapped, ok := codexHookEventNames[claudeEvent]; ok {
		return mapped
	}
	return claudeEvent
}

// codexConfigTOMLPath returns the path to Codex's config.toml under baseDir.
func codexConfigTOMLPath(baseDir string) string {
	return filepath.Join(baseDir, ".codex", "config.toml")
}

// codexHookMarkers returns the begin/end comment markers that delimit
// hookName's own managed block in config.toml — distinct per hook name, so
// registering/removing one hook never disturbs another's block or the
// [mcp_servers.cartographer] block written by configurator.
func codexHookMarkers(hookName string) (begin, end string) {
	return "# cartographer:hook:" + hookName + ":begin", "# cartographer:hook:" + hookName + ":end"
}

// codexHookOwnershipMarker is the substring that marks a config.toml hook
// registration as owned by hookName: the command of a registration Cartographer
// wrote for this hook always points inside the hook's own materialized
// directory (D58). Same role as hookOwnershipMarker for Claude's settings.json,
// and one of the two identities codexHookTableOwner accepts to recognize the
// marker-less copies Codex leaves behind when it rewrites config.toml (D99) —
// the table name cannot serve as identity here, since [[hooks.<event>]] is
// shared by every hook on that event. Only holds for a hook whose command
// invokes a script inside its own materialized directory; a self-contained
// inline command (e.g. a "jq ..." one-liner) never contains this fragment and
// is matched on its decoded value instead (D127).
func codexHookOwnershipMarker(hookName string) string {
	return ".codex/hooks/" + hookName + "/"
}

// codexHookTableOwner returns an owned-predicate (see
// configurator.AdoptCodexOrphanTables) matching the [[hooks.<event>]]
// registrations of hookName: either the legacy path-fragment marker
// (codexHookOwnershipMarker, kept so a registration written by an older
// client version is still adopted) or a command that decodes
// (configurator.CodexTableStringValue) to exactly command — the string a D58
// registration of this hook carried. The second identity
// covers hooks whose command is a self-contained inline one-liner, which
// contains no path fragment at all and would otherwise never be recognized
// once Codex re-serializes it (D127; Codex may spell the same value as a
// different TOML string form than QuoteTOMLString does — see
// configurator.CodexTableStringValue). The [hooks.state."…"] tables are
// deliberately left alone: they are Codex's own bookkeeping (per-hook trusted
// hashes), not a registration — a stale one is inert, since Codex gates it on
// a hash we do not compute (D99).
func codexHookTableOwner(baseDir, hookName, command string) func(key []string, body string) bool {
	marker := codexHookOwnershipMarker(hookName)
	return func(key []string, body string) bool {
		if len(key) < 2 || key[0] != "hooks" || key[1] == "state" {
			return false
		}
		if codexTableOwnedBy(body, marker, baseDir) {
			return true
		}
		got, ok := configurator.CodexTableStringValue(body, "command")
		return ok && command != "" && got == command
	}
}

// codexTableOwnedBy reports whether a [[hooks.*]] table's command carries
// marker in the projection at baseDir (commandOwnedIn): a user's table running a
// hook of the same name in another directory is theirs. The command is decoded
// first: on Windows it is a backslash path, which TOML stores with every
// separator escaped, so the raw table text never contains the slash-form marker
// and a Windows registration would never be recognized as ours. The raw text is
// judged only for a table whose command does not decode.
func codexTableOwnedBy(body, marker, baseDir string) bool {
	if cmd, ok := configurator.CodexTableStringValue(body, "command"); ok {
		return commandOwnedIn(cmd, marker, baseDir)
	}
	return commandOwnedIn(body, marker, baseDir)
}

// codexHooksPath returns the path to Codex's hooks.json under baseDir — the
// dedicated hooks file Codex reads alongside config.toml, in the user layer
// (~/.codex) and in a trusted project's .codex/ layer alike.
func codexHooksPath(baseDir string) string {
	return filepath.Join(baseDir, ".codex", "hooks.json")
}

// registerCodexHook registers a materialized hook in <baseDir>/.codex/hooks.json
// (D230), whose shape is Claude Code's settings.json hooks: the entry is patched in
// by its ownership marker and every foreign entry (another integration's, the
// user's) survives. It used to be a marker-delimited [[hooks.<Event>]] block in
// config.toml (D58); a layer holding both files makes Codex warn at every start,
// and hooks.json is where third-party integrations register, so a config.toml
// registration left over from an earlier provisioning is migrated out here — the
// block and any marker-less copy Codex's own rewrite left behind (D99) — or the
// hook would fire twice. Returns a warning describing that migration, if any.
// Best-effort on a missing/malformed hook.json (via readHookSpec).
func registerCodexHook(baseDir, hookName, fullDestDir string) (string, bool, error) {
	return registerCodexHookOwned(baseDir, hookName, fullDestDir, false)
}

// registerCodexHookOwned is registerCodexHook; strict replaces only the entries
// hookStrictOwner takes for ours (repairHookRegistrations).
func registerCodexHookOwned(baseDir, hookName, fullDestDir string, strict bool) (string, bool, error) {
	migrated := 0 // adds up the legacy registrations removed across a retry
	return guarded(codexHooksPath(baseDir), func() (string, bool, error) {
		return registerCodexHookOwnedOnce(baseDir, hookName, fullDestDir, strict, &migrated)
	})
}

// noteLedgerEmpty is NoteEmpty for a path: no record for a path outside baseDir.
func noteLedgerEmpty(baseDir, path string, created, blank bool) error {
	if rel := configurator.LedgerRel(baseDir, path); rel != "" {
		return configurator.NoteEmpty(baseDir, rel, created, blank)
	}
	return nil
}

func registerCodexHookOwnedOnce(baseDir, hookName, fullDestDir string, strict bool, migrated *int) (string, bool, error) {
	spec, specErr := loadHookSpec(fullDestDir)
	if specErr != nil {
		return hookSpecWarning(hookName, configurator.ProviderCodex, specErr), false, nil
	}
	eventWarning, skip := hookEventWarning(hookName, configurator.ProviderCodex, spec.Event)
	if skip {
		return eventWarning, false, nil
	}
	resolved := resolveHookCommand(spec.Command, fullDestDir)
	// Same reason as registerHookSettings for the trailing marker comment.
	marker := codexHookOwnershipMarker(hookName)
	command := expectedHookCommand(configurator.ProviderCodex, hookName, spec, fullDestDir)

	// The D58 registration carried the command without the trailing marker.
	n, err := removeLegacyCodexHookTOML(baseDir, hookName, resolved)
	*migrated += n
	if err != nil {
		return "", false, err
	}

	path := codexHooksPath(baseDir)
	settings, layout, err := loadOrderedJSONObject(path)
	if err != nil {
		return "", false, err
	}
	// Read before the entry goes in: a hooks.json there and `{}` before this write is the person's (AC-no-lost-data-7).
	blank := layout.existed && len(settings) == 0
	owns := func(c string) bool { return commandOwnedIn(c, marker, baseDir) }
	if strict {
		owns = hookStrictOwner(baseDir, marker, command)
	}
	upsertHookEntryOwned(settings, owns, codexHookEvent(spec.Event), spec.Matcher, command)
	if err := saveOrderedJSONObject(baseDir, path, settings, layout); err != nil {
		return "", false, err
	}
	if err := noteLedgerEmpty(baseDir, path, !layout.existed, blank); err != nil {
		return "", false, err
	}
	if *migrated == 0 {
		return eventWarning, true, nil
	}
	migration := fmt.Sprintf(
		"codex: hook %q — moved its registration from config.toml to hooks.json; Codex will ask to trust it again once",
		hookName)
	if eventWarning != "" {
		// Both are true of one registration and the caller takes one string.
		return migration + "; " + eventWarning, true, nil
	}
	return migration, true, nil
}

// fileNamesHook reports whether the file at path mentions hookName at all, from
// its raw bytes: a remover asks it before parsing, so a file that is not ours
// to edit (a comment, a trailing comma) never fails a prune or a disconnect
// that has nothing to remove from it (as removeHookEntries does for Claude).
// A missing file names nothing. JSON may escape separators, never the name.
func fileNamesHook(path, hookName string) (bool, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("provisioning: read %s: %w", path, err)
	}
	return strings.Contains(string(data), hookName), nil
}

// removeCodexHook strips hookName's entry from <baseDir>/.codex/hooks.json and any
// legacy config.toml registration of it — the inverse of registerCodexHook, called
// from PruneManaged's prune path. No-op, with no write, when neither holds one.
func removeCodexHook(baseDir, hookName string) error {
	if _, err := removeLegacyCodexHookTOML(baseDir, hookName, ""); err != nil {
		return err
	}
	path := codexHooksPath(baseDir)
	return configurator.GuardedEdit(path, func() error { return removeCodexHookFrom(baseDir, path, hookName) })
}

func removeCodexHookFrom(baseDir, path, hookName string) error {
	if names, err := fileNamesHook(path, hookName); err != nil || !names {
		return err
	}
	settings, layout, err := loadOrderedJSONObject(path)
	if err != nil {
		return err
	}
	if !stripHookEntriesIn(settings, codexHookOwnershipMarker(hookName), baseDir) {
		return nil
	}
	// hooks.json holds hooks and nothing else: once the last entry is gone an
	// empty object is no configuration at all, so the file goes rather than
	// staying behind as `{}` after a disconnect. Any other key keeps it.
	if len(settings) == 0 {
		if rel := configurator.LedgerRel(baseDir, path); rel != "" && configurator.WasEmpty(baseDir, rel) {
			if err := saveOrderedJSONObject(baseDir, path, settings, layout); err != nil {
				return err
			}
			return configurator.ForgetEmpty(baseDir, rel)
		}
		if err := safewrite.RemoveIfUnchanged(baseDir, path, layout.base); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("provisioning: remove %s: %w", path, err)
		}
		return nil
	}
	return saveOrderedJSONObject(baseDir, path, settings, layout)
}

// removeLegacyCodexHookTOML removes a D58 registration of hookName from
// <baseDir>/.codex/config.toml: its marker-delimited block, and any marker-less copy
// of it Codex's own rewrite of the file left outside the block (D99). command, when
// known, widens the orphan match to an inline hook whose command carries no path
// (D127). Returns how many registrations were removed; no-op, with no write, when
// the file or the registration is absent. Codex's [hooks.state."…"] trust tables are
// left alone: they are Codex's bookkeeping, inert once the registration they hash is
// gone.
//
// The block is deleted, not rewritten, so anything else Codex's own rewrite of the
// file placed inside it (a [notice] table, trust bookkeeping) would go with it: those
// tables are moved out first, as D126 does for the MCP block (#338). Inside the
// hook's own block only its [[hooks.<Event>]] registrations are ours.
func removeLegacyCodexHookTOML(baseDir, hookName, command string) (int, error) {
	path := codexConfigTOMLPath(baseDir)
	// Each step refuses (D148) only when it has something to write or remove, so
	// a config.toml with no registration of ours is a no-op under a link too.
	begin, end := codexHookMarkers(hookName)
	// Before blocktext looks for the block: a marker line inside a string is a client's text (AC-no-lost-data-5).
	if data, readErr := os.ReadFile(path); readErr == nil {
		quoted, whereErr := configurator.WhereCodexMarkers(path, string(data), begin, end)
		if whereErr != nil {
			return 0, fmt.Errorf("provisioning: migrate %s: %w", path, whereErr)
		}
		if quoted {
			return 0, nil
		}
	}
	if err := blocktext.CheckFile(path, begin, end); err != nil {
		return 0, fmt.Errorf("provisioning: migrate %s: %w", path, err)
	}
	if err := configurator.CheckCodexBlockSyntax(path, begin, end); err != nil {
		return 0, fmt.Errorf("provisioning: migrate %s: %w", path, err)
	}
	adopted, err := configurator.AdoptCodexOrphanTablesUnder(baseDir, path, codexHookTableOwner(baseDir, hookName, command))
	if err != nil {
		return 0, fmt.Errorf("provisioning: migrate %s: %w", path, err)
	}
	if _, err := configurator.EvictTablesFromBlockUnder(baseDir, path, begin, end, func(key []string) bool {
		return len(key) >= 2 && key[0] == "hooks" && key[1] != "state"
	}); err != nil {
		return 0, fmt.Errorf("provisioning: migrate %s: %w", path, err)
	}
	removed, err := blocktext.Remove(baseDir, path, begin, end, false)
	if err != nil {
		return 0, fmt.Errorf("provisioning: migrate %s: %w", path, configurator.ChangedRefusal(path, err))
	}
	n := len(adopted)
	if removed {
		n++
	}
	return n, nil
}

// hookProviderFromPath infers which provider materialized a hook's ManagedFile
// from its Path prefix (DestDir gives each provider its own hooks directory:
// ".claude/hooks/<name>/..." vs ".codex/hooks/<name>/..." vs
// ".opencode/hooks/<name>/..."), so PruneManaged can strip the matching
// provider-native registration without needing its own provider parameter.
// Returns "" for a path under none of the three (defensive; not expected in
// practice since kind "hook" only ever materializes under these providers,
// see DestDir).
func hookProviderFromPath(path string) string {
	slash := filepath.ToSlash(path)
	switch {
	case strings.HasPrefix(slash, ".claude/hooks/"):
		return "claude"
	case strings.HasPrefix(slash, ".codex/hooks/"):
		return "codex"
	case strings.HasPrefix(slash, ".opencode/hooks/"):
		return "opencode"
	case strings.HasPrefix(slash, ".gemini/config/hooks/"), strings.HasPrefix(slash, antigravityProjectHooksPrefix):
		return "antigravity"
	case strings.HasPrefix(slash, ".kiro/hooks/"):
		return "kiro"
	case strings.HasPrefix(slash, crushGlobalHooksPrefix), strings.HasPrefix(slash, crushProjectHooksPrefix):
		return "crush"
	case strings.HasPrefix(slash, copilotHooksPrefix), strings.HasPrefix(slash, copilotFilesPrefix),
		strings.HasPrefix(slash, copilotProjectHooksPrefix), strings.HasPrefix(slash, copilotProjectFilesPrefix):
		return "copilot"
	case strings.HasPrefix(slash, piExtensionsPrefix), strings.HasPrefix(slash, piHookFilesPrefix):
		return "pi"
	case strings.HasPrefix(slash, clineHookFilesPrefix):
		return "cline"
	default:
		// A plugin provider's hook files are wired by its base's registrar.
		return pluginHookOwner(slash)
	}
}

// registerAntigravityHook registers a materialized hook in Antigravity's
// shared ~/.gemini/config/hooks.json (or, for a hook materialized under a
// workspace's .agents/hooks/, that workspace's .agents/hooks.json, D364). Tool events use matcher groups; lifecycle
// events use the direct command-handler list required by Antigravity.
func registerAntigravityHook(baseDir, hookName, fullDestDir string) (string, bool, error) {
	return guarded(antigravityHooksPath(baseDir, crushHookRel(baseDir, fullDestDir)), func() (string, bool, error) {
		return registerAntigravityHookOnce(baseDir, hookName, fullDestDir)
	})
}

func registerAntigravityHookOnce(baseDir, hookName, fullDestDir string) (string, bool, error) {
	spec, specErr := loadHookSpec(fullDestDir)
	if specErr != nil {
		return hookSpecWarning(hookName, configurator.ProviderAntigravity, specErr), false, nil
	}
	if !antigravityHookEvents[spec.Event] {
		return fmt.Sprintf("antigravity: hook %q — event %q has no native equivalent; files were installed but the hook was not registered", hookName, spec.Event), false, nil
	}

	path := antigravityHooksPath(baseDir, crushHookRel(baseDir, fullDestDir))
	settings, layout, err := loadOrderedJSONObject(path)
	if err != nil {
		return "", false, err
	}
	// The blank-ledger record, as in registerCodexHookOwnedOnce (AC-no-lost-data-7).
	blank := layout.existed && len(settings) == 0
	handler := map[string]interface{}{
		"type":    "command",
		"command": resolveHookCommand(spec.Command, fullDestDir),
	}
	definition := map[string]interface{}{"enabled": true}
	if spec.Event == "PreToolUse" || spec.Event == "PostToolUse" {
		group := map[string]interface{}{"hooks": []interface{}{handler}}
		if spec.Matcher != "" {
			group["matcher"] = spec.Matcher
		}
		definition[spec.Event] = []interface{}{group}
	} else {
		definition[spec.Event] = []interface{}{handler}
	}
	settings[antigravityHookKey(hookName)] = definition
	err = saveOrderedJSONObject(baseDir, path, settings, layout)
	if err != nil {
		return "", false, err
	}
	if err := noteLedgerEmpty(baseDir, path, !layout.existed, blank); err != nil {
		return "", false, err
	}
	return "", true, nil
}

var antigravityHookEvents = map[string]bool{
	"SessionStart":   true,
	"PreToolUse":     true,
	"PostToolUse":    true,
	"PreInvocation":  true,
	"PostInvocation": true,
	"Stop":           true,
}

func antigravityHookKey(hookName string) string { return "cartographer-" + hookName }

const (
	antigravityProjectHooksPrefix = ".agents/hooks/"
	antigravityProjectHooksRel    = ".agents/hooks.json"
	antigravityGlobalHooksRel     = ".gemini/config/hooks.json"
)

// antigravityHooksPath returns the file that registers a hook whose files live
// under hookRel (slash form, relative to baseDir): the workspace's
// .agents/hooks.json for a project hook directory, the global one otherwise.
// The same pattern as crushSettingsPath: the register/remove signatures carry
// no scope, the hook's own path does.
func antigravityHooksPath(baseDir, hookRel string) string {
	rel := antigravityGlobalHooksRel
	if strings.HasPrefix(filepath.ToSlash(hookRel), antigravityProjectHooksPrefix) {
		rel = antigravityProjectHooksRel
	}
	return filepath.Join(baseDir, filepath.FromSlash(rel))
}

// removeAntigravityHook strips hookName's entry from the file that matches
// hookRel (the managed path of one of its files). A hooks.json the removal
// leaves with no entry at all is deleted, the global one included, and so is the
// directory it leaves empty (the same empty-shell rule as an MCP config, D63):
// the file is a JSON object keyed by hook, so an empty one holds nothing of
// anybody's. One that still holds another entry is only rewritten.
func removeAntigravityHook(baseDir, hookName, hookRel string, roots *[]string) error {
	path := antigravityHooksPath(baseDir, hookRel)
	return configurator.GuardedEdit(path, func() error {
		return removeAntigravityHookFrom(baseDir, path, hookName, roots)
	})
}

func removeAntigravityHookFrom(baseDir, path, hookName string, roots *[]string) error {
	if names, err := fileNamesHook(path, hookName); err != nil || !names {
		return err
	}
	settings, layout, err := loadOrderedJSONObject(path)
	if err != nil {
		return err
	}
	key := antigravityHookKey(hookName)
	if _, ok := settings[key]; !ok {
		return nil
	}
	delete(settings, key)
	// Only a regular file reached through real directories is deleted: a
	// hooks.json that is, or sits under, a symlink (a dotfiles checkout) is
	// someone else's, so it keeps its link and gets the emptied object instead.
	if len(settings) == 0 {
		// The ledger records a file there and `{}` before the first write: it stays, as `{}` (AC-no-lost-data-7).
		if rel := configurator.LedgerRel(baseDir, path); rel != "" && configurator.WasEmpty(baseDir, rel) {
			if err := saveOrderedJSONObject(baseDir, path, settings, layout); err != nil {
				return err
			}
			return configurator.ForgetEmpty(baseDir, rel)
		}
		if rel, relErr := filepath.Rel(baseDir, path); relErr == nil && ensureSafeDir(baseDir, filepath.Dir(rel)) == nil {
			if fi, statErr := os.Lstat(path); statErr == nil && fi.Mode().IsRegular() {
				if err := safewrite.RemoveIfUnchanged(baseDir, path, layout.base); err != nil && !errors.Is(err, os.ErrNotExist) {
					return err
				}
				noteRoots(roots, pruneEmptyDirs(baseDir, rel))
				return nil
			}
		}
	}
	return saveOrderedJSONObject(baseDir, path, settings, layout)
}

// --- OpenCode (D59) ---
//
// OpenCode has no declarative hook engine: it loads JS/TS plugin modules from
// a plugin directory (project ".opencode/plugins/", global
// "~/.config/opencode/plugins/" — see https://opencode.ai/docs/plugins/),
// each exporting an async function that receives { project, client, $,
// directory, worktree } and returns a hooks object. Files under the plugin
// directory autoload at startup — no entry in opencode.json is needed (unlike
// npm-published plugins, registered via the "plugin" array).
//
// Cartographer bridges the two models: for every hook whose KB event maps to
// an OpenCode hook (openCodeHookEvents below), Apply generates a whole,
// deterministic plugin file — <baseDir>/.config/opencode/plugins/
// cartographer-<name>.js — that runs the hook's materialized script when the
// mapped OpenCode hook/event fires. Ownership is per-FILE, not per-block (D57/
// D58 patch an existing shared file; this plugin file is entirely
// Cartographer's): the header comment is a marker for humans, not a merge
// boundary — the whole file is replaced on update and os.Remove'd on prune.
//
// Event mapping (Claude Code hook.json event → OpenCode):
//
//	PreToolUse    → "tool.execute.before" (dedicated hook, filtered by matcher)
//	PostToolUse   → "tool.execute.after"  (dedicated hook, filtered by matcher)
//	SessionStart  → generic "event" hook, filtered on event.type === "session.created"
//	Stop          → generic "event" hook, filtered on event.type === "session.idle"
//
// SessionStart/Stop have no dedicated hook key in OpenCode's plugin API (only
// tool.execute.before/after, shell.env and experimental.session.compacting do,
// per the docs' own examples) — session lifecycle is only observable through
// the generic pub/sub "event" hook, keyed on event.type. UserPromptSubmit (and
// any other event not in this map) has no OpenCode equivalent: no plugin is
// generated for it — the hook's files are still materialized, and Apply
// records a warning (see AppliedResult.Warnings) instead of failing.
type openCodeHookKind int

const (
	openCodeHookUnsupported openCodeHookKind = iota
	openCodeHookToolBefore
	openCodeHookToolAfter
	openCodeHookEvent
)

// openCodeMapping is the resolved translation of one Claude Code hook event to
// its OpenCode plugin-hook shape. eventType is only meaningful for
// openCodeHookEvent (the generic "event" hook's event.type to filter on).
type openCodeMapping struct {
	kind      openCodeHookKind
	eventType string
}

// openCodeHookEvents maps Claude Code hook.json event names to their OpenCode
// plugin-hook equivalent (see the D59 doc comment above). Events absent from
// this map have no OpenCode equivalent.
var openCodeHookEvents = map[string]openCodeMapping{
	"PreToolUse":   {kind: openCodeHookToolBefore},
	"PostToolUse":  {kind: openCodeHookToolAfter},
	"SessionStart": {kind: openCodeHookEvent, eventType: "session.created"},
	"Stop":         {kind: openCodeHookEvent, eventType: "session.idle"},
}

// openCodePluginRelPath returns hookName's generated plugin path, relative to
// baseDir: <baseDir>/.config/opencode/plugins/cartographer-<name>.js in the
// global scope (baseDir is the user's home, same as the "instructions"
// DestDir case, ".config/opencode/AGENTS.md"), and
// <workspace>/.opencode/plugins/cartographer-<name>.js in the project scope —
// the only plugin directory OpenCode reads inside a project (probed on 2.2.5,
// documented for 1.x; #1827, docs/harnesses.md). The workspace base dir has no
// ".config" for OpenCode to read.
func openCodePluginRelPath(hookName string, scope contract.Scope) string {
	// Slash: this is reported in AppliedResult.Written and recorded in the
	// lockfile beside every other destination, not walked on this host.
	if scope == contract.ScopeProject {
		return ".opencode/plugins/cartographer-" + hookName + ".js"
	}
	return ".config/opencode/plugins/cartographer-" + hookName + ".js"
}

// registerOpenCodePlugin reads hook.json from fullDestDir and, if its event
// maps to an OpenCode hook (openCodeHookEvents), (re)writes the generated
// plugin wrapper at <baseDir>/<openCodePluginRelPath(hookName, scope)>. Mirrors
// registerHookSettings/registerCodexHook's best-effort policy on a
// missing/malformed hook.json (ok=false from readHookSpec: nothing to
// register, no error, no warning — Apply's materialization of the hook's own
// files never fails because of it).
//
// Returns:
//   - relPath: the plugin's path relative to baseDir, or "" if nothing was
//     written (malformed hook.json, or unmapped event).
//   - warning: non-empty only when the event was well-formed but has no
//     OpenCode equivalent — Apply surfaces this via AppliedResult.Warnings
//     instead of failing (the hook's files are still materialized).
func registerOpenCodePlugin(baseDir, hookName, fullDestDir string, scope contract.Scope) (relPath, warning string, registered bool, err error) {
	spec, specErr := loadHookSpec(fullDestDir)
	if specErr != nil {
		return "", hookSpecWarning(hookName, configurator.ProviderOpenCode, specErr), false, nil
	}

	mapping, ok := openCodeHookEvents[spec.Event]
	if !ok {
		return "", fmt.Sprintf("hook %q: event %q has no OpenCode equivalent, plugin not generated (files materialized anyway)", hookName, spec.Event), false, nil
	}

	// The plugin runs the command through `sh -c`, on Windows too (D267).
	command := posixShellHookCommand(resolveHookCommand(spec.Command, fullDestDir), hookHostWindows)
	major := openCodeMajor()
	shape := major
	if major == 0 {
		// D719: an unreadable version gets the newest shape, never silently.
		shape = openCodeLatestShape()
		warning = fmt.Sprintf("hook %q: "+openCodeVersionUnreadableMarker+" (opencode --version), plugin written for OpenCode %d.x; run cartographer sync once the opencode command is on PATH if this client is another major", hookName, shape)
	}
	var content string
	if hookName == contract.WriteFindingsHookName && shape >= 2 {
		content = generateOpenCodeWriteFindingsPlugin(command)
	} else {
		content = generateOpenCodePlugin(hookName, spec, mapping, command, shape)
	}

	rel := openCodePluginRelPath(hookName, scope)
	fullPath := filepath.Join(baseDir, filepath.FromSlash(rel))
	if err := mkdirAllNoFollow(baseDir, filepath.Dir(fullPath), 0o755); err != nil {
		return "", "", false, fmt.Errorf("provisioning: mkdir %s: %w", filepath.Dir(fullPath), err)
	}
	// Atomic and skipped when identical, like the other registrations: a sync
	// that changes nothing leaves the file's mtime alone (#2587).
	if err := writeFileAtomicNoFollow(baseDir, fullPath, []byte(content), 0o644); err != nil {
		return "", "", false, fmt.Errorf("provisioning: write opencode plugin %s: %w", fullPath, err)
	}
	return rel, warning, true, nil
}

// removeOpenCodePlugin removes hookName's generated plugin file (if present):
// the path the lock recorded for it (a managed entry named
// cartographer-<name>.js, so a plugin written under either layout is found,
// #1827); no recorded plugin, nothing to remove. The inverse of registerOpenCodePlugin, called
// from PruneManaged's prune path. No-op if the file is absent (e.g. an
// unmapped event that registerOpenCodePlugin never wrote a file for).
func removeOpenCodePlugin(baseDir, hookName string, managed []ManagedFile) error {
	for _, rel := range recordedOpenCodePlugins(managed, hookName) {
		fullPath := filepath.Join(baseDir, filepath.FromSlash(rel))
		if err := safewrite.Remove(baseDir, fullPath); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

// recordedOpenCodePlugins returns the paths (slash form) of the generated
// plugin entries of hookName among managed: its hook entries at exactly the
// global or the project plugin path. A script of the KB's own named
// cartographer-<name>.js inside the hook's directory is not one.
func recordedOpenCodePlugins(managed []ManagedFile, hookName string) []string {
	var out []string
	for _, mf := range managed {
		if mf.Kind == "hook" && mf.Name == hookName && isOpenCodePluginPath(mf.Path, hookName) {
			out = append(out, filepath.ToSlash(mf.Path))
		}
	}
	return out
}

// isOpenCodePluginPath reports whether path is hookName's generated plugin in
// either layout.
func isOpenCodePluginPath(path, hookName string) bool {
	p := filepath.ToSlash(path)
	return p == openCodePluginRelPath(hookName, contract.ScopeGlobal) || p == openCodePluginRelPath(hookName, contract.ScopeProject)
}

// movedOpenCodePlugin returns the lock entries of hook a that hold its
// generated OpenCode plugin at a path other than the one the scope writes
// today (#1827: the workspace plugin moved from .config/opencode/plugins to
// .opencode/plugins). Other kinds and providers: nil.
func movedOpenCodePlugin(previous []ManagedFile, a contract.Artifact, provider configurator.Provider, scope contract.Scope) []ManagedFile {
	if a.Kind != "hook" || provider != configurator.ProviderOpenCode || contract.IsReservedHook(a.Kind, a.Name) {
		return nil
	}
	want := openCodePluginRelPath(a.Name, scope)
	var out []ManagedFile
	for _, mf := range previous {
		if mf.Kind == "hook" && mf.Name == a.Name && isOpenCodePluginPath(mf.Path, a.Name) &&
			filepath.ToSlash(mf.Path) != want {
			out = append(out, mf)
		}
	}
	return out
}

// openCodePluginIdentifier derives a valid, deterministic JS identifier from
// hookName for the plugin's exported const (e.g. "notify-log" →
// "CartographerHookNotifyLog"): any run of characters outside [A-Za-z0-9_] is
// dropped and the following character upper-cased, camel-case style. Distinct
// hook names always yield distinct identifiers as long as they differ after
// stripping non-identifier characters, which holds for the artifact names
// Apply already validates (single path segment, no "..", see Apply's own
// a.Name check) — collisions are harmless anyway since each hook lives in its
// own file/module scope.
func openCodePluginIdentifier(hookName string) string {
	var sb strings.Builder
	sb.WriteString("CartographerHook")
	upperNext := true
	for _, r := range hookName {
		switch {
		case r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9':
			if upperNext {
				sb.WriteString(strings.ToUpper(string(r)))
				upperNext = false
			} else {
				sb.WriteRune(r)
			}
		default:
			upperNext = true
		}
	}
	return sb.String()
}

// generateOpenCodeWriteFindingsPlugin renders the dedicated OpenCode 2.x plugin
// of the write-findings hook (D362). The generic plugin cannot carry it: it
// passes no stdin, its failure channel is a throw, and its matcher never
// matches OpenCode's `<server>_<tool>` names. OpenCode 2.x fires execute.after
// for the code-mode `execute` tool and again for each inner MCP call, whose
// result.output is the MCP result text.
//
// Trap: never throw. A throw from the hook reaches the model as a tool error,
// and the agent retries the write (probed on 2.0.25: 7 hook calls against 3).
// The message is appended to result.output instead, which keeps the result.
func generateOpenCodeWriteFindingsPlugin(command string) string {
	re := "_(" + strings.Join(WriteFindingsTools, "|") + ")$"
	var sb strings.Builder
	fmt.Fprintf(&sb, "// cartographer:hook:%s — generated by Cartographer, do not edit.\n", contract.WriteFindingsHookName)
	fmt.Fprintf(&sb, "// %s2\n", openCodeShapeMarker)
	sb.WriteString("// KB event: PostToolUse → OpenCode 2.x: ctx.tool.hook(\"execute.after\"), message appended to result.output\n\n")
	sb.WriteString("import { spawnSync } from \"node:child_process\"\n\n")
	fmt.Fprintf(&sb, "const command = %s\n", mustJSONString(command))
	fmt.Fprintf(&sb, "const writeTools = /%s/\n\n", re)
	sb.WriteString("export default {\n")
	fmt.Fprintf(&sb, "  id: %s,\n", mustJSONString("cartographer."+contract.WriteFindingsHookName))
	sb.WriteString("  async setup(ctx) {\n")
	sb.WriteString("    await ctx.tool.hook(\"execute.after\", (event) => {\n")
	sb.WriteString("      try {\n")
	sb.WriteString("        if (event.status !== \"completed\") return\n")
	sb.WriteString("        const output = event.result?.output\n")
	sb.WriteString("        if (typeof output !== \"string\" || !writeTools.test(String(event.tool))) return\n")
	sb.WriteString("        const r = spawnSync(\"sh\", [\"-c\", command], {\n")
	sb.WriteString("          input: JSON.stringify({ tool_name: event.tool, tool_response: output }),\n")
	sb.WriteString("          encoding: \"utf8\",\n")
	sb.WriteString("        })\n")
	// Only a findings message is appended: an older cartographer on PATH
	// without the hook subcommand also exits 2, with its usage text.
	sb.WriteString("        if (r.status !== 2 || !r.stderr || !r.stderr.startsWith(\"This write returned\")) return\n")
	sb.WriteString("        event.result = { ...event.result, output: output + \"\\n\\n\" + r.stderr.trim() }\n")
	sb.WriteString("      } catch {}\n")
	sb.WriteString("    })\n  },\n}\n")
	return sb.String()
}

// generateOpenCodePlugin renders the deterministic JS source of hookName's
// OpenCode plugin wrapper: same (spec, mapping, command) always produces
// byte-identical output, so re-apply on an unchanged hook never perturbs the
// file (idempotence — see D59) and PruneManaged/re-apply can
// tell "unchanged" from "updated" the same way every other artifact does
// (content hash of the *hook*, not of this generated file, drives that: this
// file is a side effect of materializing the hook, not itself hashed/diffed).
//
// command is already fully resolved (resolveHookCommand): an absolute path (or
// a "$VAR"-prefixed one) plus any verbatim trailing arguments, run via
// `sh -c <command>` — the command is bound to a JS const (never pasted into the
// template literal, where a backtick or `${` would be read by JS) and Bun's $
// shell tag quotes the whole interpolated value as a single argument to
// `sh -c`, so the command line is interpreted by the
// shell exactly as Claude Code/Codex would run it natively, not word-split by
// $ itself.
//
// Matcher policy (PreToolUse/PostToolUse only): hook.json's matcher is
// Claude Code's own tool-name syntax (a literal name or "|"-separated
// alternatives, e.g. "Write|Edit") but OpenCode's tool names are a different,
// lowercase vocabulary ("bash", "write", "edit", ...) with no reliable 1:1
// mapping table — so the generated cartographerMatches() does a
// case-insensitive substring match (either direction) per "|" token instead of
// an exact-name comparison. An empty matcher always matches (same as Claude
// Code's own "no matcher" semantics).
func generateOpenCodePlugin(hookName string, spec contract.HookSpec, mapping openCodeMapping, command string, major int) string {
	if major >= 2 {
		return generateOpenCodePluginV2(hookName, spec, mapping, command)
	}
	ident := openCodePluginIdentifier(hookName)
	commandLit := mustJSONString(command)

	var sb strings.Builder
	fmt.Fprintf(&sb, "// cartographer:hook:%s — generated by Cartographer, do not edit.\n", hookName)
	fmt.Fprintf(&sb, "// %s1\n", openCodeShapeMarker)
	fmt.Fprintf(&sb, "// KB event: %s", spec.Event)
	if spec.Matcher != "" {
		fmt.Fprintf(&sb, " (matcher: %s)", mustJSONString(spec.Matcher))
	}
	sb.WriteString(" → OpenCode: ")
	switch mapping.kind {
	case openCodeHookToolBefore:
		sb.WriteString("tool.execute.before\n")
	case openCodeHookToolAfter:
		sb.WriteString("tool.execute.after\n")
	case openCodeHookEvent:
		fmt.Fprintf(&sb, "event (event.type === %s)\n", mustJSONString(mapping.eventType))
	}
	sb.WriteString("\n")

	switch mapping.kind {
	case openCodeHookToolBefore, openCodeHookToolAfter:
		sb.WriteString("function cartographerMatches(toolName) {\n")
		fmt.Fprintf(&sb, "  const matcher = %s\n", mustJSONString(spec.Matcher))
		sb.WriteString("  if (!matcher) return true\n")
		sb.WriteString("  const tokens = matcher.split(\"|\").map((t) => t.trim().toLowerCase()).filter(Boolean)\n")
		sb.WriteString("  const name = String(toolName || \"\").toLowerCase()\n")
		sb.WriteString("  return tokens.some((t) => name.includes(t) || t.includes(name))\n")
		sb.WriteString("}\n\n")

		hookKey := "tool.execute.before"
		if mapping.kind == openCodeHookToolAfter {
			hookKey = "tool.execute.after"
		}
		fmt.Fprintf(&sb, "export const %s = async ({ $ }) => {\n", ident)
		sb.WriteString("  return {\n")
		fmt.Fprintf(&sb, "    %s: async (input, output) => {\n", mustJSONKey(hookKey))
		sb.WriteString("      if (!cartographerMatches(input.tool)) return\n")
		fmt.Fprintf(&sb, "      const command = %s\n", commandLit)
		sb.WriteString("      await $`sh -c ${command}`\n")
		sb.WriteString("    },\n")
		sb.WriteString("  }\n")
		sb.WriteString("}\n")

	case openCodeHookEvent:
		fmt.Fprintf(&sb, "export const %s = async ({ $ }) => {\n", ident)
		sb.WriteString("  return {\n")
		sb.WriteString("    event: async ({ event }) => {\n")
		fmt.Fprintf(&sb, "      if (event.type !== %s) return\n", mustJSONString(mapping.eventType))
		fmt.Fprintf(&sb, "      const command = %s\n", commandLit)
		sb.WriteString("      await $`sh -c ${command}`\n")
		sb.WriteString("    },\n")
		sb.WriteString("  }\n")
		sb.WriteString("}\n")
	}

	return sb.String()
}

// mustJSONString renders s as a JS double-quoted string literal (JSON string
// syntax is a valid subset of JS string syntax for every character this ever
// sees: hook commands/matchers are ordinary shell/text strings, never raw
// U+2028/U+2029 line separators). Used throughout generateOpenCodePlugin so
// every interpolated value is safely escaped.
func mustJSONString(s string) string {
	// No HTML escaping: the literal stays readable (`>` and `&` are not
	// rewritten as \u003e), and the string it decodes to is the same.
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(s); err != nil {
		// s is always a plain Go string: Encode cannot fail on it.
		panic(err)
	}
	return strings.TrimSuffix(buf.String(), "\n")
}

// mustJSONKey renders a hook key (e.g. "tool.execute.before") as a quoted JS
// object key — always safe/needed since the key contains ".".
func mustJSONKey(s string) string {
	return mustJSONString(s)
}

// loadJSONObject reads and parses path as a generic JSON object, returning an empty
// (non-nil) map if the file doesn't exist. For files Cartographer reads only, or
// owns whole (the Kiro cartographer.json): a file shared with the user or with
// other tools goes through loadOrderedJSONObject (#1198, #1502). It was written for
// settings.json, which Cartographer must only ever partially edit (D57) — decoding into map[string]interface{} instead
// of a fixed struct preserves every key it doesn't know about (e.g. "model", other
// hooks) across the read-modify-write round trip; key ordering is not preserved
// (re-marshaled with json.MarshalIndent, which sorts map keys). Claude Code's
// settings files, which a team may version, go through loadOrderedJSONObject
// instead (#1198).
func loadJSONObject(path string) (map[string]interface{}, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return map[string]interface{}{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("provisioning: read %s: %w", path, err)
	}
	var m map[string]interface{}
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, fmt.Errorf("provisioning: parse %s: %w", path, err)
	}
	if m == nil {
		m = map[string]interface{}{}
	}
	return m, nil
}

// saveJSONObject serializes m as indented JSON to path, creating parent directories
// as needed. baseDir is the client directory path lives under: a file or a
// directory component below it that is a symlink is refused (D148).
func saveJSONObject(baseDir, path string, m map[string]interface{}) error {
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return fmt.Errorf("provisioning: serialize %s: %w", path, err)
	}
	return writeJSONFile(baseDir, path, data)
}

// writeJSONFile writes data to path through the no-follow writers (D148), in one
// atomic step and not at all when the file already holds data: these are files
// the client reads and watches (settings.json, hooks.json), and a sync used to
// truncate and rewrite them at every session start (#1502).
func writeJSONFile(baseDir, path string, data []byte) error {
	if err := mkdirAllNoFollow(baseDir, filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("provisioning: mkdir %s: %w", filepath.Dir(path), err)
	}
	if err := writeFileAtomicNoFollow(baseDir, path, data, 0o644); err != nil {
		return fmt.Errorf("provisioning: write %s: %w", path, err)
	}
	return nil
}

// generateOpenCodePluginV2 renders the OpenCode 2.x shape (D359): a default
// export with an id and a setup function, hooks registered through the
// context (ctx.tool.hook for tool.execute.before/after, ctx.event.subscribe for
// the session events). The command runs through node:child_process rather than
// the 1.x `$` helper, which the 2.x context does not document. A non-zero exit
// throws, so a blocking hook (env-block) still blocks, as `$` did on 1.x.
func generateOpenCodePluginV2(hookName string, spec contract.HookSpec, mapping openCodeMapping, command string) string {
	commandLit := mustJSONString(command)

	var sb strings.Builder
	fmt.Fprintf(&sb, "// cartographer:hook:%s — generated by Cartographer, do not edit.\n", hookName)
	fmt.Fprintf(&sb, "// %s2\n", openCodeShapeMarker)
	fmt.Fprintf(&sb, "// KB event: %s", spec.Event)
	if spec.Matcher != "" {
		fmt.Fprintf(&sb, " (matcher: %s)", mustJSONString(spec.Matcher))
	}
	sb.WriteString(" → OpenCode 2.x: ")
	switch mapping.kind {
	case openCodeHookToolBefore:
		sb.WriteString("ctx.tool.hook(\"execute.before\")\n")
	case openCodeHookToolAfter:
		sb.WriteString("ctx.tool.hook(\"execute.after\")\n")
	case openCodeHookEvent:
		fmt.Fprintf(&sb, "ctx.event.subscribe (event.type === %s)\n", mustJSONString(mapping.eventType))
	}
	sb.WriteString("\nimport { spawnSync } from \"node:child_process\"\n\n")
	fmt.Fprintf(&sb, "function cartographerRun() {\n  const r = spawnSync(\"sh\", [\"-c\", %s], { encoding: \"utf8\" })\n", commandLit)
	sb.WriteString("  if (r.error) throw r.error\n")
	sb.WriteString("  if (r.status !== 0) throw new Error((r.stderr || r.stdout || \"hook failed\").trim())\n}\n\n")

	switch mapping.kind {
	case openCodeHookToolBefore, openCodeHookToolAfter:
		sb.WriteString("function cartographerMatches(toolName) {\n")
		fmt.Fprintf(&sb, "  const matcher = %s\n", mustJSONString(spec.Matcher))
		sb.WriteString("  if (!matcher) return true\n")
		sb.WriteString("  const tokens = matcher.split(\"|\").map((t) => t.trim().toLowerCase()).filter(Boolean)\n")
		sb.WriteString("  const name = String(toolName || \"\").toLowerCase()\n")
		sb.WriteString("  return tokens.some((t) => name.includes(t) || t.includes(name))\n")
		sb.WriteString("}\n\n")
		phase := "execute.before"
		if mapping.kind == openCodeHookToolAfter {
			phase = "execute.after"
		}
		fmt.Fprintf(&sb, "export default {\n  id: %s,\n  async setup(ctx) {\n", mustJSONString("cartographer."+hookName))
		fmt.Fprintf(&sb, "    await ctx.tool.hook(%s, (event) => {\n", mustJSONString(phase))
		sb.WriteString("      if (!cartographerMatches(event.tool)) return\n")
		sb.WriteString("      cartographerRun()\n    })\n  },\n}\n")
	case openCodeHookEvent:
		fmt.Fprintf(&sb, "export default {\n  id: %s,\n  setup(ctx) {\n", mustJSONString("cartographer."+hookName))
		sb.WriteString("    const controller = new AbortController()\n")
		sb.WriteString("    void (async () => {\n")
		sb.WriteString("      for await (const event of ctx.event.subscribe({ signal: controller.signal })) {\n")
		fmt.Fprintf(&sb, "        if (event.type !== %s) continue\n", mustJSONString(mapping.eventType))
		sb.WriteString("        try { cartographerRun() } catch {}\n")
		sb.WriteString("      }\n    })()\n")
		sb.WriteString("    return () => controller.abort()\n  },\n}\n")
	}
	return sb.String()
}
