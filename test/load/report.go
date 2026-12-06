package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Host is the machine the run measured.
type Host struct {
	CPUs      int   `json:"cpus"`
	MemoryMiB int64 `json:"memory_mib"`
}

// Result is a whole phase A run: the figures per N and what they were
// measured with.
type Result struct {
	Version  string            `json:"binary_version"`
	Host     Host              `json:"host"`
	Settings map[string]string `json:"settings"`
	Runs     []Figures         `json:"-"`
}

func settingsOf(o PhaseOptions) map[string]string {
	return map[string]string{
		"kbs":                strings.Trim(fmt.Sprint(o.KBs), "[]"),
		"concepts_min":       fmt.Sprint(o.Gen.ConceptsMin),
		"concepts_max":       fmt.Sprint(o.Gen.ConceptsMax),
		"seed":               fmt.Sprint(o.Gen.Seed),
		"remote_share":       fmt.Sprint(o.Gen.RemoteShare),
		"instructions_share": fmt.Sprint(o.Gen.InstructionsShare),
		"wait_early":         o.WaitEarly.String(),
		"wait_late":          o.WaitLate.String(),
		"warm_health_calls":  fmt.Sprint(o.Warm),
	}
}

func ms(d time.Duration) float64 { return float64(d) / float64(time.Millisecond) }

type jsonRun struct {
	KBs               int                `json:"kbs"`
	FirstAnswerMs     float64            `json:"first_answer_ms"`
	ReadyMs           float64            `json:"ready_ms"`
	HealthEarlyMs     map[string]float64 `json:"health_early_ms"`
	HealthLateMs      map[string]float64 `json:"health_late_ms"`
	InitBytes         int                `json:"initialize_instructions_bytes"`
	InitProvBytes     int                `json:"initialize_instructions_provisioned_bytes"`
	InitResponseBytes int                `json:"initialize_response_bytes"`
	ToolsListBytes    int                `json:"tools_list_bytes"`
	ManagedBlockBytes int                `json:"managed_block_bytes"`
	ManagedBlockNote  string             `json:"managed_block_note,omitempty"`
	KBStatusFirstMs   map[string]float64 `json:"kb_status_first_ms"`
	KBStatusWarmP50Ms float64            `json:"kb_status_warm_p50_ms"`
	RSSBeforeMiB      int64              `json:"rss_before_kb_status_mib"`
	RSSAfterMiB       int64              `json:"rss_after_kb_status_mib"`
	PeakRSSMiB        int64              `json:"peak_rss_mib"`
	CPUSeconds        float64            `json:"cpu_seconds"`
}

func healthMap(h Health) map[string]float64 {
	return map[string]float64{"anon_cold": ms(h.AnonCold), "anon_warm": ms(h.AnonWarm),
		"token_cold": ms(h.TokenCold), "token_warm": ms(h.TokenWarm)}
}

func jsonRuns(res *Result) []jsonRun {
	var out []jsonRun
	for _, f := range res.Runs {
		out = append(out, jsonRun{KBs: f.KBs, FirstAnswerMs: ms(f.FirstAnswer), ReadyMs: ms(f.Ready),
			HealthEarlyMs: healthMap(f.HealthEarly), HealthLateMs: healthMap(f.HealthLate),
			InitBytes: f.InitBytes, InitProvBytes: f.InitProvBytes, InitResponseBytes: f.InitResponseBytes,
			ToolsListBytes: f.ToolsListBytes, ManagedBlockBytes: f.ManagedBlockBytes, ManagedBlockNote: f.ManagedBlockNote,
			KBStatusFirstMs: map[string]float64{"p50": ms(f.KBStatusFirst.P50), "p95": ms(f.KBStatusFirst.P95),
				"p99": ms(f.KBStatusFirst.P99), "max": ms(f.KBStatusFirst.Max)},
			KBStatusWarmP50Ms: ms(f.KBStatusWarmP50), RSSBeforeMiB: f.RSSBeforeKB / 1024, RSSAfterMiB: f.RSSAfterKB / 1024,
			PeakRSSMiB: f.PeakRSSKB / 1024, CPUSeconds: f.CPU.Seconds()})
	}
	return out
}

// RenderJSON is the raw numbers, the binary's version, the host and settings.
func RenderJSON(res *Result) ([]byte, error) {
	return json.MarshalIndent(struct {
		*Result
		Runs []jsonRun `json:"runs"`
	}{res, jsonRuns(res)}, "", "  ")
}

func dur(d time.Duration) string {
	if d >= time.Second {
		return fmt.Sprintf("%.1f s", d.Seconds())
	}
	return fmt.Sprintf("%.0f ms", ms(d))
}

func hc(h Health) string {
	return fmt.Sprintf("%s / %s", dur(h.AnonCold), dur(h.AnonWarm)) + " ; " + fmt.Sprintf("%s / %s", dur(h.TokenCold), dur(h.TokenWarm))
}

// RenderMarkdown is one table, a row per N. Health cells read
// "anonymous cold / warm ; token cold / warm".
func RenderMarkdown(res *Result) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# Load harness, phase A\n\nBinary: `%s`. Host: %d CPUs, %d MiB.\n\n", res.Version, res.Host.CPUs, res.Host.MemoryMiB)
	b.WriteString("| KBs | startup first answer | startup ready | /health early (anon cold/warm ; token cold/warm) | /health late (anon cold/warm ; token cold/warm) | initialize B | initialize B provisioned | tools/list B | managed block B | first kb_status p50 | first kb_status p99 | warm kb_status p50 | RSS before / after kb_status MiB | peak RSS MiB | CPU s |\n")
	b.WriteString("|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|\n")
	var notes []string
	for _, f := range res.Runs {
		block := fmt.Sprint(f.ManagedBlockBytes)
		if f.ManagedBlockBytes < 0 {
			block = "n/a"
			notes = append(notes, fmt.Sprintf("N=%d managed block not measured: %s", f.KBs, f.ManagedBlockNote))
		}
		fmt.Fprintf(&b, "| %d | %s | %s | %s | %s | %d | %d | %d | %s | %s | %s | %s | %d / %d | %d | %.1f |\n",
			f.KBs, dur(f.FirstAnswer), dur(f.Ready), hc(f.HealthEarly), hc(f.HealthLate),
			f.InitBytes, f.InitProvBytes, f.ToolsListBytes, block,
			dur(f.KBStatusFirst.P50), dur(f.KBStatusFirst.P99), dur(f.KBStatusWarmP50),
			f.RSSBeforeKB/1024, f.RSSAfterKB/1024, f.PeakRSSKB/1024, f.CPU.Seconds())
	}
	for _, n := range notes {
		b.WriteString("\n" + n + "\n")
	}
	b.WriteString("\nSettings:")
	for _, k := range sortedKeys(res.Settings) {
		fmt.Fprintf(&b, " %s=%s;", k, res.Settings[k])
	}
	b.WriteString("\n")
	return b.String()
}

func sortedKeys(m map[string]string) []string {
	var k []string
	for x := range m {
		k = append(k, x)
	}
	for i := range k {
		for j := i + 1; j < len(k); j++ {
			if k[j] < k[i] {
				k[i], k[j] = k[j], k[i]
			}
		}
	}
	return k
}

// WriteReport writes report.md and report.json under out. Paths never appear
// in them: the settings name no directory.
func WriteReport(out string, res *Result) error {
	j, err := RenderJSON(res)
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(out, "report.md"), []byte(RenderMarkdown(res)), 0o644); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(out, "report.json"), j, 0o644)
}
