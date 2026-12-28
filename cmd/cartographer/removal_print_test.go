package main

import (
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/provisioning"
)

// AC-three-small-guards-15
func TestPrintRemovalCopiesAndMisplacedEntries(t *testing.T) {
	var out strings.Builder
	edited := provisioning.EditedCopy{Kind: "skill", Name: "x", Reason: "remove", Dir: "d", Files: 1}
	unrecorded := edited
	unrecorded.Unrecorded = true
	planned, plannedUnrecorded := edited, unrecorded
	planned.Planned, plannedUnrecorded.Planned = true, true
	printEditedCopies(&out, "claude", []provisioning.EditedCopy{edited, unrecorded, planned, plannedUnrecorded}, nil, nil)
	want := "[claude] kept a copy of your edits to skill/x in d before removing them\n" +
		"[claude] kept a copy of skill/x in d before removing it (what was installed is not recorded)\n" +
		"[claude] would keep a copy of your edits to skill/x before removing them\n" +
		"[claude] would keep a copy of skill/x before removing it (what was installed is not recorded)\n"
	if out.String() != want {
		t.Errorf("got %q, want %q", out.String(), want)
	}
	got := droppedEntryMessage(provisioning.DroppedEntry{Provider: "claude", Kind: "skill", Name: "x", Path: "notes/todo.txt", Misplaced: true})
	if want := "lockfile entry skill/x of claude ignored: path notes/todo.txt is not where Cartographer puts that skill; the file is left alone"; got != want {
		t.Errorf("got %q", got)
	}
}
