import { describe, expect, it } from "vitest";
import { stripComments } from "./markdownsource";

describe("stripComments", () => {
  // AC-gate-steadier-5
  it.each([
    ["no comment", "<b>a</b>"],
    ["one comment", "a<!-- x -->b"],
    ["two comments", "a<!-- x -->b<!-- y -->c"],
    ["nested openings", "<!--<!-- a -->b-->"],
    ["<!-->", "a<!-->b"],
    ["<!--->", "a<!--->b"],
    ["<!--> closed later", "a<!-->b-->c"],
    ["no end", "a<!-- x"],
    ["several lines", "a\n<!-- x\ny\n-->\nb"],
  ])("equals the pattern on %s", (_, input) => {
    expect(stripComments(input)).toBe(input.replace(/<!--[\s\S]*?-->/g, ""));
  });
});
