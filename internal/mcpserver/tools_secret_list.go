package mcpserver

import (
	"encoding/json"
	"sort"
	"strings"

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
	return Tool{Name: "secret_list", Description: "Lists the concepts that declare secrets: names, targets, authority, decryptable. Never values.", ReadOnly: true, InputSchema: json.RawMessage(`{"type":"object","properties":{}}`), Handler: func(ctx requestContext, args json.RawMessage) (ToolResult, error) {
		if len(args) > 0 {
			var p map[string]json.RawMessage
			if err := json.Unmarshal(args, &p); err != nil {
				return errorResult("invalid params: " + err.Error()), nil
			}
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
	refs, hookRefs, err := parseSecretRefs(raw, reg)
	if err != nil {
		return secretListEntry{ID: id, Invalid: true}
	}
	names := declaredNames(refs, hookRefs)
	sort.Strings(names)
	e := secretListEntry{ID: id, Names: names, Targets: declaredTargets(refs, hookRefs), Authority: boolRef(authority)}
	// A hook reference parsed, so its resolver is configured: which resolvers the
	// server has is for a caller with authority only.
	if len(hookRefs) > 0 && !authority {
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
	all := true
	for _, s := range sources {
		all = all && decryptable(s)
	}
	return secretListEntry{ID: id, Source: strings.Join(sources, ", "), Authority: boolRef(authority), Decryptable: boolRef(all)}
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
