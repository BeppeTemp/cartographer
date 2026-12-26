package main

import (
	"flag"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/BeppeTemp/cartographer/internal/clientconfig"
	"github.com/BeppeTemp/cartographer/internal/config"
	"github.com/BeppeTemp/cartographer/internal/kb"
	"github.com/BeppeTemp/cartographer/internal/okf"
	"github.com/BeppeTemp/cartographer/internal/service"
)

// cmdImport is the D74 WP2 mechanical scaffold: it walks --source for .md
// files, maps their source directories onto KB Map/expanded-concept
// destinations, synthesizes/completes OKF frontmatter (adding
// status: imported, D74 WP1's lint anchor, only when status is absent) and writes the result into --kb
// via kb.WriteConcept. By default it leaves the changes for the operator to
// review; --commit opts into one explicit final commit for the whole plan.
func cmdImport(args []string) int {
	fs := flag.NewFlagSet("import", flag.ExitOnError)
	source := fs.String("source", "", "Source directory to import (.md files, walked recursively)")
	kbDir := fs.String("kb", "", "Destination KB directory (an existing local clone, see kb.Open)")
	defaultMap := fs.String("default-map", "", "Default destination map for source directories with no --map entry (D77: was --archive)")
	dryRun := fs.Bool("dry-run", false, "Print the mapping plan without writing")
	commit := fs.Bool("commit", false, "Commit all successfully written import paths once")
	message := fs.String("message", "", "Commit message (implies --commit)")
	overwrite := fs.Bool("overwrite", false, "Replace a concept that already exists in the KB (default: skip it and keep its content)")
	dirAsConcept := fs.Bool("dir-as-concept", false, "Import a directory with index.md or README.md as one expanded concept")
	var mapFlags stringSliceFlag
	fs.Var(&mapFlags, "map", "Per-directory mapping <srcdir>=<map> (repeatable)")
	if code := noExtraArgs(fs, args); code != 0 {
		return code
	}

	if *source == "" || *kbDir == "" {
		fmt.Fprintln(os.Stderr, "Error: --source and --kb are required")
		return 2
	}

	mapping, err := parseImportMap(mapFlags)
	if err != nil {
		fmt.Fprintln(os.Stderr, "Error:", err)
		return 2
	}

	plan, err := buildImportPlanWithOptions(*source, mapping, *defaultMap, *dirAsConcept)
	if err != nil {
		fmt.Fprintln(os.Stderr, "Error:", err)
		return 2
	}

	if *dryRun {
		// Read-only: kb.Open writes .git/info/exclude entries, and a dry run
		// writes nothing, so the KB is recognised the way kb rename does, by its
		// data/index.md. A directory that is not a KB is no reason to refuse the
		// plan, which never needed it.
		var exists func(importFile) bool
		dataRoot := filepath.Join(*kbDir, "data")
		if _, statErr := os.Stat(filepath.Join(dataRoot, "index.md")); statErr == nil {
			exists = func(f importFile) bool { return importTargetExists(dataRoot, f) }
		} else {
			fmt.Fprintf(os.Stderr, "note: %s is not an OKF KB (no data/index.md); collisions with existing concepts are not checked\n", *kbDir)
		}
		printImportPlan(plan, exists, *overwrite)
		return 0
	}

	k, err := kb.Open(*kbDir)
	if err != nil {
		fmt.Fprintln(os.Stderr, "Error:", err)
		return 2
	}

	// The server writes into this same directory, and the two interleaving
	// corrupted the git index (D155). Fail fast rather than wait: an import is an
	// operator action at a keyboard, and a silent ten-minute block is worse than
	// an error naming what to stop. --dry-run returns above, before the KB is
	// opened, so it never takes the lock.
	release, lockErr := k.AcquireProcessLock(0, "cartographer import")
	if lockErr != nil {
		fmt.Fprintln(os.Stderr, "Error:", lockErr)
		fmt.Fprintln(os.Stderr, "  Stop it first: cartographer service stop && cartographer import … && cartographer service start")
		return 2
	}
	defer release()

	scaffoldPaths, err := createImportMaps(k, plan)
	if err != nil {
		fmt.Fprintln(os.Stderr, "Error:", err)
		return 2
	}
	imported, errored, existing, writtenPaths := applyImportPlan(k, plan, *source, *overwrite)
	writtenPaths = append(scaffoldPaths, writtenPaths...)
	if *commit || *message != "" {
		commitMessage := *message
		if commitMessage == "" {
			commitMessage = fmt.Sprintf("import: %s -> %s", *source, *kbDir)
		}
		if len(writtenPaths) > 0 {
			authorName, authorEmail := operatorIdentity(k.Root)
			if err := k.CommitPaths(writtenPaths, commitMessage, authorName, authorEmail); err != nil {
				fmt.Fprintln(os.Stderr, "Error: commit:", err)
				return 1
			}
			if errored > 0 {
				fmt.Printf("committed %d import path(s) despite %d error(s)\n", len(writtenPaths), errored)
			} else {
				fmt.Printf("committed %d import path(s)\n", len(writtenPaths))
			}
		}
	}
	if existing > 0 {
		fmt.Printf("%d concept(s) already exist and were left untouched (--overwrite replaces them)\n", existing)
	}
	fmt.Printf("imported: %d, skipped: %d, errors: %d\n", imported, len(plan.skipped)+existing, errored)
	if imported > 0 {
		// This process writes through the KB write path but from outside the
		// server, so the server's FTS index knows nothing about it: search
		// returned zero results while concept_list saw everything, and the natural
		// conclusion was that the import had failed (D155). reindex is in the
		// advanced visibility profile, so an agent session does not see it either.
		printReindexHint(imported, k.Root)
	}
	if errored > 0 {
		return 1
	}
	return 0
}

// printReindexHint tells the operator that the search index is stale, and
// rebuilds it first when the server that mounts this KB is reachable (D155). The
// instruction is the mandatory half; the automatic call is convenience and
// degrades to the instruction on any failure — the import itself succeeded, so
// it never changes the exit code.
func printReindexHint(imported int, kbRoot string) {
	if reindexAfterImportFn(kbRoot) {
		fmt.Println("search index rebuilt")
		return
	}
	fmt.Printf("search index not updated by this process — run `cartographer reindex --kb <kb>` so search sees the %d imported concept(s)\n", imported)
}

// reindexAfterImportFn is indirected so tests can describe the outcome instead of
// needing a live server. It reindexes only the imported KB, and only when the
// local server is the one that mounts it: an import into a clone the server does
// not serve has no index of the server's to refresh, and a remote server's KBs
// are not the operator's to reindex as a side effect of an import.
var reindexAfterImportFn = func(kbRoot string) bool {
	dir, err := clientconfig.TargetDir()
	if err != nil {
		return false
	}
	cfg, err := clientconfig.Load(dir)
	if err != nil || cfg == nil || cfg.ServerURL == "" {
		return false
	}
	var svc *config.Config
	if p, err := service.ConfigPath(); err == nil {
		if loaded, err := config.Load(p); err == nil {
			svc = loaded
		}
	}
	// The local server of the list mounts it, whichever its position.
	for i, server := range cfg.ServerNames() {
		view, err := serverView(cfg, server)
		if err != nil {
			continue
		}
		name, ok := importReindexTarget(kbRoot, view.ServerURL, svc)
		if !ok {
			continue
		}
		reindex := []string{"--kb", name}
		if i > 0 || len(cfg.ServerNames()) > 1 {
			reindex = append(reindex, "--server", server)
		}
		return cmdReindex(reindex) == 0
	}
	return false
}

// importReindexTarget names the KB a reindex after an import should target: the
// mount of the local server (svc, its config) whose directory is kbRoot. ok is
// false for a non-loopback client server, no local service config, or a
// directory the server does not mount.
func importReindexTarget(kbRoot, serverURL string, svc *config.Config) (name string, ok bool) {
	if svc == nil || !isLoopbackURL(serverURL) {
		return "", false
	}
	for _, spec := range svc.KBs {
		if spec.Path != "" && importSameDir(spec.Path, kbRoot) {
			return resolveKBName(spec, spec.Path), true
		}
	}
	if svc.Data != "" && importSameDir(svc.Data, filepath.Dir(kbRoot)) {
		return filepath.Base(kbRoot), true
	}
	return "", false
}

// importSameDir compares two directories by their real path.
func importSameDir(a, b string) bool {
	canon := func(p string) string {
		if abs, err := filepath.Abs(p); err == nil {
			p = abs
		}
		if real, err := filepath.EvalSymlinks(p); err == nil {
			return real
		}
		return filepath.Clean(p)
	}
	return canon(a) == canon(b)
}

// importTargetExists says whether the KB already holds the concept f would
// write, as a flat file or as an expanded concept.
func importTargetExists(dataRoot string, f importFile) bool {
	// A reserved name (index.md, log.md…) is a KB service file, not a concept:
	// the write path refuses it with its own error, which is the right message.
	if okf.IsReserved(path.Base(f.destPath)) && !f.promoted {
		return false
	}
	base := filepath.Join(dataRoot, filepath.FromSlash(string(f.destID)))
	for _, p := range []string{base + ".md", filepath.Join(base, "index.md")} {
		if _, err := os.Lstat(p); err == nil {
			return true
		}
	}
	return false
}

// hasMDExt and trimMDExt are the one place the ".md" suffix is read: the source
// filter is case-insensitive, so every later step must be too (a file named
// Upper.MD was imported with the slug "upper-md" and its links never resolved).
func hasMDExt(name string) bool { return strings.HasSuffix(strings.ToLower(name), ".md") }

func trimMDExt(name string) string {
	if hasMDExt(name) {
		return name[:len(name)-len(".md")]
	}
	return name
}

// importMaxFileSize is the largest source file import reads: ten times the
// body size concept_read guards, so a regular note never reaches it.
const importMaxFileSize = 10 * okf.ConceptReadSizeGuard

// stringSliceFlag implements flag.Value, accumulating one entry per
// occurrence of a repeatable flag (used by --map).
type stringSliceFlag []string

func (s *stringSliceFlag) String() string { return strings.Join(*s, ",") }
func (s *stringSliceFlag) Set(v string) error {
	*s = append(*s, v)
	return nil
}

// importMapEntry is one --map <srcdir>=<map> entry, normalized: from is
// a clean forward-slash path relative to --source ("." for the source root
// itself), to is the destination map[/expanded concept] with no leading/
// trailing slash.
type importMapEntry struct{ from, to string }

// parseImportMap parses and normalizes every --map flag occurrence.
func parseImportMap(raw []string) ([]importMapEntry, error) {
	var out []importMapEntry
	for _, r := range raw {
		idx := strings.Index(r, "=")
		if idx < 0 {
			return nil, fmt.Errorf("invalid --map %q: expected <srcdir>=<map>", r)
		}
		fromRaw := strings.TrimSpace(r[:idx])
		toRaw := strings.TrimSpace(r[idx+1:])
		if fromRaw == "" || toRaw == "" {
			return nil, fmt.Errorf("invalid --map %q: expected <srcdir>=<map>", r)
		}
		from := path.Clean(filepath.ToSlash(fromRaw))
		to := strings.Trim(filepath.ToSlash(toRaw), "/")
		// With prefix semantics a duplicate is ambiguous, and it used to be
		// silently overwritten by the later entry — which mis-files documents
		// (D162).
		for _, prev := range out {
			if prev.from == from {
				return nil, fmt.Errorf("invalid --map %q: duplicate source directory %q (already mapped to %q)", r, from, prev.to)
			}
		}
		out = append(out, importMapEntry{from: from, to: to})
	}
	return out, nil
}

// mapDepth is a --map source path's segment count, "." counting as zero so the
// source root sorts last and acts as the catch-all.
func mapDepth(from string) int {
	if from == "." || from == "" {
		return 0
	}
	return len(strings.Split(from, "/"))
}

// mapPrefixCovers reports whether a --map entry covers a source directory,
// comparing at SEGMENT boundaries so "a/b" covers "a/b/c" but not "a/bc". Same
// rule internal/lint's pathHasPrefix applies to the machine_path allow-list; the
// two live in different packages for good reason and are kept consistent by hand.
func mapPrefixCovers(from, dir string) bool {
	if from == "." || from == "" {
		return true
	}
	if dir == from {
		return true
	}
	return strings.HasPrefix(dir, from+"/")
}

// importFile is one planned import: the source path (relative to --source,
// forward-slash, with .md) and its destination concept ID.
type importFile struct {
	srcRel   string
	destID   okf.ConceptID
	destPath string // data-root-relative path actually written, including .md
	promoted bool
}

// importPlan is the full result of walking --source and resolving the
// destination-map mapping, before any write happens — the same plan is
// printed by --dry-run and executed by applyImportPlan.
type importPlan struct {
	files []importFile
	// attribution records which flag produced each destination, so --dry-run can
	// answer "why did this file go there" (D162).
	attribution map[string]string
	skipped     []string // non-.md files found under --source, for the summary count
	maps        []string // destination map names, one per map touched by the plan
}

// buildImportPlanWithOptions walks source for .md files (skipping hidden
// directories), resolves each file's destination map via mapping (falling back
// to defaultMap), and derives a destination concept ID per file,
// de-duplicating slug collisions within the same destination directory.
// Returns an explicit error if any source directory containing .md files has
// neither a --map entry nor a --default-map to fall back to.
//
// With dirAsConcept it also promotes source directories containing an
// index.md (or, when absent, README.md) into expanded concepts.
func buildImportPlanWithOptions(source string, mapping []importMapEntry, defaultMap string, dirAsConcept bool) (*importPlan, error) {
	source = filepath.Clean(source)

	var mdFiles []string
	var skipped []string

	walkErr := filepath.WalkDir(source, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if p == source {
			return nil
		}
		name := d.Name()
		if d.IsDir() {
			if strings.HasPrefix(name, ".") {
				return filepath.SkipDir
			}
			return nil
		}
		rel, relErr := filepath.Rel(source, p)
		if relErr != nil {
			return relErr
		}
		rel = filepath.ToSlash(rel)
		if strings.HasSuffix(strings.ToLower(name), ".md") {
			// A link is not imported: its target may sit anywhere on the
			// machine, outside the corpus --source names.
			if d.Type()&fs.ModeSymlink != 0 {
				fmt.Fprintf(os.Stderr, "skipped %s: symbolic link\n", rel)
				skipped = append(skipped, rel)
				return nil
			}
			if info, infoErr := d.Info(); infoErr == nil && info.Size() > importMaxFileSize {
				fmt.Fprintf(os.Stderr, "skipped %s: %d bytes exceeds the %d byte limit per file\n", rel, info.Size(), importMaxFileSize)
				skipped = append(skipped, rel)
				return nil
			}
			mdFiles = append(mdFiles, rel)
		} else {
			skipped = append(skipped, rel)
		}
		return nil
	})
	if walkErr != nil {
		return nil, fmt.Errorf("import: walk %s: %w", source, walkErr)
	}
	sort.Strings(mdFiles)

	// Longest-prefix matching, with exact match as its degenerate case (D162): a
	// corpus with 58 source directories needed 58 flags, because the lookup was
	// keyed on the exact path.Dir(rel) with no prefix semantics — leaving only the
	// choice between one map for everything (--default-map) and one flag per
	// directory, with nothing in between, which is exactly where a real corpus
	// lives.
	ordered := append([]importMapEntry(nil), mapping...)
	sort.Slice(ordered, func(i, j int) bool {
		li, lj := mapDepth(ordered[i].from), mapDepth(ordered[j].from)
		if li != lj {
			return li > lj
		}
		if len(ordered[i].from) != len(ordered[j].from) {
			return len(ordered[i].from) > len(ordered[j].from)
		}
		return ordered[i].from < ordered[j].from
	})

	destDirFor := map[string]string{}
	unmapped := map[string]bool{}
	usedMap := map[string]bool{}
	attribution := map[string]string{}
	for _, rel := range mdFiles {
		srcDir := path.Dir(rel)
		if _, done := destDirFor[srcDir]; done {
			continue
		}
		matched := false
		for _, m := range ordered {
			if mapPrefixCovers(m.from, srcDir) {
				destDirFor[srcDir] = m.to
				attribution[srcDir] = "--map " + m.from + "=" + m.to
				usedMap[m.from] = true
				matched = true
				break
			}
		}
		if matched {
			continue
		}
		if defaultMap != "" {
			destDirFor[srcDir] = defaultMap
			attribution[srcDir] = "--default-map " + defaultMap
			usedMap["\x00default"] = true
			continue
		}
		unmapped[srcDir] = true
	}
	// A --map that matched nothing is a typo that would otherwise fall through to
	// --default-map silently.
	for _, m := range mapping {
		if !usedMap[m.from] {
			fmt.Fprintf(os.Stderr, "warning: --map %s=%s matched no source directory\n", m.from, m.to)
		}
	}
	if defaultMap != "" && !usedMap["\x00default"] {
		fmt.Fprintf(os.Stderr, "warning: --default-map %s matched no source directory\n", defaultMap)
	}
	if len(unmapped) > 0 {
		var dirs []string
		for d := range unmapped {
			dirs = append(dirs, d)
		}
		sort.Strings(dirs)
		return nil, fmt.Errorf("unmapped source directory/ies (add --map <srcdir>=<map> or a --default-map): %s",
			strings.Join(dirs, ", "))
	}

	promotedIndex := map[string]string{}
	if dirAsConcept {
		for _, rel := range mdFiles {
			dir := path.Dir(rel)
			switch {
			case strings.EqualFold(path.Base(rel), "index.md"):
				promotedIndex[dir] = rel // index.md takes precedence over README.md
			case strings.EqualFold(path.Base(rel), "README.md"):
				if _, already := promotedIndex[dir]; !already {
					promotedIndex[dir] = rel
				}
			}
		}
	}

	plan := &importPlan{skipped: skipped, attribution: attribution}
	mapNames := map[string]bool{}
	used := map[string]bool{}    // every destPath handed out so far, suffixed ones included
	dupCount := map[string]int{} // base destPath -> last -N suffix tried for it
	for _, rel := range mdFiles {
		destDir := destDirFor[path.Dir(rel)]
		mapNames[strings.Split(destDir, "/")[0]] = true
		var destID, destPath string
		promoted := false
		if indexRel, ok := promotedIndex[path.Dir(rel)]; ok {
			concept := path.Join(destDir, slugify(importSourceDirName(source, path.Dir(rel))))
			if rel == indexRel {
				destID, destPath, promoted = concept, path.Join(concept, "index.md"), true
			} else {
				destID = path.Join(concept, slugify(trimMDExt(path.Base(rel))))
				destPath = destID + ".md"
			}
		} else {
			destID = path.Join(destDir, slugify(trimMDExt(path.Base(rel))))
			destPath = destID + ".md"
		}
		if used[destPath] {
			// A source already named foo-bar-2.md owns that candidate: loop until
			// one is free, so no two entries share a destination.
			base := destPath
			n := dupCount[base]
			if n < 1 {
				n = 1
			}
			for {
				n++
				candID := fmt.Sprintf("%s-%d", destID, n)
				candPath := candID + ".md"
				if promoted {
					candPath = path.Join(candID, "index.md")
				}
				if !used[candPath] {
					destID, destPath = candID, candPath
					break
				}
			}
			dupCount[base] = n
		}
		used[destPath] = true
		plan.files = append(plan.files, importFile{srcRel: rel, destID: okf.ConceptID(destID), destPath: destPath, promoted: promoted})
	}
	for name := range mapNames {
		plan.maps = append(plan.maps, name)
	}
	sort.Strings(plan.maps)
	return plan, nil
}

func importSourceDirName(source, dir string) string {
	if dir == "." {
		return filepath.Base(source)
	}
	return path.Base(dir)
}

// printImportPlan renders the --dry-run output: one "source -> dest" line
// per planned file plus a summary count.
func printImportPlan(plan *importPlan, exists func(importFile) bool, overwrite bool) {
	collisions := 0
	for _, f := range plan.files {
		note := ""
		if exists != nil && exists(f) {
			if overwrite {
				note = " (exists: would be overwritten)"
			} else {
				note = " (exists: would be skipped, --overwrite replaces it)"
				collisions++
			}
		}
		if f.promoted {
			fmt.Printf("[dry-run] promote %s -> %s%s\n", f.srcRel, f.destPath, note)
		} else {
			fmt.Printf("[dry-run] %s -> %s%s\n", f.srcRel, f.destPath, note)
		}
	}
	// Which flag produced each destination, so a dry run answers "why did this
	// file go there" — the check an operator needs now that a --map covers a whole
	// subtree (D162).
	if len(plan.attribution) > 0 {
		dirs := make([]string, 0, len(plan.attribution))
		for d := range plan.attribution {
			dirs = append(dirs, d)
		}
		sort.Strings(dirs)
		for _, d := range dirs {
			fmt.Printf("[dry-run] %s/ ← %s\n", d, plan.attribution[d])
		}
	}
	fmt.Printf("would import: %d, skipped: %d\n", len(plan.files)-collisions, len(plan.skipped)+collisions)
}

// applyImportPlan executes plan against k: for every planned file, it reads
// the source content, completes its frontmatter (prepareFrontmatter),
// rewrites relative markdown links to the new layout (rewriteMarkdownLinks —
// wiki-links are left untouched, D72/D74), and writes it via
// kb.WriteConcept. A concept that already exists in the KB is left as it is
// (counted in existing) unless overwrite: a second import after curation must
// not destroy the curation. A per-file error is reported and counted, not fatal
// to the rest of the batch.
func applyImportPlan(k *kb.KB, plan *importPlan, source string, overwrite bool) (imported, errored, existing int, writtenPaths []string) {
	moveMap := make(map[string]string, len(plan.files))
	for _, f := range plan.files {
		moveMap[trimMDExt(f.srcRel)] = f.destPath
	}

	for _, f := range plan.files {
		if !overwrite && importTargetExists(k.DataRoot(), f) {
			fmt.Fprintf(os.Stderr, "skipped %s: %s already exists (--overwrite replaces it)\n", f.srcRel, f.destID)
			existing++
			continue
		}
		abs := filepath.Join(source, filepath.FromSlash(f.srcRel))
		data, err := os.ReadFile(abs)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error: read %s: %v\n", f.srcRel, err)
			errored++
			continue
		}

		fmRaw, body, hasFM := okf.SplitFrontmatter(string(data))
		fallbackTitle := trimMDExt(path.Base(f.srcRel))
		frontmatter, err := prepareFrontmatter(fmRaw, hasFM, body, fallbackTitle)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error: %s: %v\n", f.srcRel, err)
			errored++
			continue
		}

		newBody := rewriteMarkdownLinks(body, f.srcRel, f.destPath, moveMap)

		var writeErr error
		if f.promoted {
			_, writeErr = k.WriteExpandedConcept(f.destID, frontmatter, newBody, "")
		} else {
			_, writeErr = k.WriteConcept(f.destID, frontmatter, newBody, "")
		}
		if writeErr != nil {
			fmt.Fprintf(os.Stderr, "Error: write %s: %v\n", f.destID, writeErr)
			errored++
			continue
		}
		fmt.Printf("imported %s -> %s.md\n", f.srcRel, f.destID)
		imported++
		writtenPaths = append(writtenPaths, filepath.ToSlash(filepath.Join("data", f.destPath)))
	}
	return imported, errored, existing, writtenPaths
}

// createImportMaps creates the standard scaffold for every destination map
// absent from the KB before import. Existing maps, including legacy implicit
// directories, are left untouched.
func createImportMaps(k *kb.KB, plan *importPlan) ([]string, error) {
	var paths []string
	for _, name := range plan.maps {
		mapAbs := filepath.Join(k.DataRoot(), name)
		info, err := os.Stat(mapAbs)
		if err == nil {
			if !info.IsDir() {
				return nil, fmt.Errorf("destination map %q is not a directory", name)
			}
			continue
		}
		if !os.IsNotExist(err) {
			return nil, fmt.Errorf("stat destination map %q: %w", name, err)
		}
		if err := k.CreateMap(name, name, "map", nil); err != nil {
			return nil, err
		}
		for _, scaffold := range []string{"_map.md", "index.md", "log.md"} {
			paths = append(paths, filepath.ToSlash(filepath.Join("data", name, scaffold)))
		}
	}
	return paths, nil
}

// firstH1Re matches a level-1 markdown heading line.
var firstH1Re = regexp.MustCompile(`(?m)^#[ \t]+(.+?)[ \t]*$`)

// prepareFrontmatter parses fmRaw (if hasFM) and returns a frontmatter with
// title/type/status completed for any field that was missing — an existing
// value for any of these is never overwritten (D74: "preserve, adding only
// the missing fields"). title falls back to the first H1 in body, then to
// fallbackTitle (the source filename without extension). type has no
// equivalent in the source spec text but is required by kb.WriteConcept, so
// a generic "Note" default is synthesized when absent (documented deviation,
// see D74). status defaults to "imported" (the D74 WP1 lint anchor) only when
// absent: a source that already has a status keeps it and stays out of the
// imported_draft lint.
func prepareFrontmatter(fmRaw string, hasFM bool, body string, fallbackTitle string) (*okf.Frontmatter, error) {
	raw := ""
	if hasFM {
		raw = fmRaw
	}
	frontmatter, err := okf.ParseFrontmatter(raw)
	if err != nil {
		return nil, fmt.Errorf("parse existing frontmatter: %w", err)
	}

	if _, ok := frontmatter.Get("title"); !ok {
		title := fallbackTitle
		if m := firstH1Re.FindStringSubmatch(body); m != nil {
			title = strings.TrimSpace(m[1])
		}
		frontmatter.Set("title", title)
	}
	if _, ok := frontmatter.Get("type"); !ok {
		frontmatter.Set("type", "Note")
	}
	if _, ok := frontmatter.Get("status"); !ok {
		frontmatter.Set("status", "imported")
	}
	return frontmatter, nil
}

// importMDLinkRe matches markdown links [text](href), mirroring kb's
// (unexported) mdLinkRe.
var importMDLinkRe = regexp.MustCompile(`\[((?:[^\[\]]|\[[^\[\]]*\])*)\]\(([^)]+)\)`)

// rewriteMarkdownLinks rewrites, in body, every relative markdown link whose
// resolved target (relative to srcRel's own directory) is a key in moveMap,
// to a new relative path from destID's own directory. Absolute URLs,
// fragment-only links and mailto: links are left untouched, as are links
// with no match in moveMap (best-effort, broken_link is the safety net).
// Wiki-links [[...]] are not touched at all here — D74/D72 keep them as-is.
func rewriteMarkdownLinks(body, srcRel, destPath string, moveMap map[string]string) string {
	baseDir := path.Dir(srcRel)
	newBaseDir := path.Dir(destPath)

	return importMDLinkRe.ReplaceAllStringFunc(body, func(match string) string {
		sub := importMDLinkRe.FindStringSubmatch(match)
		text, href := sub[1], sub[2]
		if strings.Contains(href, "://") || strings.HasPrefix(href, "#") || strings.HasPrefix(href, "mailto:") {
			return match
		}

		pathPart, frag := href, ""
		if idx := strings.Index(href, "#"); idx >= 0 {
			pathPart, frag = href[:idx], href[idx:]
		}
		if pathPart == "" {
			return match
		}

		pathPartMd := pathPart
		if !hasMDExt(pathPartMd) {
			pathPartMd += ".md"
		}

		resolved := path.Clean(path.Join(baseDir, pathPartMd))
		if strings.HasPrefix(resolved, "..") {
			return match
		}

		targetKey := trimMDExt(resolved)
		newTarget, ok := moveMap[targetKey]
		if !ok {
			return match
		}

		newHref := kb.RelLink(newBaseDir, newTarget) + frag
		return "[" + text + "](" + newHref + ")"
	})
}

// slugify converts an arbitrary source filename (without extension) into a
// kebab-case concept-ID segment (okf.PathToID requires lowercase
// letters/digits/hyphens/dots/underscores): lowercased, any run of other
// characters collapsed to a single hyphen, leading/trailing hyphens trimmed.
// Falls back to "concept" if nothing alphanumeric survives.
func slugify(name string) string {
	var b strings.Builder
	lastDash := true // avoid a leading hyphen
	for _, r := range strings.ToLower(name) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
			lastDash = false
		default:
			if !lastDash {
				b.WriteByte('-')
				lastDash = true
			}
		}
	}
	slug := strings.TrimRight(b.String(), "-")
	if slug == "" {
		return "concept"
	}
	return slug
}
