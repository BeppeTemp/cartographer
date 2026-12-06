package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func sampleResult() *Result {
	return &Result{Version: "v-test", Host: Host{CPUs: 8, MemoryMiB: 16384},
		Settings: map[string]string{"seed": "1"},
		Runs: []Figures{{KBs: 50, FirstAnswer: 120 * time.Millisecond, Ready: 4 * time.Second,
			HealthEarly: Health{AnonCold: 2 * time.Millisecond, AnonWarm: time.Millisecond, TokenCold: 3 * time.Second, TokenWarm: 800 * time.Millisecond},
			HealthLate:  Health{AnonCold: 2 * time.Millisecond, AnonWarm: time.Millisecond, TokenCold: 40 * time.Millisecond, TokenWarm: 30 * time.Millisecond},
			InitBytes:   9000, InitProvBytes: 700, InitResponseBytes: 9200, ToolsListBytes: 38000, ManagedBlockBytes: 5100,
			KBStatusFirst:   Summary{N: 50, P50: 50 * time.Millisecond, P95: 90 * time.Millisecond, P99: 120 * time.Millisecond, Max: 130 * time.Millisecond},
			KBStatusWarmP50: 5 * time.Millisecond, RSSBeforeKB: 100 * 1024, RSSAfterKB: 300 * 1024, PeakRSSKB: 320 * 1024, CPU: 12 * time.Second},
			{KBs: 100, ManagedBlockBytes: -1, ManagedBlockNote: "connect failed"}}}
}

// AC-load-harness-6: given measured figures, the report writes a Markdown
// table with one row per N and the columns named in the plan, and a JSON file
// of the same numbers with the binary's version and the host's CPU and memory.
func TestReport_TableAndJSON(t *testing.T) {
	res := sampleResult()
	md := RenderMarkdown(res)
	for _, want := range []string{"startup first answer", "startup ready", "/health early", "/health late",
		"initialize B |", "initialize B provisioned", "managed block B", "first kb_status p50", "first kb_status p99",
		"RSS before / after", "peak RSS", "| 50 | 120 ms | 4.0 s |", "| 5100 |", "| 9000 | 700 | 38000 |",
		"3.0 s / 800 ms", "N=100 managed block not measured: connect failed", "v-test", "8 CPUs, 16384 MiB"} {
		if !strings.Contains(md, want) {
			t.Errorf("table lacks %q:\n%s", want, md)
		}
	}
	rows := 0
	for _, l := range strings.Split(md, "\n") {
		if strings.HasPrefix(l, "| 50 |") || strings.HasPrefix(l, "| 100 |") {
			rows++
		}
	}
	if rows != 2 {
		t.Errorf("%d rows, want one per N", rows)
	}
	dir := t.TempDir()
	if err := WriteReport(dir, res); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "report.json"))
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Version string `json:"binary_version"`
		Host    Host   `json:"host"`
		Runs    []struct {
			KBs        int                `json:"kbs"`
			Init       int                `json:"initialize_instructions_bytes"`
			Block      int                `json:"managed_block_bytes"`
			PeakRSSMiB int                `json:"peak_rss_mib"`
			Status     map[string]float64 `json:"kb_status_first_ms"`
		} `json:"runs"`
	}
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if got.Version != "v-test" || got.Host.CPUs != 8 || got.Host.MemoryMiB != 16384 || len(got.Runs) != 2 ||
		got.Runs[0].Init != 9000 || got.Runs[0].Block != 5100 || got.Runs[0].PeakRSSMiB != 320 ||
		got.Runs[0].Status["p99"] != 120 || got.Runs[1].Block != -1 {
		t.Errorf("json %+v", got)
	}
	if _, err := os.Stat(filepath.Join(dir, "report.md")); err != nil {
		t.Error(err)
	}
}

func fakeDeps(srvURL string) deps {
	return deps{
		start: func(ctx context.Context, o PhaseOptions, l *Layout) (*server, error) {
			return &server{Base: srvURL, Token: l.Token, PID: os.Getpid(),
				Timings: Timings{FirstAnswer: time.Millisecond, Ready: 2 * time.Millisecond}, Stop: func() {}}, nil
		},
		managedBlock: func(context.Context, PhaseOptions, *Layout, *server) (int, string) { return 321, "" },
		version:      func(string) string { return "v-fake" },
		wait:         func(context.Context, time.Duration) {},
	}
}

func fakeServer() *httptest.Server {
	f := &fakeMCP{}
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/health" {
			_, _ = w.Write([]byte(`{"status":"ok"}`))
			return
		}
		f.handler(w, r)
	}))
}

// -quick against a fake server writes both files.
func TestPhaseA_QuickAgainstAFakeServer(t *testing.T) {
	srv := fakeServer()
	defer srv.Close()
	out := filepath.Join(t.TempDir(), "out")
	var stdout bytes.Buffer
	err := phaseAMain([]string{"-quick", "-bin", os.Args[0], "-out", out, "-concepts-min", "5", "-concepts-max", "5"},
		fakeDeps(srv.URL), &stdout)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"report.md", "report.json"} {
		if _, err := os.Stat(filepath.Join(out, f)); err != nil {
			t.Error(err)
		}
	}
	raw, _ := os.ReadFile(filepath.Join(out, "report.json"))
	for _, want := range []string{`"kbs": 20`, `"initialize_instructions_bytes": 112`, `"initialize_instructions_provisioned_bytes": 100`, `"managed_block_bytes": 321`, `"binary_version": "v-fake"`} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("report.json lacks %s:\n%s", want, raw)
		}
	}
	if _, err := os.Stat(filepath.Join(out, "n-20", "data")); err == nil {
		t.Error("the KBs of a finished N must be removed without -keep")
	}
}

// A missing binary stops with a clear message before anything is generated.
func TestPhaseA_MissingBinaryStopsBeforeGenerating(t *testing.T) {
	out := filepath.Join(t.TempDir(), "out")
	err := phaseAMain([]string{"-kbs", "3", "-bin", filepath.Join(t.TempDir(), "absent"), "-out", out}, fakeDeps(""), &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "make build") {
		t.Fatalf("got %v", err)
	}
	if _, serr := os.Stat(out); serr == nil {
		t.Error("the output directory was created before the binary was checked")
	}
}

func TestPhaseA_RejectsBadKBs(t *testing.T) {
	if err := phaseAMain([]string{"-kbs", "5,x", "-bin", os.Args[0]}, fakeDeps(""), &bytes.Buffer{}); err == nil {
		t.Error("a bad -kbs list was accepted")
	}
}
