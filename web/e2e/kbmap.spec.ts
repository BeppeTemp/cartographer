import { expect, LOCAL_URL, test, withPanelsOpen } from "./support";
import { chromium, type Page } from "@playwright/test";

// The KB map draws a hierarchy wider than most windows: every KB of a tree stays
// reachable at any width (visible, or inside the tree panel's own scroll), and no
// card is cut by an ancestor with `overflow: hidden`. The map is a stubbed answer:
// the shape is the point, not the fixture KBs.
test.use({ reducedMotion: "reduce" });
test.beforeEach(({ page }) => withPanelsOpen(page));

type Edge = { from: string; to: string };

/** A root with `children`, each with its `leaves` leaves (a name is `<parent>-<i>`). */
function hierarchy(root: string, shape: number[]): { names: string[]; contains: Edge[] } {
  const names = [root];
  const contains: Edge[] = [];
  shape.forEach((n, i) => {
    const child = `${root}-${String.fromCharCode(97 + i)}`;
    names.push(child);
    contains.push({ from: root, to: child });
    for (let j = 0; j < n; j++) {
      const leaf = `${child}-${j}`;
      names.push(leaf);
      contains.push({ from: child, to: leaf });
    }
  });
  return { names, contains };
}

async function stubMap(page: Page, shape: number[]): Promise<string[]> {
  const { names, contains } = hierarchy("hub", shape);
  // The real "atlas" stays mounted (the page around the map reads it), standalone.
  const all = [...names, "atlas"];
  const kbs = all.map((name) => ({ name, status: "normal", ready: true, artifacts: true }));
  await page.route("**/api/ui/v1/kbs", (route) => route.fulfill({ json: { kbs } }));
  await page.route("**/api/ui/v1/kb-map", (route) =>
    route.fulfill({
      json: {
        nodes: all.map((name) => ({ name, ready: true, layer: 0, concepts_total: 12 })),
        relations: [],
        contains,
        links: [],
        truncated: false,
      },
    }),
  );
  await page.route(/\/api\/ui\/v1\/kbs\/[^/]+\/lint/, (route) => route.fulfill({ json: { findings: [], count: 0, by_check: {} } }));
  await page.route(/\/api\/ui\/v1\/kbs\/[^/]+\/changes/, (route) =>
    route.fulfill({ json: { since: "7d", commit_count: 0, concepts: [] } }),
  );
  return all;
}

// A 6-child root (4, 3 and 1 leaves among them) and a wider tree of 12 leaves.
const SHAPES: Record<string, number[]> = { "real-case": [4, 3, 0, 0, 0, 1], wide: [4, 4, 4, 0, 0, 0] };

for (const [label, shape] of Object.entries(SHAPES)) {
  for (const width of [1280, 1920]) {
    test(`KB map: every KB of the ${label} hierarchy is reachable at ${width}px`, async ({ page }) => {
      await page.setViewportSize({ width, height: 900 });
      const names = await stubMap(page, shape);
      await page.goto(`${LOCAL_URL}/ui/?kb=atlas&panel=kbmap`);
      const tree = page.getByRole("list", { name: "Hierarchy of hub" });
      await expect(tree.locator(".kbmap__card")).toHaveCount(names.length - 1);
      const shots = process.env.KBMAP_SHOTS;
      if (shots) await page.screenshot({ path: `${shots}/${label}-${width}.png` });
      await expect(tree.getByText("no changes").first()).toBeVisible();

      // The page does not scroll sideways: the tree panel does, when it must.
      const overflow = await page.evaluate(() => document.documentElement.scrollWidth - window.innerWidth);
      expect(overflow, "the page itself overflows the window").toBeLessThanOrEqual(0);

      const verdict = await tree.evaluate((panel) => {
        const box = panel.getBoundingClientRect();
        const scrolls = panel.scrollWidth > panel.clientWidth + 1;
        const bad: string[] = [];
        for (const card of panel.querySelectorAll<HTMLElement>(".kbmap__card")) {
          const r = card.getBoundingClientRect();
          const name = card.querySelector(".kbmap__name")?.textContent ?? "?";
          const inViewport = r.left >= 0 && r.right <= window.innerWidth;
          // Inside the panel's box, or the panel scrolls to reach it (never cut off on the left).
          if (!inViewport && !scrolls) bad.push(`${name}: outside the window and the panel does not scroll`);
          if (r.left < box.left - 1) bad.push(`${name}: left of the panel (unreachable)`);
          if (r.right > box.right + 1 && !scrolls) bad.push(`${name}: right of the panel, which does not scroll`);
          // No ancestor below the panel clips it.
          for (let el = card.parentElement; el && el !== panel; el = el.parentElement) {
            const o = getComputedStyle(el).overflow;
            if (o !== "visible") bad.push(`${name}: clipped by ${el.className} (${o})`);
          }
        }
        return { bad, panelRight: box.right, window: window.innerWidth };
      });
      expect(verdict.bad).toEqual([]);
      expect(verdict.panelRight, "the panel is wider than the window").toBeLessThanOrEqual(verdict.window);

      // Nothing on a card is ellipsized but the KB's name, and the card is as tall as its rows.
      const cards = await tree.evaluate((panel) => {
        const cut: string[] = [];
        const heights = new Set<number>();
        let slack = 0;
        for (const card of panel.querySelectorAll<HTMLElement>(".kbmap__card")) {
          heights.add(Math.round(card.getBoundingClientRect().height));
          for (const el of card.querySelectorAll<HTMLElement>("*")) {
            if (el.classList.contains("kbmap__name")) continue;
            if (el.scrollWidth > el.clientWidth + 1 && el.clientWidth > 0) cut.push(`${el.className}: ${el.textContent}`);
          }
          const last = [...card.querySelectorAll<HTMLElement>(".kbmap__pulse")].pop()!;
          slack = Math.max(slack, card.getBoundingClientRect().bottom - last.getBoundingClientRect().bottom);
        }
        const bar = panel.querySelector(".kbmap__bar");
        return { cut, heights: [...heights], slack, emptyBar: bar?.children.length === 0 && bar.getAttribute("data-state") === "ready" };
      });
      expect(cards.cut).toEqual([]);
      expect(cards.heights).toHaveLength(1);
      expect(cards.slack, "empty space under the last row of a card").toBeLessThanOrEqual(20);
      expect(cards.emptyBar, "a KB with no change has an empty track").toBe(true);

      // The last KB can be brought into view, whatever the width.
      const last = tree.locator(".kbmap__card", { hasText: "hub-f" }).first();
      await last.scrollIntoViewIfNeeded();
      const r = await last.boundingBox();
      expect(r && r.x >= 0 && r.x + r.width <= width).toBe(true);
    });
  }
}

test("KB map: the root is centered over its children and cards share a width", async ({ page }) => {
  await page.setViewportSize({ width: 1920, height: 900 });
  await stubMap(page, SHAPES["real-case"]!);
  await page.goto(`${LOCAL_URL}/ui/?kb=atlas&panel=kbmap`);
  const tree = page.getByRole("list", { name: "Hierarchy of hub" });
  await expect(tree.locator(".kbmap__card").first()).toBeVisible();
  const boxes = await tree.locator(".kbmap__card").evaluateAll((els) =>
    els.map((el) => {
      const r = el.getBoundingClientRect();
      return { name: el.querySelector(".kbmap__name")?.textContent ?? "", x: r.x, w: r.width, y: r.y };
    }),
  );
  const root = boxes.find((b) => b.name === "hub")!;
  // The tree's own extent (its leftmost left to its rightmost right edge): the root sits at its middle.
  const left = Math.min(...boxes.map((b) => b.x));
  const right = Math.max(...boxes.map((b) => b.x + b.w));
  expect(Math.abs(root.x + root.w / 2 - (left + right) / 2)).toBeLessThan(2);
  // At this width the tree fits: no scroll, so nothing is clipped.
  expect(await tree.evaluate((el) => el.scrollWidth - el.clientWidth)).toBeLessThanOrEqual(0);
  expect(new Set(boxes.map((b) => Math.round(b.w))).size).toBe(1);
});

// Not an assertion: the dark theme's look, for whoever reviews the change (KBMAP_SHOTS names the folder).
test.describe("dark theme", () => {
  test.use({ colorScheme: "dark" });
  for (const width of [1280, 1920, 2560]) {
    test(`KB map in the dark theme at ${width}px`, async ({ page }) => {
      test.skip(!process.env.KBMAP_SHOTS, "set KBMAP_SHOTS to take it");
      await page.setViewportSize({ width, height: 900 });
      await stubMap(page, SHAPES["real-case"]!);
      await page.goto(`${LOCAL_URL}/ui/?kb=atlas&panel=kbmap`);
      await expect(page.getByRole("list", { name: "Hierarchy of hub" }).getByText("no changes").first()).toBeVisible();
      await expect(page.locator("html")).toHaveAttribute("data-theme", "dark");
      await page.screenshot({ path: `${process.env.KBMAP_SHOTS}/dark-real-case-${width}.png` });
    });
  }
});

// A tree that scrolls sideways says so: a scrollbar that stays drawn and an edge fade on the side with more cards.
test.describe("scroll affordance", () => {
  test.use({ colorScheme: "dark" });
  const affordance = (tree: import("@playwright/test").Locator) =>
    tree.evaluate((el) => {
      const cs = getComputedStyle(el);
      return {
        scrolls: el.scrollWidth > el.clientWidth + 1,
        more: el.getAttribute("data-more"),
        fade: ["::before", "::after"].map((p) => getComputedStyle(el, p).display !== "none"),
        // The scrollbar takes room: the content box is shorter than the border box by its height.
        bar: el.offsetHeight - el.clientHeight - parseFloat(cs.borderTopWidth) - parseFloat(cs.borderBottomWidth),
      };
    });

  test("a tree wider than its panel shows a scrollbar and a fade that follow the scroll (1280px)", async ({ baseURL }) => {
    // Playwright's headless Chromium hides every scrollbar (`--hide-scrollbars`): this one runs with them drawn.
    const browser = await chromium.launch({ channel: "chromium", ignoreDefaultArgs: ["--hide-scrollbars"] });
    const context = await browser.newContext({ colorScheme: "dark", reducedMotion: "reduce", baseURL });
    const page = await context.newPage();
    // The config's trace applies to this context too (kept on failure); the browser is closed whatever happens.
    try {
      await withPanelsOpen(page);
      await page.setViewportSize({ width: 1280, height: 800 });
      await stubMap(page, SHAPES["real-case"]!);
      await page.goto(`${LOCAL_URL}/ui/?kb=atlas&panel=kbmap`);
      const tree = page.getByRole("list", { name: "Hierarchy of hub" });
      await expect(tree.getByText("no changes").first()).toBeVisible();
      const shots = process.env.KBMAP_SHOTS ? `${process.env.KBMAP_SHOTS}/scroll` : "";
      const at = async (name: string) => {
        if (shots) await page.screenshot({ path: `${shots}/${name}.png` });
      };
      const start = await affordance(tree);
      expect(start.scrolls).toBe(true);
      expect(start.more).toBe("end");
      expect(start.fade).toEqual([false, true]);
      expect(start.bar, "a scrollbar is drawn").toBeGreaterThan(0);
      await at("1280-dark-left");

      await tree.evaluate((el) => { el.scrollLeft = (el.scrollWidth - el.clientWidth) / 2; });
      await expect(tree).toHaveAttribute("data-more", "both");
      expect((await affordance(tree)).fade).toEqual([true, true]);
      await at("1280-dark-middle");

      await tree.evaluate((el) => { el.scrollLeft = el.scrollWidth; });
      await expect(tree).toHaveAttribute("data-more", "start");
      await at("1280-dark-right");
    } finally {
      await browser.close();
    }
  });

  test("a tree that fits shows neither (2560px)", async ({ page }) => {
    await page.setViewportSize({ width: 2560, height: 900 });
    await stubMap(page, SHAPES["real-case"]!);
    await page.goto(`${LOCAL_URL}/ui/?kb=atlas&panel=kbmap`);
    const tree = page.getByRole("list", { name: "Hierarchy of hub" });
    await expect(tree.getByText("no changes").first()).toBeVisible();
    const fit = await affordance(tree);
    expect(fit.scrolls).toBe(false);
    expect(fit.more).toBeNull();
    expect(fit.fade).toEqual([false, false]);
    expect(fit.bar).toBeLessThanOrEqual(0);
  });
});
