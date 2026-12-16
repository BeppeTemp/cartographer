import { EXT_TOKEN, expect, extUrl, signIn, test, waitForAtlas, withPanelsOpen } from "./support";

// A plugin's own page (D2793, D100000), against the "ext" server of
// e2e/run.sh: the plugin `e2e-page` has a server side (a read-only atlas=True tool,
// a writes=True one and a plain one) and a page pinned atlas_page: true.
test.use({ reducedMotion: "reduce" });
test.beforeEach(({ page }) => withPanelsOpen(page));

async function openPage(page: import("@playwright/test").Page, kb: string) {
  await signIn(page, EXT_TOKEN, false, `/ui/?kb=${kb}`, extUrl());
  await waitForAtlas(page);
  const loaded = page.waitForResponse((r) => r.url().includes("/ui/plugin-pages/") && r.url().endsWith("/app.js"));
  await page.getByRole("navigation", { name: "Atlas navigation" }).getByRole("button", { name: "E2E page", exact: true }).click();
  // Each step is its own assertion, so a failure says how far the page got.
  await expect(page.locator('iframe[title="E2E page"]')).toHaveAttribute("src", /\/ui\/plugin-pages\/.+\/index\.html$/);
  expect((await loaded).status()).toBe(200);
  const frame = page.frameLocator('iframe[title="E2E page"]');
  // The page's own log (#out) shows how far it got: booted, then init, or an error.
  try {
    await expect(frame.locator("#out")).toContainText("init=2", { timeout: 15_000 });
  } catch (error) {
    const seen = await Promise.all(
      page.frames().map(async (f) => `${f.url()} :: ${(await f.content().catch((e: unknown) => `no content: ${String(e)}`)).slice(0, 600)}`),
    );
    throw new Error(`the page never reported init. frames:\n${seen.join("\n")}\n${String(error)}`);
  }
  return frame;
}

// AC-plugin-page-calls-10
test("a page calls its plugin's atlas tool, and only that one", async ({ page }) => {
  const frame = await openPage(page, "atlas");
  await expect(frame.locator("#init")).toHaveText(/^init=2 e2e-page atlas /);
  await expect(frame.locator("#answer1")).toHaveText(/^answer1=result:tool answered/); // the server may append its own advisory line to a tool's text
  await expect(frame.locator("#answer2")).toHaveText(/^answer2=error:/);
  await expect(frame.locator("#answer3")).toHaveText(/^answer3=error:/);
  await expect(frame.locator("#fetch")).toHaveText("fetch=failed");
});

// AC-plugin-page-calls-15
test("the page is isolated: opaque origin, no parent document, no navigation away", async ({ page }) => {
  const frame = await openPage(page, "atlas");
  await expect(frame.locator("#origin")).toHaveText("origin=null");
  await expect(frame.locator("#parent")).toHaveText("parent=blocked");
  // The page tries to navigate its own frame to the app (another origin than the Atlas's): the Atlas's
  // default-src 'self' refuses it. A refused navigation may leave the page or an error document in the
  // frame, so the claim is read from outside: no frame of the browser is ever on the app.
  await frame.locator("#go").click();
  await page.waitForTimeout(2000);
  expect(page.frames().map((f) => f.url()).filter((u) => u.includes("/board/"))).toEqual([]);
});

test("another KB starts a fresh page with its own handshake", async ({ page }) => {
  const first = await openPage(page, "atlas");
  await expect(first.locator("#init")).toContainText("e2e-page atlas");
  const second = await openPage(page, "annex");
  await expect(second.locator("#init")).toContainText("e2e-page annex");
});
