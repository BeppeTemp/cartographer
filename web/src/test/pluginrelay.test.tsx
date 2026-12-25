import { act, render, screen, waitFor } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";

const calls = vi.hoisted(() => ({ fn: vi.fn() }));
vi.mock("../api/client", () => ({
  fetchPluginPage: vi.fn().mockResolvedValue({ plugin: "acme", url: "/ui/plugin-pages/cap/index.html", expires_at: "" }),
  callPluginTool: calls.fn,
}));

import { PluginPage } from "../components/PluginPage";

const READY = { type: "cartographer:ready", version: 2 };

/** Mounts the page and stubs the frame window's postMessage, which carries the init message and the port. */
async function mount(kb = "kb-a") {
  const view = render(<PluginPage page={{ plugin: "acme", title: "Acme" }} kb={kb} />);
  const frame = (await waitFor(() => screen.getByTitle("Acme"))) as HTMLIFrameElement;
  const post = vi.fn();
  Object.defineProperty(frame.contentWindow!, "postMessage", { value: post, configurable: true });
  const send = (data: unknown, opts: { source?: unknown; origin?: string } = {}) =>
    act(() => {
      window.dispatchEvent(new MessageEvent("message", { data, origin: opts.origin ?? "null", source: (opts.source ?? frame.contentWindow) as MessageEventSource }));
    });
  return { view, frame, post, send };
}

/** The page's end of the port the Atlas handed over. */
function pageEnd(post: ReturnType<typeof vi.fn>) {
  const port = ((post.mock.calls[0] as unknown[])[2] as MessagePort[])[0]!;
  const got: unknown[] = [];
  port.onmessage = (e) => got.push(e.data);
  return { port, got };
}

beforeEach(() => {
  calls.fn.mockReset();
  calls.fn.mockResolvedValue({ result: "ok" });
});

describe("the page handshake (AC-plugin-page-calls-7)", () => {
  it("answers one ready from the framed window with init v2 and one port", async () => {
    const { post, send } = await mount();
    send(READY);
    expect(post).toHaveBeenCalledTimes(1);
    const [msg, target, transfer] = post.mock.calls[0] as [Record<string, unknown>, string, unknown[]];
    expect(Object.keys(msg).sort()).toEqual(["kb", "plugin", "theme", "type", "version"]);
    expect(msg).toMatchObject({ type: "cartographer:init", version: 2, plugin: "acme", kb: "kb-a" });
    expect(target).toBe("*");
    expect(transfer).toHaveLength(1);
  });

  it("ignores another source, another origin, an extra key and version 1", async () => {
    const { post, send } = await mount();
    send(READY, { source: window });
    send(READY, { origin: "http://localhost" });
    send({ ...READY, extra: 1 });
    send({ type: "cartographer:ready", version: 1 });
    send({ type: "cartographer:ready" });
    expect(post).not.toHaveBeenCalled();
    send(READY);
    expect(post).toHaveBeenCalledTimes(1);
  });

  it("ignores a second handshake and every window message after the first", async () => {
    const { post, send } = await mount();
    send(READY);
    send(READY);
    send({ type: "anything" });
    expect(post).toHaveBeenCalledTimes(1);
  });

  it("a remount (a KB change) closes the old port and accepts one new handshake", async () => {
    const first = await mount();
    first.send(READY);
    const { port } = pageEnd(first.post);
    const closeSpy = vi.spyOn(port, "close");
    first.view.unmount();
    const second = await mount("kb-b");
    second.send(READY);
    second.send(READY);
    expect(second.post).toHaveBeenCalledTimes(1);
    expect((second.post.mock.calls[0] as unknown[])[0]).toMatchObject({ kb: "kb-b" });
    expect(((second.post.mock.calls[0] as unknown[])[2] as MessagePort[])[0]).not.toBe(port);
    // The Atlas's end of the first channel is closed on unmount: a message on it is never answered.
    port.postMessage({ id: 1, tool: "list" });
    await new Promise((r) => setTimeout(r, 20));
    expect(calls.fn).not.toHaveBeenCalled();
    void closeSpy;
  });
});

describe("the relay (AC-plugin-page-calls-8, 9)", () => {
  async function ready() {
    const m = await mount();
    m.send(READY);
    return { ...m, ...pageEnd(m.post) };
  }

  it("answers a malformed, oversized or foreign-tool message with {id, error} and never calls the network", async () => {
    const { port, got } = await ready();
    const huge = { id: "big", tool: "list", args: { a: "x".repeat(70 << 10) } };
    for (const m of [
      { id: {}, tool: "list" },
      { id: "a", tool: 5 },
      { id: "b", tool: "list", args: [] },
      { id: "c", tool: "list", extra: 1 },
      huge,
      { id: "d", tool: "other:x" },
      { id: "e", tool: "../x" },
      { id: "f", tool: "Acme_list" },
    ])
      port.postMessage(m);
    await waitFor(() => expect(got).toHaveLength(8));
    expect(calls.fn).not.toHaveBeenCalled();
    for (const g of got as { id: unknown; error: { message: string } }[]) expect(typeof g.error.message).toBe("string");
    expect((got as { id: unknown }[]).map((g) => g.id)).toEqual([null, "a", "b", "c", "big", "d", "e", "f"]);
  });

  it("relays with the framed plugin and the open KB, whatever the message says", async () => {
    const { port, got } = await ready();
    port.postMessage({ id: 1, tool: "list", args: { n: 2 }, plugin: "evil", kb: "kb-x" });
    await waitFor(() => expect(got).toHaveLength(1));
    expect(got[0]).toEqual({ id: 1, error: { message: "bad request" } }); // an extra key is refused
    port.postMessage({ id: 2, tool: "list", args: { n: 2 } });
    await waitFor(() => expect(got).toHaveLength(2));
    expect(calls.fn).toHaveBeenCalledWith("acme", "kb-a", "list", { n: 2 }, expect.anything(), expect.any(Function));
    expect(got[1]).toEqual({ id: 2, result: "ok" });
  });

  it("hands the page no status, code or token on a failure", async () => {
    const { port, got } = await ready();
    calls.fn.mockRejectedValueOnce(Object.assign(new Error("not found"), { status: 404, code: "not_found" }));
    calls.fn.mockResolvedValueOnce({ error: "the tool failed" });
    port.postMessage({ id: 1, tool: "list" });
    port.postMessage({ id: 2, tool: "list" });
    await waitFor(() => expect(got).toHaveLength(2));
    expect(got).toContainEqual({ id: 1, error: { message: "not found" } });
    expect(got).toContainEqual({ id: 2, error: { message: "the tool failed" } });
  });

  // AC-plugin-page-stream-15: an unreachable server or a broken stream, and a line that is not JSON.
  it("answers request failed to a status-0 error and to a bad line", async () => {
    const { port, got } = await ready();
    calls.fn.mockRejectedValueOnce(Object.assign(new Error("Meridian is unreachable"), { status: 0, code: "offline" }));
    calls.fn.mockRejectedValueOnce(new SyntaxError("Unexpected token"));
    port.postMessage({ id: 1, tool: "ask" });
    port.postMessage({ id: 2, tool: "ask" });
    await waitFor(() => expect(got).toHaveLength(2));
    expect(got).toContainEqual({ id: 1, error: { message: "request failed" } });
    expect(got).toContainEqual({ id: 2, error: { message: "request failed" } });
  });

  // AC-plugin-page-stream-14: the order and the ids at the port; the network's chunks are in pluginclient.test.ts.
  it("posts each partial with its id, before the answer of that id", async () => {
    const { port, got } = await ready();
    const open: { partial: (t: string) => void; end: (a: unknown) => void }[] = [];
    calls.fn.mockImplementation((...a: unknown[]) => new Promise((end) => open.push({ partial: a[5] as (t: string) => void, end })));
    port.postMessage({ id: 1, tool: "ask" });
    port.postMessage({ id: 2, tool: "ask" });
    await waitFor(() => expect(open).toHaveLength(2));
    open[0]!.partial("a");
    open[1]!.partial("x");
    open[0]!.partial("b");
    open[0]!.end({ result: "ab" });
    open[1]!.partial("y");
    open[1]!.end({ error: "no" });
    await waitFor(() => expect(got).toHaveLength(6));
    const of = (id: number) => (got as { id: number }[]).filter((g) => g.id === id);
    expect(of(1)).toEqual([{ id: 1, partial: "a" }, { id: 1, partial: "b" }, { id: 1, result: "ab" }]);
    expect(of(2)).toEqual([{ id: 2, partial: "x" }, { id: 2, partial: "y" }, { id: 2, error: { message: "no" } }]);
  });

  // AC-plugin-page-stream-16: what the page stops receiving; the read is cancelled in pluginclient.test.ts.
  it("posts no partial of a cancelled request", async () => {
    const { port, got } = await ready();
    let partial: (t: string) => void = () => {};
    calls.fn.mockImplementation((...a: unknown[]) => {
      partial = a[5] as (t: string) => void;
      return new Promise(() => {});
    });
    port.postMessage({ id: 1, tool: "ask" });
    port.postMessage({ id: 1, cancel: true });
    await waitFor(() => expect(got).toHaveLength(1));
    partial("late");
    await new Promise((r) => setTimeout(r, 30));
    expect(got).toEqual([{ id: 1, error: { message: "cancelled" } }]);
  });

  it("refuses the ninth concurrent request", async () => {
    const { port, got } = await ready();
    calls.fn.mockReturnValue(new Promise(() => {}));
    for (let i = 0; i < 9; i++) port.postMessage({ id: i, tool: "list" });
    await waitFor(() => expect(got).toHaveLength(1));
    expect(got[0]).toEqual({ id: 8, error: { message: "too many requests" } });
    expect(calls.fn).toHaveBeenCalledTimes(8);
  });

  /** Calls that stay open until their signal aborts, as fetch does; `signals` in the order of the calls. */
  function hanging() {
    const signals: AbortSignal[] = [];
    calls.fn.mockImplementation((...a: unknown[]) => {
      const signal = a[4] as AbortSignal;
      signals.push(signal);
      return new Promise((_, reject) => signal.addEventListener("abort", () => reject(new DOMException("aborted", "AbortError"))));
    });
    return signals;
  }
  /** Lets every message and promise in the channel arrive, so that "no answer" means none. */
  const drain = () => new Promise((r) => setTimeout(r, 30));
  const cancelled = (id: unknown) => ({ id, error: { message: "cancelled" } });

  // AC-plugin-page-cancel-1
  it("a cancel aborts that request only and answers cancelled once", async () => {
    const { port, got } = await ready();
    const signals = hanging();
    port.postMessage({ id: 1, tool: "list" });
    port.postMessage({ id: 2, tool: "list" });
    port.postMessage({ id: 1, cancel: true });
    await drain();
    expect(got).toEqual([cancelled(1)]);
    expect(signals.map((s) => s.aborted)).toEqual([true, false]);
  });

  // AC-plugin-page-cancel-2
  it("ignores a cancel of an unknown, answered or cancelled id", async () => {
    const { port, got } = await ready();
    port.postMessage({ id: 1, tool: "list" });
    await waitFor(() => expect(got).toHaveLength(1));
    hanging();
    port.postMessage({ id: 2, tool: "list" });
    port.postMessage({ id: 1, cancel: true });
    port.postMessage({ id: 9, cancel: true });
    port.postMessage({ id: 2, cancel: true });
    port.postMessage({ id: 2, cancel: true });
    await drain();
    expect(got).toEqual([{ id: 1, result: "ok" }, cancelled(2)]);
  });

  // AC-plugin-page-cancel-2
  it("refuses a malformed cancel and keeps the call", async () => {
    const { port, got } = await ready();
    const signals = hanging();
    port.postMessage({ id: 1, tool: "list" });
    for (const m of [{ id: 1, cancel: false }, { id: 1, cancel: true, tool: "list" }, { id: 1, cancel: 1 }, { cancel: true }]) port.postMessage(m);
    await drain();
    expect(got).toEqual([1, 1, 1, null].map((id) => ({ id, error: { message: "bad request" } })));
    expect(signals[0]!.aborted).toBe(false);
  });

  // AC-plugin-page-cancel-3
  it("a cancelled request frees its place at once", async () => {
    const { port, got } = await ready();
    calls.fn.mockReturnValue(new Promise(() => {})); // never settles, not even on abort
    for (let i = 0; i < 8; i++) port.postMessage({ id: i, tool: "list" });
    port.postMessage({ id: 0, cancel: true });
    port.postMessage({ id: 8, tool: "list" });
    await drain();
    expect(got).toEqual([cancelled(0)]);
    expect(calls.fn).toHaveBeenCalledTimes(9);
  });

  // AC-plugin-page-cancel-4
  it("cancels both requests of a shared id, matched as sent", async () => {
    const { port, got } = await ready();
    const signals = hanging();
    port.postMessage({ id: 1, tool: "list" });
    port.postMessage({ id: "1", tool: "list" });
    port.postMessage({ id: 1, tool: "list" });
    port.postMessage({ id: 1, cancel: true });
    await drain();
    expect(got).toEqual([cancelled(1), cancelled(1)]);
    expect(signals.map((s) => s.aborted)).toEqual([true, false, true]);
  });

  // AC-plugin-page-cancel-1: the answer and the cancel may arrive in either order.
  it("drops a response that arrives after the cancel", async () => {
    const { port, got } = await ready();
    let answer: (v: unknown) => void = () => {};
    calls.fn.mockReturnValue(new Promise((r) => (answer = r)));
    port.postMessage({ id: 1, tool: "list" });
    port.postMessage({ id: 1, cancel: true });
    await waitFor(() => expect(got).toHaveLength(1));
    answer({ result: "late" });
    await drain();
    expect(got).toEqual([cancelled(1)]);
  });

  // AC-plugin-page-cancel-5: the init message is pinned by the handshake tests above.
  it("unmount aborts every request and answers nothing", async () => {
    const { port, got, view } = await ready();
    const signals = hanging();
    port.postMessage({ id: 1, tool: "list" });
    port.postMessage({ id: 2, tool: "list" });
    await waitFor(() => expect(signals).toHaveLength(2));
    view.unmount();
    await drain();
    expect(signals.map((s) => s.aborted)).toEqual([true, true]);
    expect(got).toEqual([]);
  });
});

describe("the theme (AC-plugin-page-calls-16)", () => {
  it("is re-sent over the port, never as a window message", async () => {
    const { post, send } = await mount();
    document.documentElement.dataset.theme = "light";
    send(READY);
    const { got } = pageEnd(post);
    document.documentElement.dataset.theme = "dark";
    await waitFor(() => expect(got).toContainEqual({ type: "cartographer:theme", theme: "dark" }));
    expect(post).toHaveBeenCalledTimes(1);
    delete document.documentElement.dataset.theme;
  });
});
