package main

// Naming the KBs added below a mounted tree since it was last listed, for
// `status`. It reads the clones only: no network, and nothing is mounted.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/BeppeTemp/cartographer/internal/config"
	"github.com/BeppeTemp/cartographer/internal/gitx"
	"github.com/BeppeTemp/cartographer/internal/kb"
	"github.com/BeppeTemp/cartographer/internal/kbregistry"
)

// treeAddition is what one root has that is new.
type treeAddition struct {
	Root    string   `json:"root"`
	KBs     []string `json:"kbs"`
	Command string   `json:"command,omitempty"`
}

func (a treeAddition) line() string {
	names := make([]string, 0, 5)
	for _, n := range a.KBs[:min(len(a.KBs), 5)] {
		names = append(names, show(n))
	}
	list := strings.Join(names, ", ")
	if len(a.KBs) > len(names) {
		list += ", …"
	}
	line := fmt.Sprintf("%d KB(s) added below %s and not mounted: %s", len(a.KBs), show(a.Root), list)
	if a.Command != "" {
		line += " — see them with: " + a.Command
	}
	return line
}

// treeAdditions walks, from each KB of the local server that has the record of
// a tree, the `contains` of the mounted clones as last fetched: a KB neither
// mounted nor in the record is new. A read that fails says nothing.
func treeAdditions() []treeAddition {
	dataDir, _ := doctorServerDirsFn()
	entries, err := os.ReadDir(dataDir)
	if err != nil {
		return nil
	}
	var roots []string
	dirs := map[string]string{}
	for _, e := range entries {
		dir := filepath.Join(dataDir, e.Name())
		if !e.IsDir() || strings.HasPrefix(e.Name(), ".") || !isKBDir(dir) {
			continue
		}
		dirs[e.Name()] = dir
		// Looked for in the file first: a machine with no tree starts no git.
		section, _, _ := strings.Cut(treeRecordKey, ".")
		if text, err := os.ReadFile(filepath.Join(dir, ".git", "config")); err == nil && bytes.Contains(text, []byte("["+section+"]")) {
			roots = append(roots, e.Name())
		}
	}
	if len(roots) == 0 {
		return nil
	}
	cfg := &config.Config{}
	if configPath, _ := serverConfigFile(""); configPath != "" {
		if loaded, err := config.Load(configPath); err == nil {
			cfg = loaded
		}
	}
	mounted, _, err := localKBs(dataDir, cfg)
	if err != nil {
		return nil
	}
	for _, spec := range cfg.KBs {
		if spec.Path != "" {
			dirs[resolveKBName(spec, spec.Path)] = spec.Path
		}
	}
	var out []treeAddition
	for _, root := range roots {
		if a := treeAdditionsOf(root, dirs, mounted); len(a.KBs) > 0 {
			out = append(out, a)
		}
	}
	return out
}

func treeAdditionsOf(root string, dirs, mounted map[string]string) treeAddition {
	a := treeAddition{Root: root}
	record, err := gitx.LocalConfig(dirs[root], treeRecordKey)
	var keys []string
	if err != nil || json.Unmarshal([]byte(record), &keys) != nil {
		return a
	}
	origin, err := gitx.LocalConfig(dirs[root], "remote.origin.url")
	if err != nil {
		return a
	}
	rules, err := kbregistry.NewTreeRoot(origin)
	if err != nil {
		return a
	}
	key, err := kbregistry.RemoteKey(origin)
	if err != nil {
		return a
	}
	recorded, seen := map[string]bool{}, map[string]bool{key: true}
	for _, k := range keys {
		recorded[k] = true
	}
	type level struct {
		dir   string
		depth int
	}
	queue := []level{{dirs[root], 0}}
	for len(queue) > 0 {
		at := queue[0]
		queue = queue[1:]
		text, exists, err := gitx.ShowFileIfExists(at.dir, "refs/remotes/origin/HEAD", kb.SettingsFile)
		if err != nil || !exists {
			continue
		}
		settings, _, err := kb.ParseSettings([]byte(text))
		if err != nil {
			continue
		}
		raws := settings.ContainedAsWritten()
		for i, rel := range settings.Contained() {
			if i >= len(raws) {
				break
			}
			// The same node, key and limits as the walk that wrote the record.
			child := newTreeNode(rules, rel, raws[i], "", at.depth+1)
			if seen[child.key] || child.depth > treeMaxDepth || len(seen) >= treeMaxKBs {
				continue
			}
			seen[child.key] = true
			if child.state == treeNotAccepted {
				continue
			}
			local, ok := mounted[child.key]
			if !ok && !recorded[child.key] {
				a.KBs = append(a.KBs, child.name)
			}
			// The command does not read below a KB outside the group, so what
			// it contains would never be recorded.
			if ok && child.state != treeOutside && dirs[local] != "" {
				queue = append(queue, level{dirs[local], child.depth})
			}
		}
	}
	a.Command = treeCommand(origin)
	return a
}
