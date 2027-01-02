import { changeKind, journalMap, journalShape, mostWorked, parseJournal, rowAuthors, shownReasons, shownToken } from "./activity";

describe("changeKind", () => {
  it("tells the reader's changes from the server's upkeep", () => {
    expect(changeKind({ change: "added", ops: ["concept_write: a/b"] })).toBe("new");
    expect(changeKind({ change: "modified", ops: ["concept_patch: a/b"] })).toBe("edited");
    expect(changeKind({ change: "modified", ops: ["auto-repair (background)"] })).toBe("maintenance");
    // Upkeep on top of a real edit is still an edit.
    expect(changeKind({ change: "modified", ops: ["auto-repair (background)", "concept_write: a/b"] })).toBe("edited");
    expect(changeKind({ change: "moved", ops: ["concept_move"] })).toBe("reorganised");
    expect(changeKind({ change: "deleted", ops: [] })).toBe("reorganised");
    // Created in the window and edited since: still new to the reader.
    expect(changeKind({ change: "modified", ops: ["concept_patch: a/b"], added: true })).toBe("new");
    // An edit made outside the server carries no op: it is still an edit.
    expect(changeKind({ change: "modified", ops: [] })).toBe("edited");
    // The server's last_edit_at outweighs ops truncated to five.
    expect(
      changeKind({ change: "modified", ops: ["auto-repair (background)"], last_edit_at: "2026-01-01T00:00:00Z" }),
    ).toBe("edited");
  });
});

describe("shownToken", () => {
  // AC-K103-11, AC-K103-13
  it("gives the token only when it adds something to the author", () => {
    expect(shownToken("Service Account", "user:ada")).toBe("user:ada");
    expect(shownToken("Service Account", undefined)).toBeUndefined();
    expect(shownToken("Service Account", "")).toBeUndefined();
    expect(shownToken("person-a", "person-a")).toBeUndefined();
    expect(shownToken("Service Account", "local-admin")).toBeUndefined();
    expect(shownToken("surveyor/ops/w-1", "surveyor-token")).toBeUndefined();
  });
});

describe("shownReasons", () => {
  it("drops upkeep reasons unless they are all there is", () => {
    expect(shownReasons({ reasons: ["auto-repair (background)", "incident 7 follow-up"] })).toEqual([
      "incident 7 follow-up",
    ]);
    expect(shownReasons({ reasons: ["auto-repair (background)"] })).toEqual(["auto-repair (background)"]);
  });
});

describe("mostWorked", () => {
  it("names the concept with the most content operations, upkeep aside", () => {
    const best = mostWorked([
      {
        id: "a",
        change: "modified",
        ops: ["auto-repair (background)", "auto-repair (background)", "auto-repair (background)"],
      },
      { id: "b", change: "modified", ops: ["concept_write: b", "concept_patch: b"] },
      { id: "c", change: "added", ops: ["concept_write: c"] },
    ]);
    expect(best?.change.id).toBe("b");
    expect(best?.count).toBe(2);
    expect(mostWorked([{ id: "a", change: "modified", ops: ["auto-repair (background)"] }])).toBeNull();
  });
});

describe("parseJournal", () => {
  it("splits on the timestamp headings and keeps the body's lines", () => {
    const text =
      "## 2026-10-21T06:57:15Z\n\nauto-repair (background)\n\nduplicate_link: 2\nrepeated_link: 11\n\n\n## 2026-10-12T08:22:46Z\n\nAnalysis done.\n";
    expect(parseJournal(text)).toEqual([
      { at: "2026-10-21T06:57:15Z", body: "auto-repair (background)\n\nduplicate_link: 2\nrepeated_link: 11" },
      { at: "2026-10-12T08:22:46Z", body: "Analysis done." },
    ]);
  });

  it("keeps text before the first heading as an entry without a time", () => {
    expect(parseJournal("preamble\n## 2026-10-01T10:00:00Z\nbody")).toEqual([
      { at: null, body: "preamble" },
      { at: "2026-10-01T10:00:00Z", body: "body" },
    ]);
  });

  it("keeps a heading that is not a date inside its entry", () => {
    expect(parseJournal("## 2026-10-01T10:00:00Z\nsummary\n## Details\nmore")).toEqual([
      { at: "2026-10-01T10:00:00Z", body: "summary\n## Details\nmore" },
    ]);
  });

  it("returns nothing for an empty tail", () => {
    expect(parseJournal("\n\n")).toEqual([]);
  });
});

describe("journalShape", () => {
  it("reads a recorded tool call as one muted line", () => {
    expect(journalShape("concept_patch: infra/alpha")).toEqual({
      kind: "tool",
      tool: "concept_patch",
      target: "infra/alpha",
    });
  });

  it("reads anything else as a note, the first line its lead", () => {
    expect(journalShape("Merged the plan.\n\nSecond paragraph.")).toEqual({
      kind: "note",
      lead: "Merged the plan.",
      details: "Second paragraph.",
    });
    // A tool-looking line with more words is a note.
    expect(journalShape("concept_patch: infra/alpha and more").kind).toBe("note");
  });

  it("drops the date an agent opens with, since the day heading says it", () => {
    expect(journalShape("2026-10-01 — Rolled out\nbody")).toEqual({
      kind: "note",
      lead: "Rolled out",
      details: "body",
    });
    expect(
      journalShape("2026-10-01 (UTC) - Rolled out").kind === "note" && journalShape("2026-10-01 (UTC) - Rolled out"),
    ).toMatchObject({
      lead: "Rolled out",
    });
  });
});

describe("journalMap", () => {
  const maps = new Set(["infra", "notes"]);

  it("is the Map of the first concept ID the entry names", () => {
    expect(journalMap("concept_patch: notes/gamma", maps)).toBe("notes");
    expect(journalMap("Moved infra/a, then notes/b", maps)).toBe("infra");
  });

  it("skips a slash that is not a concept of a Map, and a path inside a URL", () => {
    expect(journalMap("and/or then notes/b", maps)).toBe("notes");
    expect(journalMap("see https://example.com/infra/x", maps)).toBeNull();
    expect(journalMap("nothing to name", maps)).toBeNull();
  });
});

describe("rowAuthors", () => {
  const sv = "surveyor/team-a/w-1";
  it("names the author of the row's time and the others apart", () => {
    expect(rowAuthors({ authors: ["ann", "bob"], last_author: "bob" })).toEqual({ by: ["bob"], also: ["ann"] });
  });
  it("names every author when the server sends no last_author", () => {
    expect(rowAuthors({ authors: ["ann", "bob"] })).toEqual({ by: ["ann", "bob"], also: [] });
  });
  it("keeps the Surveyor as the author on the Surveyor tab, which shows it", () => {
    expect(rowAuthors({ authors: [sv, "bob"], last_author: sv })).toEqual({ by: [sv], also: ["bob"] });
  });
  it("names nobody for the time when the people tab has dropped its author", () => {
    expect(rowAuthors({ authors: ["bob"], last_author: sv })).toEqual({ by: [], also: ["bob"] });
  });
});
