package main

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"math"
	mrand "math/rand"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"gopkg.in/yaml.v3"
)

// GenConfig is what the generator is asked for. Every field but Root has a
// default (see DefaultGenConfig); Root empty means a new temp dir.
type GenConfig struct {
	Root              string
	KBs               int
	ConceptsMin       int
	ConceptsMax       int
	Seed              int64
	RemoteShare       float64 // fraction of KBs with a local bare origin
	InstructionsShare float64 // fraction of KBs with an instructions.md of 1-4 KiB
	Workers           int
}

// DefaultGenConfig is the base case of the plan: 200-2000 concepts per KB,
// 30% with a local bare origin, 10% with an instructions.md, a pool of 8.
func DefaultGenConfig() GenConfig {
	return GenConfig{KBs: 10, ConceptsMin: 200, ConceptsMax: 2000, Seed: 1,
		RemoteShare: 0.3, InstructionsShare: 0.1, Workers: 8}
}

// KBInfo describes one generated KB.
type KBInfo struct {
	Name         string
	Dir          string
	Concepts     int
	Remote       string // local bare repository path, "" when none
	Instructions int    // bytes of instructions.md, 0 when none
}

// Layout is everything one generation wrote, under Root.
type Layout struct {
	Root   string
	Data   string
	Home   string
	Config string // <root>/server.yaml
	Addr   string // loopback host:port the config listens on
	Token  string
	KBs    []KBInfo
}

// mapNames are the maps every generated KB carries; the concepts are split
// evenly between them.
var mapNames = []string{"alpha", "beta", "gamma", "delta", "epsilon"}

const defaultServerPort = 39273

// Generate writes N throwaway KBs and a server config under one root. It
// never reads the caller's home or environment beyond PATH (for git).
func Generate(cfg GenConfig) (*Layout, error) {
	if cfg.KBs < 1 {
		return nil, fmt.Errorf("kbs must be at least 1")
	}
	if cfg.ConceptsMin < len(mapNames) || cfg.ConceptsMax < cfg.ConceptsMin {
		return nil, fmt.Errorf("concepts range %d-%d: min must be at least %d and max not below min", cfg.ConceptsMin, cfg.ConceptsMax, len(mapNames))
	}
	if cfg.RemoteShare < 0 || cfg.RemoteShare > 1 || cfg.InstructionsShare < 0 || cfg.InstructionsShare > 1 {
		return nil, fmt.Errorf("remote-share and instructions-share must be between 0 and 1")
	}
	if cfg.Workers < 1 {
		cfg.Workers = 8
	}
	root := cfg.Root
	if root == "" {
		d, err := os.MkdirTemp("", "cartographer-load-")
		if err != nil {
			return nil, err
		}
		root = d
	}
	root, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	l := &Layout{Root: root, Data: filepath.Join(root, "data"), Home: filepath.Join(root, "home"),
		Config: filepath.Join(root, "server.yaml")}
	remotes := filepath.Join(root, "remotes")
	for _, d := range []string{l.Data, l.Home, remotes} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return nil, err
		}
	}
	l.KBs = planKBs(cfg, l.Data, remotes)

	var wg sync.WaitGroup
	sem := make(chan struct{}, cfg.Workers)
	errs := make([]error, len(l.KBs))
	for i := range l.KBs {
		wg.Add(1)
		sem <- struct{}{}
		go func(i int) {
			defer wg.Done()
			defer func() { <-sem }()
			errs[i] = writeKB(cfg.Seed, i, l.KBs[i], l.Home)
		}(i)
	}
	wg.Wait()
	for i, e := range errs {
		if e != nil {
			return nil, fmt.Errorf("%s: %w", l.KBs[i].Name, e)
		}
	}

	if l.Addr, err = freeAddr(); err != nil {
		return nil, err
	}
	tok := make([]byte, 16)
	if _, err := rand.Read(tok); err != nil {
		return nil, err
	}
	l.Token = hex.EncodeToString(tok)
	return l, writeServerConfig(l)
}

// planKBs fixes, from the seed alone, which KB has how many concepts, a
// remote and an instructions.md: the plan never depends on scheduling.
func planKBs(cfg GenConfig, data, remotes string) []KBInfo {
	pick := mrand.New(mrand.NewSource(cfg.Seed))
	withRemote := chosen(pick, cfg.KBs, cfg.RemoteShare)
	withInstr := chosen(pick, cfg.KBs, cfg.InstructionsShare)
	kbs := make([]KBInfo, cfg.KBs)
	for i := range kbs {
		name := fmt.Sprintf("kb-%04d", i+1)
		rng := kbRand(cfg.Seed, i)
		kbs[i] = KBInfo{Name: name, Dir: filepath.Join(data, name),
			Concepts: cfg.ConceptsMin + rng.Intn(cfg.ConceptsMax-cfg.ConceptsMin+1)}
		if withRemote[i] {
			kbs[i].Remote = filepath.Join(remotes, name+".git")
		}
		if withInstr[i] {
			kbs[i].Instructions = 1024 + rng.Intn(3*1024+1)
		}
	}
	return kbs
}

// chosen marks round(share*n) of n indices, picked by the seeded generator.
func chosen(r *mrand.Rand, n int, share float64) []bool {
	out := make([]bool, n)
	for _, i := range r.Perm(n)[:int(math.Round(share*float64(n)))] {
		out[i] = true
	}
	return out
}

func kbRand(seed int64, i int) *mrand.Rand {
	return mrand.New(mrand.NewSource(seed*1_000_003 + int64(i) + 1))
}

var words = strings.Fields("river stone cloud lantern harbor meadow copper window orchard signal " +
	"ladder compass ember valley thread anchor mirror timber harvest lagoon saddle quartz pebble " +
	"meridian ribbon summit canyon willow beacon cobalt thimble furnace glacier hollow juniper")

func sentence(rng *mrand.Rand, n int) string {
	w := make([]string, n)
	for i := range w {
		w[i] = words[rng.Intn(len(words))]
	}
	s := strings.Join(w, " ")
	return strings.ToUpper(s[:1]) + s[1:] + "."
}

// writeKB writes one KB's files and makes it a git repository with exactly
// one commit (and a local bare origin when the plan says so).
func writeKB(seed int64, i int, kb KBInfo, home string) error {
	rng := kbRand(seed, i)
	files := map[string]string{
		"data/index.md":  "---\ntype: Index\ntitle: " + kb.Name + "\n---\n# " + kb.Name + "\n\nKB initialized.\n",
		"data/log.md":    "# Log\n\n",
		".gitattributes": "data/log.md merge=union\n",
	}
	if kb.Instructions > 0 {
		var b strings.Builder
		b.WriteString("# How to use this KB\n\n")
		for b.Len() < kb.Instructions {
			b.WriteString("- " + sentence(rng, 12) + "\n")
		}
		files["instructions.md"] = b.String()[:kb.Instructions-1] + "\n"
	}
	per := make([]int, len(mapNames))
	for p := 0; p < kb.Concepts; p++ {
		per[p%len(mapNames)]++
	}
	for m, name := range mapNames {
		title := strings.ToUpper(name[:1]) + name[1:]
		files["data/"+name+"/_map.md"] = "---\ntype: Map\ntitle: " + title + "\ndescription: Pages about " + name + ".\nkind: map\n---\n\n# " + title + "\n"
		var idx strings.Builder
		idx.WriteString("---\ntype: Index\ntitle: " + title + "\n---\n\n# " + title + "\n\n")
		for p := 1; p <= per[m]; p++ {
			id := fmt.Sprintf("%s/page-%04d", name, p)
			var body strings.Builder
			fmt.Fprintf(&body, "---\ntype: Entity\ntitle: %s page %04d\ndescription: %s\nstatus: active\ntags: [%s]\n---\n\n# %s page %04d\n\n",
				title, p, sentence(rng, 6), words[rng.Intn(len(words))], title, p)
			for para := 3 + rng.Intn(4); para > 0; para-- {
				body.WriteString(sentence(rng, 30+rng.Intn(30)) + " " + sentence(rng, 20) + "\n\n")
			}
			for l := 2 + rng.Intn(2); l > 0; l-- {
				tm := rng.Intn(len(mapNames))
				fmt.Fprintf(&body, "See [[%s/page-%04d]].\n", mapNames[tm], 1+rng.Intn(per[tm]))
			}
			files["data/"+id+".md"] = body.String()
			fmt.Fprintf(&idx, "- [[%s]] — %s page %04d\n", id, title, p)
		}
		files["data/"+name+"/index.md"] = idx.String()
	}
	names := make([]string, 0, len(files))
	for n := range files {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		p := filepath.Join(kb.Dir, filepath.FromSlash(n))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(p, []byte(files[n]), 0o644); err != nil {
			return err
		}
	}
	return initRepo(kb, home)
}

// gitEnv is the environment of every git the generator runs: no global or
// system config, the throwaway HOME, a fixed identity and fixed dates.
func gitEnv(home string) []string {
	env := []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home,
		"GIT_CONFIG_GLOBAL=" + os.DevNull, "GIT_CONFIG_SYSTEM=" + os.DevNull,
		"GIT_AUTHOR_NAME=Load Harness", "GIT_AUTHOR_EMAIL=load@example.com",
		"GIT_COMMITTER_NAME=Load Harness", "GIT_COMMITTER_EMAIL=load@example.com",
		"GIT_AUTHOR_DATE=2026-01-01T00:00:00Z", "GIT_COMMITTER_DATE=2026-01-01T00:00:00Z"}
	if v := os.Getenv("SystemRoot"); v != "" {
		env = append(env, "SystemRoot="+v)
	}
	return env
}

func git(dir string, env []string, args ...string) error {
	cmd := exec.Command("git", args...)
	cmd.Dir, cmd.Env = dir, env
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("git %s: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return nil
}

func initRepo(kb KBInfo, home string) error {
	env := gitEnv(home)
	if err := git(kb.Dir, env, "init", "-q", "-b", "main"); err != nil {
		return err
	}
	// Local runtime state is excluded like `kb create` does, never versioned.
	ex := filepath.Join(kb.Dir, ".git", "info", "exclude")
	if err := os.MkdirAll(filepath.Dir(ex), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(ex, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	_, werr := f.WriteString(".cartographer/\n.cartographer.lock\n")
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr != nil {
		return werr
	}
	if err := git(kb.Dir, env, "add", "-A"); err != nil {
		return err
	}
	if err := git(kb.Dir, env, "commit", "-q", "--no-verify", "-m", "init: KB initialized"); err != nil {
		return err
	}
	if kb.Remote == "" {
		return nil
	}
	if err := git(filepath.Dir(kb.Remote), env, "init", "-q", "--bare", "-b", "main", kb.Remote); err != nil {
		return err
	}
	if err := git(kb.Dir, env, "remote", "add", "origin", kb.Remote); err != nil {
		return err
	}
	return git(kb.Dir, env, "push", "-q", "-u", "origin", "main")
}

// freeAddr returns a loopback address on a free port other than the default.
func freeAddr() (string, error) {
	for {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			return "", err
		}
		addr := ln.Addr().(*net.TCPAddr)
		ln.Close()
		if addr.Port != defaultServerPort {
			return addr.String(), nil
		}
	}
}

// writeServerConfig writes <root>/server.yaml: the data dir, a loopback
// address, auth on with one admin token. maintenance.auto_repair stays at its
// default (the measure is of default settings); update_check is off so the
// server contacts nothing.
func writeServerConfig(l *Layout) error {
	doc := map[string]any{
		"http":         l.Addr,
		"data":         l.Data,
		"update_check": false,
		"auth": map[string]any{
			"mode":   "on",
			"tokens": []map[string]any{{"token": l.Token}},
		},
	}
	b, err := yaml.Marshal(doc)
	if err != nil {
		return err
	}
	return os.WriteFile(l.Config, b, 0o600)
}
