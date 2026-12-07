import AxeBuilder from "@axe-core/playwright";
import type { Page } from "@playwright/test";
import { AUTH_URL, expect, LOCAL_URL, openConcept, test, waitForAtlas, withPanelsOpen } from "./support";

const ATLAS = `${LOCAL_URL}/ui/?kb=atlas`;

// The rail open, so axe and the keyboard walk cover it too; the graph-only
// default is covered by the component tests.
test.beforeEach(({ page }) => withPanelsOpen(page));

/** Serious and critical axe violations, WCAG 2.2 A/AA rules. */
async function seriousViolations(page: Page): Promise<string[]> {
  const results = await new AxeBuilder({ page })
    .withTags(["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "wcag22aa"])
    .analyze();
  return results.violations
    .filter((v) => v.impact === "serious" || v.impact === "critical")
    .map((v) => `${v.id}: ${v.nodes.map((n) => n.target.join(" ")).join(", ")}`);
}

for (const viewport of [
  { width: 1440, height: 900 },
  { width: 390, height: 844 },
]) {
  test.describe(`axe at ${viewport.width}x${viewport.height}`, () => {
    test.use({ viewport, reducedMotion: "reduce" });
    const narrow = viewport.width < 1024;

    test("shell and graph view", async ({ page }) => {
      await page.goto(ATLAS);
      await expect(page.locator("[data-testid=graph-view] canvas").first()).toBeVisible();
      expect(await seriousViolations(page)).toEqual([]);
    });

    test("sync indicator popover", async ({ page }) => {
      await page.goto(ATLAS);
      // The fixture KBs are created with no remote (run.sh), so the indicator
      // is the persistent warning.
      const sync = page.getByRole("button", { name: /^Sync: / });
      await expect(sync).toBeVisible();
      await expect(sync).toHaveAccessibleName("Sync: No remote");
      await sync.click();
      await expect(page.getByRole("dialog", { name: "Sync details" })).toBeVisible();
      const box = await page.getByRole("dialog", { name: "Sync details" }).boundingBox();
      expect(box).not.toBeNull();
      expect(box!.x).toBeGreaterThanOrEqual(0);
      expect(box!.x + box!.width).toBeLessThanOrEqual(viewport.width);
      expect(await seriousViolations(page)).toEqual([]);
      await page.keyboard.press("Escape");
      await expect(page.getByRole("dialog", { name: "Sync details" })).toHaveCount(0);
      await expect(sync).toBeFocused();
    });

    test("inspector", async ({ page }) => {
      await page.goto(`${ATLAS}&scope=infra&concept=infra%2Fgateway`);
      // On a narrow screen the link opens the inspector sheet by itself (#2611).
      await expect(page.getByRole("complementary", { name: "Inspector for infra/gateway" })).toBeVisible();
      // The reading panel's splitter is in the scan on a wide screen (D239).
      await expect(page.getByRole("separator", { name: "Resize reading panel" })).toHaveCount(narrow ? 0 : 1);
      expect(await seriousViolations(page)).toEqual([]);
    });

    test("navigation", async ({ page }) => {
      await page.goto(ATLAS);
      if (narrow) await page.getByRole("button", { name: "Open navigation" }).click();
      await expect(page.getByRole("navigation", { name: "Atlas navigation" })).toBeVisible();
      expect(await seriousViolations(page)).toEqual([]);
    });

    test("Artifacts", async ({ page }) => {
      await page.goto(`${ATLAS}&panel=artifacts&artifact=skill%2Freview`);
      await expect(page.getByRole("article", { name: "Artifact skill/review" })).toBeVisible();
      expect(await seriousViolations(page)).toEqual([]);
      if (narrow) {
        // The list only, and the detail full-width with a way back.
        await page.getByRole("button", { name: "Back to artifacts" }).click();
        await expect(page.getByRole("tab", { name: "Agent kit" })).toBeVisible();
      } else {
        // The detail opens beside the catalog and closes back to it.
        await page.getByRole("button", { name: "Close the artifact" }).click();
        await expect(page.getByRole("article", { name: /^Artifact / })).toHaveCount(0);
      }
    });

    for (const panel of ["activity", "work", "health"]) {
      test(`the ${panel} page`, async ({ page }) => {
        await page.goto(`${ATLAS}&panel=${panel}`);
        await expect(page.locator(".page")).toBeVisible();
        // The page shows a loading shape (aria-hidden, with focusable
        // placeholders) until its data arrives: scan the content, not the shape.
        // The wait ends the moment the shape is gone; the bound only has to hold
        // on a runner that stalls (the Artifacts test before it took 12s there,
        // the usual 3s), so it is wider than the default 10s.
        await expect(page.locator(".loading-shape")).toHaveCount(0, { timeout: 20_000 });
        expect(await seriousViolations(page)).toEqual([]);
      });
    }

    test("no page wider than the screen", async ({ page }) => {
      // The top bar once set a 750px minimum: on a phone the browser widened
      // the whole page to fit it, and every view spilled off the right edge.
      for (const url of [ATLAS, ...["activity", "work", "health", "artifacts"].map((p) => `${ATLAS}&panel=${p}`)]) {
        await page.goto(url);
        await expect(page.locator(".topbar")).toBeVisible();
        const [scroll, inner] = await page.evaluate(() => [document.documentElement.scrollWidth, window.innerWidth]);
        expect(scroll, url).toBeLessThanOrEqual(inner);
      }
    });

    test("auth prompt", async ({ page }) => {
      await page.goto(`${AUTH_URL}/ui/`);
      await expect(page.getByLabel("Bearer token")).toBeVisible();
      expect(await seriousViolations(page)).toEqual([]);
    });
  });
}

test.describe("keyboard only", () => {
  test.use({ reducedMotion: "reduce" });

  /** Presses Tab until the focused element matches, failing after a bound. */
  async function tabTo(page: Page, match: (el: { text: string; label: string; id: string }) => boolean) {
    for (let i = 0; i < 80; i++) {
      await page.keyboard.press("Tab");
      const focused = await page.evaluate(() => {
        const el = document.activeElement as HTMLElement | null;
        return {
          text: el?.textContent?.trim() ?? "",
          label: el?.getAttribute("aria-label") ?? "",
          id: el?.getAttribute("data-concept-id") ?? "",
        };
      });
      if (match(focused)) return;
    }
    throw new Error("Tab never reached the expected element");
  }

  test("top bar → filters → search → inspector and back", async ({ page }) => {
    await page.goto(ATLAS);
    await waitForAtlas(page);
    await page.locator("body").focus();

    await tabTo(page, (el) => el.text.includes("Search concepts"));
    await tabTo(page, (el) => el.text.startsWith("Infrastructure"));
    await page.keyboard.press("Enter");
    await expect(page).toHaveURL(/scope=infra/);

    await tabTo(page, (el) => el.text.startsWith("Runbook"));
    await page.keyboard.press("Enter");
    // The keyboard path to a concept is the search.
    await page.keyboard.press("ControlOrMeta+k");
    await page.keyboard.type("infra/firewall");
    await page.keyboard.press("Enter");
    const inspector = page.getByRole("complementary", { name: "Inspector for infra/firewall" });
    await expect(inspector).toBeVisible();

    await tabTo(page, (el) => el.label === "Close inspector");
    await page.keyboard.press("Enter");
    await expect(page.locator("#main")).toBeFocused();
  });
});

test.describe("reduced motion", () => {
  async function run(page: Page) {
    await withPanelsOpen(page);
    // The whole KB's view: a Map's view has no camera controls (D818).
    await page.goto(ATLAS);
    await waitForAtlas(page);
    await openConcept(page, "infra/gateway");
    await expect(page.getByRole("complementary", { name: "Inspector for infra/gateway" })).toBeVisible();
    return {
      motion: await page.locator("[data-testid=graph-view]").getAttribute("data-motion"),
      toggle: await page.getByRole("button", { name: "Motion" }).getAttribute("aria-pressed"),
    };
  }

  test("starts the graph still", async ({ browser }) => {
    const context = await browser.newContext({ reducedMotion: "reduce" });
    const result = await run(await context.newPage());
    await context.close();
    expect(result.motion).toBe("still");
    expect(result.toggle).toBe("false");
  });

  test("without the preference, the graph is live", async ({ browser }) => {
    const context = await browser.newContext({ reducedMotion: "no-preference" });
    const result = await run(await context.newPage());
    await context.close();
    expect(result.motion).toBe("live");
    expect(result.toggle).toBe("true");
  });
});
