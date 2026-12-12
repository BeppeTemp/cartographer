package mcpserver

import (
	"encoding/json"
	"sort"
	"strings"
	"unicode"

	"github.com/BeppeTemp/cartographer/internal/auth"
	"github.com/BeppeTemp/cartographer/internal/hooks"
	"github.com/BeppeTemp/cartographer/internal/kb"
	"github.com/BeppeTemp/cartographer/internal/okf"
	"github.com/BeppeTemp/cartographer/internal/sops"
)

// secretListEntry is one concept that declares secrets. Invalid is set, and
// nothing else but the id, when the declaration does not parse (secret_resolve
// resolves nothing for it either). Authority and Decryptable are pointers so an
// invalid entry carries neither, and Decryptable is absent when the caller may
// not learn it.
type secretListEntry struct {
	ID          string            `json:"id"`
	Invalid     bool              `json:"invalid,omitempty"`
	Names       []string          `json:"names,omitempty"`
	Targets     map[string]string `json:"targets,omitempty"`
	Source      string            `json:"source,omitempty"`
	Authority   *bool             `json:"authority,omitempty"`
	Decryptable *bool             `json:"decryptable,omitempty"`
}

func boolRef(b bool) *bool { return &b }

// toolSecretList lists the concepts that declare secrets. It shows each caller
// what concept_read shows that caller for secret_refs and secrets_source (the
// names, where they point, the legacy file) and never a value: it reads concept
// frontmatter and the clear sops block of the files it names, and never runs
// sops nor decrypts (D2770).
func toolSecretList(k *kb.KB) Tool {
	return Tool{Name: "secret_list", Description: "Lists the concepts that declare secrets: names, targets, authority, decryptable. Never values. used_by=<file[#/ptr]|hook:p/n#key> lists who cites it.", ReadOnly: true, InputSchema: json.RawMessage(`{"type":"object","properties":{"used_by":{"type":"string","description":"secrets/<file>.sops.yaml[#/pointer] or hook:<plugin>/<name>#<key>"}}}`), Handler: func(ctx requestContext, args json.RawMessage) (ToolResult, error) {
		var p struct {
			UsedBy *string `json:"used_by"`
		}
		if len(args) > 0 {
			if err := json.Unmarshal(args, &p); err != nil {
				return errorResult("invalid params: " + err.Error()), nil
			}
		}
		if p.UsedBy != nil {
			return secretUsedBy(ctx, k, *p.UsedBy)
		}
		authority := auth.PrincipalFromContext(ctx).Policy.AllowsSecrets(kbName(k))
		reg := hookRegistryFrom(ctx)
		decryptable := fileDecryptability(k)
		concepts, legacy := []secretListEntry{}, []secretListEntry{}
		err := k.WalkConceptPaths(func(id okf.ConceptID, _, content string) error {
			fmRaw, _, _ := okf.SplitFrontmatter(content)
			fm, perr := okf.ParseFrontmatter(fmRaw)
			if perr != nil {
				return nil
			}
			// Same precedence as resolveFrontmatterSecrets: secret_refs wins.
			if raw, ok := fm.Get("secret_refs"); ok {
				concepts = append(concepts, secretListConcept(string(id), raw, reg, authority, decryptable))
			} else if raw, ok := fm.Get("secrets_source"); ok {
				legacy = append(legacy, secretListLegacy(string(id), raw, authority, decryptable))
			}
			return nil
		})
		if err != nil {
			return errorResult("secret_list: the KB cannot be read"), nil
		}
		sort.Slice(concepts, func(i, j int) bool { return concepts[i].ID < concepts[j].ID })
		sort.Slice(legacy, func(i, j int) bool { return legacy[i].ID < legacy[j].ID })
		return jsonResult(map[string]any{"concepts": concepts, "legacy": legacy}), nil
	}}
}

func secretListConcept(id string, raw any, reg *hooks.Registry, authority bool, decryptable func(string) bool) secretListEntry {
	// Only a caller with authority learns which resolvers the server has
	// configured: for the others a configured and an unconfigured hook parse alike.
	refs, hookRefs, err := parseSecretRefsJudging(raw, reg, authority)
	if err != nil {
		return secretListEntry{ID: id, Invalid: true}
	}
	names := declaredNames(refs, hookRefs)
	sort.Strings(names)
	e := secretListEntry{ID: id, Names: names, Targets: declaredTargets(refs, hookRefs), Authority: boolRef(authority)}
	// Whether a file is decryptable reveals its existence and state: for a
	// caller with authority only.
	if !authority {
		return e
	}
	ok := true
	for _, r := range refs {
		ok = ok && decryptable(r.SOPSFile)
	}
	e.Decryptable = boolRef(ok)
	return e
}

func secretListLegacy(id string, raw any, authority bool, decryptable func(string) bool) secretListEntry {
	sources, ok := secretsSources(raw)
	if !ok {
		return secretListEntry{ID: id, Invalid: true}
	}
	e := secretListEntry{ID: id, Source: strings.Join(sources, ", "), Authority: boolRef(authority)}
	if authority {
		all := true
		for _, s := range sources {
			all = all && decryptable(s)
		}
		e.Decryptable = boolRef(all)
	}
	return e
}

// fileDecryptability answers, once per file per call, whether the KB's age key
// is one of the recipients the file's clear sops block records. No key, an
// absent file, a symlink, a file over the read cap and unreadable metadata are
// all false, with no text of the cause (the relPathErr rule).
func fileDecryptability(k *kb.KB) func(string) bool {
	keyFile := k.SopsAgeKey()
	seen := map[string]bool{}
	return func(file string) bool {
		if v, ok := seen[file]; ok {
			return v
		}
		v := keyFile != "" && sops.HoldsRecipient(keyFile, sops.FileRecipients(k.Root, file))
		seen[file] = v
		return v
	}
}

// errUsedByTarget is the one answer to a used_by that does not validate: the
// expected form, never the text the caller typed (R178).
const errUsedByTarget = "used_by: expected secrets/<file>.sops.yaml[#/pointer] or hook:<plugin>/<name>#<key>"

// usedByTarget is a validated used_by: a file with an optional pointer, or a
// hook and its key.
type usedByTarget struct {
	file, pointer string
	hook, key     string
}

func (t usedByTarget) canonical() string {
	if t.hook != "" {
		return hooks.SecretRefPrefix + t.hook + "#" + t.key
	}
	if t.pointer != "" {
		return t.file + "#" + t.pointer
	}
	return t.file
}

// parseUsedBy validates the argument by the grammar of a secret_refs entry
// (isSecretsPath, a pointer starting with "/", the hook key rules) before
// anything is read.
func parseUsedBy(s string) (usedByTarget, bool) {
	head, rest, hasRest := strings.Cut(s, "#")
	if strings.HasPrefix(head, hooks.SecretRefPrefix) {
		hook := strings.TrimPrefix(head, hooks.SecretRefPrefix)
		plugin, name, ok := strings.Cut(hook, "/")
		if !hasRest || !ok || plugin == "" || name == "" || strings.Contains(name, "/") || len(hook) > maxSecretHookKey || strings.IndexFunc(hook, func(r rune) bool { return !unicode.IsPrint(r) || unicode.IsSpace(r) }) >= 0 || !validHookKey(rest) {
			return usedByTarget{}, false
		}
		return usedByTarget{hook: hook, key: rest}, true
	}
	if !isSecretsPath(head) || !validHookKey(head) {
		return usedByTarget{}, false
	}
	// The pointer holds what a secret_refs entry may: printable, bounded, as the
	// hook key (it is echoed and audited once it validates).
	if hasRest && (!strings.HasPrefix(rest, "/") || !validHookKey(rest)) {
		return usedByTarget{}, false
	}
	return usedByTarget{file: head, pointer: rest}, true
}

// secretUsedBy answers which concepts cite a secret file, pointer or hook key.
// It reads concept frontmatter only: it never stats, opens or decrypts a file
// under secrets/, so an absent file, an uncited file and an uncited pointer
// answer the same empty list and the call tells a caller nothing the pages do
// not. A concept whose declaration does not parse is left out (as for the
// listing). The audit records the validated, canonical target and nothing of a
// refused one.
func secretUsedBy(ctx requestContext, k *kb.KB, arg string) (ToolResult, error) {
	t, ok := parseUsedBy(arg)
	if !ok {
		return errorResult(errUsedByTarget), nil
	}
	// The match reads the declaration as written: whether a resolver is configured
	// (which the listing shows a caller with authority as invalid) changes neither
	// the answer nor who gets it.
	reg := hookRegistryFrom(ctx)
	ids := []string{}
	err := k.WalkConceptPaths(func(id okf.ConceptID, _, content string) error {
		fmRaw, _, _ := okf.SplitFrontmatter(content)
		fm, perr := okf.ParseFrontmatter(fmRaw)
		if perr != nil {
			return nil
		}
		cited := false
		if raw, has := fm.Get("secret_refs"); has {
			refs, hookRefs, err := parseSecretRefsJudging(raw, reg, false)
			if err != nil {
				return nil
			}
			for _, r := range refs {
				cited = cited || (t.hook == "" && r.SOPSFile == t.file && (t.pointer == "" || r.SOPSKey == t.pointer))
			}
			for _, r := range hookRefs {
				cited = cited || (t.hook != "" && r.Hook == t.hook && r.Key == t.key)
			}
		} else if raw, has := fm.Get("secrets_source"); has && t.hook == "" && t.pointer == "" {
			if sources, ok := secretsSources(raw); ok {
				for _, s := range sources {
					cited = cited || s == t.file
				}
			}
		}
		if cited {
			ids = append(ids, string(id))
		}
		return nil
	})
	if err != nil {
		return errorResult("secret_list: the KB cannot be read"), nil
	}
	sort.Strings(ids)
	return withResultAudit(jsonResult(map[string]any{"used_by": t.canonical(), "concepts": ids}), map[string]string{"used_by": t.canonical()}), nil
}
