// Command load is a hand-run load harness for one Cartographer server: it
// generates N throwaway KBs, starts the built binary on them with a throwaway
// HOME, drives /mcp/routed over HTTP and samples the process. It is run by
// hand on the build host, never in CI, and imports nothing from internal/.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "load:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: load gen|probe [flags]")
	}
	switch args[0] {
	case "gen":
		_, err := cmdGen(args[1:])
		return err
	case "probe":
		return cmdProbe(args[1:])
	}
	return fmt.Errorf("unknown command %q (gen, probe)", args[0])
}

func genFlags(fs *flag.FlagSet) *GenConfig {
	c := DefaultGenConfig()
	fs.IntVar(&c.KBs, "kbs", c.KBs, "number of KBs")
	fs.IntVar(&c.ConceptsMin, "concepts-min", c.ConceptsMin, "fewest concepts per KB")
	fs.IntVar(&c.ConceptsMax, "concepts-max", c.ConceptsMax, "most concepts per KB")
	fs.StringVar(&c.Root, "root", "", "root directory (default: a new temp dir, printed)")
	fs.Int64Var(&c.Seed, "seed", c.Seed, "seed of the content")
	fs.Float64Var(&c.RemoteShare, "remote-share", c.RemoteShare, "fraction of KBs with a local bare origin")
	fs.Float64Var(&c.InstructionsShare, "instructions-share", c.InstructionsShare, "fraction of KBs with an instructions.md of 1-4 KiB")
	fs.IntVar(&c.Workers, "workers", c.Workers, "parallel KB builds")
	return &c
}

func cmdGen(args []string) (*Layout, error) {
	fs := flag.NewFlagSet("gen", flag.ContinueOnError)
	cfg := genFlags(fs)
	if err := fs.Parse(args); err != nil {
		return nil, err
	}
	l, err := Generate(*cfg)
	if err != nil {
		return nil, err
	}
	fmt.Printf("root:   %s\ndata:   %s\nconfig: %s\nkbs:    %d\n", l.Root, l.Data, l.Config, len(l.KBs))
	return l, nil
}

// cmdProbe generates KBs, starts the binary, and prints the figures of one
// pass: startup, initialize with and without provisioning, the first
// kb_status, RSS. It is the check of the harness itself; phase A builds on it.
func cmdProbe(args []string) error {
	fs := flag.NewFlagSet("probe", flag.ContinueOnError)
	cfg := genFlags(fs)
	bin := fs.String("bin", "bin/cartographer", "the built binary (make build)")
	wait := fs.Duration("timeout", 10*time.Minute, "how long to wait for the server to be ready")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if _, err := os.Stat(*bin); err != nil {
		return fmt.Errorf("binary %s not found: run make build first (%v)", *bin, err)
	}
	l, err := Generate(*cfg)
	if err != nil {
		return err
	}
	fmt.Printf("root: %s\n", l.Root)
	r := &Runner{Bin: *bin, Config: l.Config, Home: l.Home, LogPath: filepath.Join(l.Root, "server.log"),
		Base: "http://" + l.Addr, Token: l.Token}
	if err := r.Start(); err != nil {
		return err
	}
	defer r.Stop()
	s := &Sampler{PID: r.PID()}
	s.Start(context.Background())
	ctx, cancel := context.WithTimeout(context.Background(), *wait)
	defer cancel()
	t, err := r.WaitReady(ctx)
	if err != nil {
		return err
	}
	fmt.Printf("first answer: %v  ready: %v\n", t.FirstAnswer, t.Ready)
	c := &Client{Base: r.Base, Token: l.Token}
	for _, prov := range []bool{false, true} {
		sz, err := c.Initialize(ctx, prov)
		if err != nil {
			return err
		}
		fmt.Printf("initialize provisioned=%v: instructions %d B, response %d B, %v\n", prov, sz.Instructions, sz.Response, sz.Latency)
	}
	tl, err := c.ToolsList(ctx)
	if err != nil {
		return err
	}
	fmt.Printf("tools/list: %d B\n", tl.Bytes)
	rep := &Report{}
	for _, kb := range l.KBs {
		a, err := c.KBStatus(ctx, kb.Name)
		if err != nil {
			return err
		}
		rep.Observe("kb_status", a.Latency)
	}
	sm := rep.Summary("kb_status")
	peak, cpu := Peak(s.Stop())
	fmt.Printf("kb_status first pass: p50 %v p99 %v max %v; peak RSS %d MiB, CPU %v\n", sm.P50, sm.P99, sm.Max, peak/1024, cpu)
	return nil
}
