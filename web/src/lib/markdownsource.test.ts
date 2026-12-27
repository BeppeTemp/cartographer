import { describe, expect, it } from "vitest";
import { stripComments } from "./markdownsource";

describe("stripComments", () => {
  // AC-gate-steadier-5
  // AC-explicit-byte-escape-2
  it.each([
    ["no comment", "<b>a</b>", "<b>a</b>"],
    ["one comment", "a<!-- x -->b", "ab"],
    ["two comments", "a<!-- x -->b<!-- y -->c", "abc"],
    ["nested openings", "<!--<!-- a -->b-->", "b-->"],
    ["<!-->", "a<!-->b", "a<!-->b"],
    ["<!--->", "a<!--->b", "a<!--->b"],
    ["<!--> closed later", "a<!-->b-->c", "ac"],
    ["no end", "a<!-- x", "a<!-- x"],
    ["several lines", "a\n<!-- x\ny\n-->\nb", "a\n\nb"],
  ])("drops the closed comments: %s", (_, input, want) => {
    expect(stripComments(input)).toBe(want);
  });
});
