package tray

import (
	"bytes"
	"errors"
	"image/color"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/BeppeTemp/cartographer/internal/client"
	"github.com/BeppeTemp/cartographer/internal/componentproto"
	"github.com/BeppeTemp/cartographer/internal/service"
)

func failingKB(name, code string, day int) client.HealthKB {
	return client.HealthKB{Name: name, Surveyor: &client.HealthSurveyor{
		State: "failing", Code: code,
		// Noon local, so the day shown does not depend on the zone.
		Since: time.Date(2027, time.January, day, 12, 0, 0, 0, time.Local).UTC().Format(time.RFC3339),
	}}
}

func surveyorSnap(kbs ...client.HealthKB) Snapshot {
	return Classify(&client.Health{Version: "1.2.3", KBs: &kbs}, nil, service.Status{})
}

// surveyorRows are the texts and badges of the rows between the header and the
// next group.
func surveyorRows(s Snapshot) []string {
	var out []string
	for _, it := range InfoItems(s)[1:] {
		if it.Separator {
			break
		}
		out = append(out, PlainLines(it)...)
	}
	return out
}

func TestTraySurveyorWords(t *testing.T) {
	const key = "The model API refused its key. Renew the key, then run the Surveyor again."
	a := failingKB("kb-a", componentproto.AlarmAuthRefused, 9)
	b := failingKB("kb-b", "", 11)
	c := failingKB("kb-c", "", 12)
	quiet := client.HealthKB{Name: "kb-d"}
	// AC-surveyor-tray-warning-23
	for _, tc := range []struct {
		kbs  []client.HealthKB
		line string
		rows []string
	}{
		{[]client.HealthKB{a, quiet}, "Cartographer 1.2.3 — 2 KBs — Surveyor not working on kb-a",
			[]string{"Surveyor on kb-a — Failing since 9 Jan", key}},
		{[]client.HealthKB{b, a}, "Cartographer 1.2.3 — 2 KBs — Surveyor not working on 2 KBs",
			[]string{"Surveyor on kb-a — Failing since 9 Jan", key, "and 1 more KB"}},
		{[]client.HealthKB{c, b, a, quiet}, "Cartographer 1.2.3 — 4 KBs — Surveyor not working on 3 KBs",
			[]string{"Surveyor on kb-a — Failing since 9 Jan", key, "and 2 more KBs"}},
	} {
		snap := surveyorSnap(tc.kbs...)
		if got := StatusLine(snap); got != tc.line {
			t.Errorf("StatusLine = %q, want %q", got, tc.line)
		}
		if got := surveyorRows(snap); !slices.Equal(got, tc.rows) {
			t.Errorf("rows = %q, want %q", got, tc.rows)
		}
		if first := InfoItems(snap)[1]; first.Tone != ToneBusy {
			t.Errorf("tone = %v, want busy", first.Tone)
		}
	}
}

func TestTraySurveyorAbsentChangesNothing(t *testing.T) {
	// AC-surveyor-tray-warning-25
	plain := surveyorSnap(client.HealthKB{Name: "kb-a"})
	want := Snapshot{State: StateRunning, Checked: true, Version: "1.2.3", KBCount: 1, KBNames: "kb-a"}
	if plain != want {
		t.Errorf("snapshot = %+v, want %+v", plain, want)
	}
	unknown := failingKB("kb-a", "", 9)
	unknown.Surveyor.State = "late"
	if got := surveyorSnap(unknown); got != plain {
		t.Errorf("unknown state: snapshot = %+v", got)
	}
	if got := StatusLine(plain); got != "Cartographer 1.2.3 — 1 KB" {
		t.Errorf("StatusLine = %q", got)
	}
	if got := surveyorRows(plain); len(got) != 0 {
		t.Errorf("rows = %q, want none", got)
	}
}

func TestTraySurveyorSnapshotIsStableAndSafe(t *testing.T) {
	// AC-surveyor-tray-warning-27
	kb := failingKB("kb-a", "marker_code", 9)
	snap := surveyorSnap(kb)
	if again := surveyorSnap(kb); again != snap {
		t.Errorf("two probes differ: %+v / %+v", snap, again)
	}
	all := StatusLine(snap) + strings.Join(surveyorRows(snap), "\n")
	// The log is written from the snapshot, which does not keep the code.
	if snap.SurveyorCode != "" || strings.Contains(all, "marker") {
		t.Errorf("unknown code kept: %+v %q", snap, all)
	}
	kb.Surveyor.Since = "not a time"
	if got := surveyorRows(surveyorSnap(kb)); got[0] != "Surveyor on kb-a — Failing" {
		t.Errorf("rows = %q", got)
	}
}

func TestTraySurveyorAcrossServers(t *testing.T) {
	// AC-surveyor-tray-warning-26
	down := ClassifyClient(nil, errors.New("refused"), ClientTarget{ServerURL: "https://example.com/mcp"})
	failing := surveyorSnap(failingKB("kb-a", "", 9))
	for _, snaps := range [][]Snapshot{{down, failing}, {failing, down}} {
		got := worstOf(snaps)
		if got.State != StateStopped {
			t.Fatalf("state = %v, want stopped", got.State)
		}
		if rows := surveyorRows(got); len(rows) == 0 || rows[0] != "Surveyor on kb-a — Failing since 9 Jan" {
			t.Errorf("rows = %q", rows)
		}
		warn := got.SurveyorKBs > 0
		if !bytes.Equal(PNG(got.State, 32, warn), PNG(StateStopped, 32, false)) {
			t.Error("the icon is not the stopped one")
		}
	}
	both := worstOf([]Snapshot{surveyorSnap(failingKB("kb-b", "", 11)), failing})
	if both.SurveyorKBs != 2 || both.SurveyorKB != "kb-a" {
		t.Errorf("merged = %+v, want 2 KBs, kb-a the oldest", both)
	}
}

func TestRenderWarningDot(t *testing.T) {
	states := []State{StateRunning, StateStarting, StateStopped, StateNotInstalled}
	// AC-surveyor-tray-warning-24
	for _, size := range []int{16, 32, 36} {
		dot := Render(StateRunning, size, color.White, true)
		for _, st := range states {
			other := Render(st, size, color.White, false)
			changed := 0
			for y := 0; y < size; y++ {
				for x := 0; x < size; x++ {
					d := int(dot.NRGBAAt(x, y).A) - int(other.NRGBAAt(x, y).A)
					if d > 127 || d < -127 {
						changed++
					}
				}
			}
			if changed < 30 {
				t.Errorf("size %d: only %d pixels differ from %v", size, changed, st)
			}
			if st != StateRunning && !bytes.Equal(Render(st, size, color.White, true).Pix, other.Pix) {
				t.Errorf("size %d: %v draws the warning dot", size, st)
			}
		}
		px, py := int(dotX*float64(size)), int(dotY*float64(size))
		if dot.NRGBAAt(px, py).A != 255 {
			t.Errorf("size %d: the point of the mark is gone", size)
		}
	}
}
