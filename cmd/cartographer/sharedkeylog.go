package main

import (
	"log"

	"github.com/BeppeTemp/cartographer/internal/kb"
	"github.com/BeppeTemp/cartographer/internal/sops"
)

// logSharedAgeKeys says at start which mounted KBs open their secrets with the
// same age identity: a note for default.age (legal, D905), a warning for
// distinct key files holding one identity. Only KBs that hold sops files count.
// It never refuses and never prints a path or a key; it is not in kb_status
// (a cross-KB count there would tell a scoped token that other KBs exist).
func logSharedAgeKeys(kbs []*kb.KB, names []string) {
	var bindings []sops.KeyBinding
	for i, k := range kbs {
		if i >= len(names) || !sops.Declared(k.Root) {
			continue
		}
		f := k.SopsAgeKey()
		if f == "" {
			continue
		}
		bindings = append(bindings, sops.KeyBinding{KB: names[i], File: f, Default: sops.IsDefaultKeyFile(f)})
	}
	for _, g := range sops.SharedKeys(bindings) {
		for i, n := range g.KBs {
			g.KBs[i] = escapeControl(n)
		}
		if g.Default {
			log.Printf("note: %s", g.Message())
		} else {
			log.Printf("warning: %s", g.Message())
		}
	}
}
