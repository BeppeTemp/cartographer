// Command load is a hand-run load harness for one Cartographer server: it
// generates N throwaway KBs, starts the built binary on them with a throwaway
// HOME, drives /mcp/routed over HTTP and samples the process. It is run by
// hand on the build host, never in CI, and imports nothing from internal/.
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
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
		return fmt.Errorf("usage: load gen|probe|phase-a [flags]")
	}
	switch args[0] {
	case "gen":
		_, err := cmdGen(args[1:])
		return err
	case "probe":
		return cmdProbe(args[1:])
	case "phase-a":
		return phaseAMain(args[1:], realDeps(), os.Stdout)
	}
	return fmt.Errorf("unknown command %q (gen, probe, phase-a)", args[0])
}

func genFlags(fs *flag.FlagSet, withKBs bool) *GenConfig {
	c := DefaultGenConfig()
	if withKBs {
		fs.IntVar(&c.KBs, "kbs", c.KBs, "number of KBs")
	}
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
	cfg := genFlags(fs, true)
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
	cfg := genFlags(fs, true)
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

// phaseAMain is `load phase-a`: for each N it generates, starts, measures and
// writes the report. It prints numbers and states no threshold; the exit code
// is 0 whenever it measured.
func phaseAMain(args []string, d deps, stdout io.Writer) error {
	fs := flag.NewFlagSet("phase-a", flag.ContinueOnError)
	cfg := genFlags(fs, false)
	kbs := fs.String("kbs", "50,100,300", "comma-separated numbers of KBs")
	bin := fs.String("bin", "bin/cartographer", "the built binary (make build; the harness never builds)")
	out := fs.String("out", "load-report", "directory of report.md, report.json and the server logs")
	quick := fs.Bool("quick", false, "N=20 only, 5 s wait instead of 90 s: a check of the harness itself")
	early := fs.Duration("wait-early", 5*time.Second, "first /health checkpoint, after ready")
	late := fs.Duration("wait-late", 90*time.Second, "second /health checkpoint, after ready (past the startup repairs)")
	keep := fs.Bool("keep", false, "keep each N's KBs on disk")
	timeout := fs.Duration("timeout", 30*time.Minute, "how long to wait for the server to be ready")
	if err := fs.Parse(args); err != nil {
		return err
	}
	// Absolute: connect and sync run with the throwaway home as their directory.
	if abs, err := filepath.Abs(*bin); err == nil {
		*bin = abs
	}
	o := PhaseOptions{Bin: *bin, Out: *out, Gen: *cfg, WaitEarly: *early, WaitLate: *late, Keep: *keep, Timeout: *timeout}
	if *quick {
		o.KBs, o.WaitEarly, o.WaitLate = []int{20}, time.Second, 5*time.Second
	} else {
		for _, s := range strings.Split(*kbs, ",") {
			n, err := strconv.Atoi(strings.TrimSpace(s))
			if err != nil || n < 1 {
				return fmt.Errorf("-kbs %q: %q is not a positive number", *kbs, s)
			}
			o.KBs = append(o.KBs, n)
		}
	}
	if o.WaitLate < o.WaitEarly {
		return fmt.Errorf("-wait-late must not be below -wait-early")
	}
	res, err := RunPhaseA(context.Background(), o, d, func(s string) { fmt.Fprintln(stdout, s) })
	if err != nil {
		return err
	}
	fmt.Fprint(stdout, "\n"+RenderMarkdown(res))
	fmt.Fprintf(stdout, "\nreport: %s, %s\n", filepath.Join(o.Out, "report.md"), filepath.Join(o.Out, "report.json"))
	return nil
}
