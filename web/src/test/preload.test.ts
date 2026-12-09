import { beforeEach, describe, expect, it, vi } from "vitest";
import { preloadFor } from "../lib/preload";

// setup.ts replaces the scene with a stub; count the imports of it here.
const loaded = vi.hoisted(() => ({ n: 0 }));
vi.mock("../lib/graph3d/scene", () => {
  loaded.n++;
  return {};
});

describe("preloadFor", () => {
  beforeEach(() => {
    loaded.n = 0;
    vi.resetModules();
  });

  it("loads the scene chunk when the panel is the atlas", async () => {
    const { preloadFor: fresh } = await import("../lib/preload");
    fresh("atlas");
    await vi.waitFor(() => expect(loaded.n).toBe(1));
  });

  it("loads nothing for another panel", async () => {
    const { preloadFor: fresh } = await import("../lib/preload");
    fresh("work");
    fresh("secrets");
    await new Promise((r) => setTimeout(r, 20));
    expect(loaded.n).toBe(0);
    expect(preloadFor).toBeTypeOf("function");
  });
});
