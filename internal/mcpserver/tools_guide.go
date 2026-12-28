package mcpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"path"
	"sort"
	"strings"

	"github.com/BeppeTemp/cartographer/internal/auth"
	"github.com/BeppeTemp/cartographer/internal/feedback"
	"github.com/BeppeTemp/cartographer/internal/kb"
	"github.com/BeppeTemp/cartographer/internal/kbregistry"
	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
	"github.com/BeppeTemp/cartographer/internal/skill"
	"github.com/BeppeTemp/cartographer/internal/skillbundle"
)

// kb_guide (D1100): how to work in a KB, through a tool, because a host with
// no Cartographer client side gives the model only tools. It writes nothing,
// takes no lock and fetches nothing: it returns text embedded in the binary and
// the KB's own files.

// guideSkillDescMax cuts a KB skill's description in the listing.
const guideSkillDescMax = 240

// gapGuide says how a gap is settled. Only kb_guide carries it: `initialize`
// is paid at every session start.
const gapGuide = "\nSettle a gap with `concept_patch`: `resolution_status: resolved` or `wontfix`, `resolution`, `resolution_date`; the `cartographer-kb-doctor` skill, if the client has it, has the steps.\n" +
	"With `origin: synthesis` add `resolution_outcome`: `confirmed` (write the proposal first), `rejected` (reason in `resolution`), `partial` (write the confirmed half; new gap for the rest, `contradiction_kind: open_question` or `missing_context`, else it blocks commits) or `unverifiable` (do not close: `status: blocked`, `waiting_on`, `review_after`).\n"

// procedurePreface precedes a procedure body. It says nothing KB-specific.
const procedurePreface = "This procedure was written for an agent that can also run commands; you are reading it through `kb_guide`. " +
	"A step that runs a `cartographer` command, a shell command, a script or a subagent needs a provisioned client or the server's host: skip it and use the tool route the step gives. " +
	"A tool the procedure names that is not in your tool list is not available to you: take the alternative the step gives, or skip the step and tell the user. " +
	"A skill it names that is not in the \"Procedures\" list is not available; a `references/<file>` it cites is read with `kb_guide`, `procedure` and `file`. " +
	"\"The operator\" is the person you are working with: put to them what it asks you to put to the operator.\n\n"

func toolKBGuide(k *kb.KB, deps Deps, fb func() feedback.Destination, registry func(context.Context) bool) Tool {
	return Tool{
		Name: "kb_guide",
		Description: "The operating guide, the procedures and the KB's skills. " +
			"procedure (ingest, conflict-resolve, import) returns its steps; file, one of its references/ files. " +
			"No arguments: the guide again plus what each Map is for. Read-only.",
		ReadOnly:    true,
		InputSchema: json.RawMessage(`{"type":"object","properties":{"procedure":{"type":"string"},"file":{"type":"string"}}}`),
		Handler: func(ctx requestContext, args json.RawMessage) (ToolResult, error) {
			var params struct {
				Procedure string `json:"procedure"`
				File      string `json:"file"`
			}
			if len(args) > 0 {
				if err := json.Unmarshal(args, &params); err != nil {
					return errorResult("invalid params: " + err.Error()), nil
				}
			}
			names := skillbundle.ProcedureNames()
			if strings.TrimSpace(params.Procedure) == "" {
				if params.File != "" {
					return errorResult("file belongs to a procedure: pass procedure too (" + strings.Join(names, ", ") + ")"), nil
				}
				text := renderKBGuide(ctx, k, deps.BundleFS, fb().Mode())
				if registry(ctx) {
					text += kbregistry.GuideText
				}
				return textResult(text), nil
			}
			if deps.BundleFS == nil {
				return errorResult("no bundled procedures on this server"), nil
			}
			p, ok := skillbundle.FindProcedure(params.Procedure)
			if !ok {
				msg := fmt.Sprintf("unknown procedure %q; available: %s", params.Procedure, strings.Join(names, ", "))
				if strings.EqualFold(strings.TrimSpace(params.Procedure), "registry") && registry(ctx) {
					msg += ". This KB is the registry: `kb_guide` without arguments says how an entry is written."
				}
				return errorResult(msg), nil
			}
			if params.File != "" {
				text, ok := p.Reference(deps.BundleFS, params.File)
				if !ok {
					return errorResult(fmt.Sprintf("%q is not a readable file of the %s procedure; %s", params.File, p.Short, referenceList(p.ReferenceFiles(deps.BundleFS)))), nil
				}
				return textResult(text), nil
			}
			body, err := p.Body(deps.BundleFS)
			if err != nil {
				return errorResult(err.Error()), nil
			}
			var sb strings.Builder
			sb.WriteString(procedurePreface)
			if p.Note != "" {
				sb.WriteString(p.Note)
				sb.WriteString("\n\n")
			}
			sb.WriteString(body)
			if refs := p.ReferenceFiles(deps.BundleFS); len(refs) > 0 {
				fmt.Fprintf(&sb, "\n\nReference files of this procedure: %s. Read one with `kb_guide` `procedure: %s` and `file`.\n", strings.Join(refs, ", "), p.Short)
			}
			return textResult(sb.String()), nil
		},
	}
}

func referenceList(refs []string) string {
	if len(refs) == 0 {
		return "it has no reference files"
	}
	return "readable files: " + strings.Join(refs, ", ")
}

// renderKBGuide is the guide of this one KB (D1097's renderer over its
// gatherer), then the procedures and, for a whole-KB reader, the KB's skills.
func renderKBGuide(ctx requestContext, k *kb.KB, bundle fs.FS, feedbackMode feedback.Mode) string {
	ctx = withContainedByIndex(ctx)
	name := kbName(k)
	var sb strings.Builder
	if g, ok := GuideKB(ctx, k, name); ok {
		// A connection that was sent the guide in `initialize` is told so; the
		// text stays whole for every kind (the D1100 fallback, #1316).
		if !isProvisioned(ctx) && sentInInitialize(ctx, k, name) {
			sb.WriteString("This is the text already sent in the `initialize` instructions.\n\n")
		}
		// Here and never in GuideKB, which `initialize` shares: g.Archives is
		// already what this caller may see.
		g.ArchiveNotes = archiveNotes(k, g.Archives)
		// #2836: a KB this request reaches read-only (readonly=, reach=)
		// is guided as read-only, whatever the token may write.
		readOnly := !writesAnyKB(ctx, []string{name}) || containsString(routedReadOnly(ctx), name)
		sb.WriteString(contract.RenderGuide([]contract.GuideKB{g}, contract.GuideOptions{
			Routed:     len(routedSetFrom(ctx)) >= 2,
			ReadOnly:   readOnly,
			CrossLinks: readableServed(ctx) >= 2,
			Relations:  anyDeclaresRelations(ctx, readableServedKBs(ctx, k), map[*kb.KB][]string{k: g.Under}),
			Procedures: procedureLines(bundle),
			Feedback:   string(feedbackMode),
		}))
		if !readOnly {
			sb.WriteString(gapGuide)
		}
	}
	if WholeVisible(ctx, k, false) {
		if lines := kbSkillLines(k); len(lines) > 0 {
			sb.WriteString("\n## This KB's skills\n\n")
			sb.WriteString("Read one with `artifact_read` `path: skills/<name>/SKILL.md`. A step that needs a CLI, a script or a subagent does not apply to a client without them.\n")
			for _, l := range lines {
				sb.WriteString(l)
			}
		}
	}
	return sb.String()
}

// archiveNotes are the description lines of the Maps in archives that have one.
func archiveNotes(k *kb.KB, archives []string) map[string]string {
	notes := map[string]string{}
	for _, a := range archives {
		if meta, err := k.ReadArchiveMeta(a); err == nil {
			if line := mapDescriptionLine(meta); line != "" {
				notes[a] = line
			}
		}
	}
	return notes
}

// sentInInitialize reports whether the guide of `initialize` carried this KB:
// the first contract.MaxGuideKBs readable KBs of the routed set in name order
// (connectionGuide's rule); a KB past them was not sent and its guide says
// nothing of it. A connection with no routed set serves one KB: always sent.
func sentInInitialize(ctx context.Context, k *kb.KB, name string) bool {
	set := routedSetFrom(ctx)
	if len(set) == 0 {
		return true
	}
	// The rendered set as connectionGuide builds it: a name the mounts no
	// longer resolve is skipped there, so it does not take a place here.
	m := k.Mounts()
	// A reach KB was named on one line, its paragraph not sent (guideReach).
	reach := guideReach(ctx, set, mountedIn(m, name))
	var readable []string
	for _, n := range set {
		if containsString(reach, n) {
			continue
		}
		if !auth.PrincipalFromContext(ctx).Policy.HasKBAccess(n, false) {
			continue
		}
		if m != nil {
			if _, ok := m.Lookup(n); !ok && n != name {
				continue
			}
		}
		readable = append(readable, n)
	}
	sort.Strings(readable)
	for i, n := range readable {
		if n == name {
			return i < contract.MaxGuideKBs
		}
	}
	return false
}

// kbSkillLines lists the KB's own skills by directory name, sorted, leaving
// out any that artifact_read would refuse.
func kbSkillLines(k *kb.KB) []string {
	skills, _ := skill.LoadAllSkills(k.Root)
	type row struct{ dir, desc string }
	var rows []row
	for _, s := range skills {
		dir := path.Base(s.DirPath)
		rel := "skills/" + dir + "/SKILL.md"
		if _, err := classifyArtifactPath(rel); err != nil {
			continue
		}
		if rejectArtifactSymlinks(k.Root, rel) != nil {
			continue
		}
		desc := strings.Join(strings.Fields(s.Description), " ")
		if r := []rune(desc); len(r) > guideSkillDescMax {
			desc = string(r[:guideSkillDescMax]) + "…"
		}
		rows = append(rows, row{dir, desc})
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].dir < rows[j].dir })
	out := make([]string, len(rows))
	for i, r := range rows {
		out[i] = fmt.Sprintf("- `%s` — %s\n", r.dir, r.desc)
	}
	return out
}

// readableServedKBs are the KBs the relations line of the guide is decided
// from, the one rule of initialize and kb_guide: the first
// contract.MaxGuideKBs readable KBs of the routed set in name order, the ones
// `initialize` gathers. A connection with no routed set serves k alone.
func readableServedKBs(ctx context.Context, k *kb.KB) []*kb.KB {
	set := append([]string(nil), routedSetFrom(ctx)...)
	m := k.Mounts()
	if len(set) == 0 || m == nil {
		return []*kb.KB{k}
	}
	sort.Strings(set)
	reach := guideReach(ctx, set, mountedIn(m, ""))
	var out []*kb.KB
	for _, name := range set {
		if len(out) >= contract.MaxGuideKBs {
			break
		}
		if containsString(reach, name) {
			continue
		}
		if !auth.PrincipalFromContext(ctx).Policy.HasKBAccess(name, false) {
			continue
		}
		if o, ok := m.Lookup(name); ok {
			out = append(out, o)
		}
	}
	return out
}

// readableServed counts the KBs of the connection's routed set the caller may
// read: what initialize decides the cross-link line of the guide from.
func readableServed(ctx context.Context) int {
	n := 0
	for _, name := range routedSetFrom(ctx) {
		if auth.PrincipalFromContext(ctx).Policy.HasKBAccess(name, false) {
			n++
		}
	}
	return n
}

// mountedIn is guideReach's mounted check over a mount table: a name resolves
// when the table does, or when it is self (the KB the call is about).
func mountedIn(m interface{ Lookup(string) (*kb.KB, bool) }, self string) func(string) bool {
	if m == nil {
		return nil
	}
	return func(n string) bool {
		_, ok := m.Lookup(n)
		return ok || (self != "" && n == self)
	}
}
