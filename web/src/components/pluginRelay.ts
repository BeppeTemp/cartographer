// The pure side of a plugin page's channel (D100000): the handshake the Atlas accepts and the
// relay of the page's requests over one MessagePort. The page has no network and no credential; the Atlas
// makes the request, with the plugin it framed and the KB it has open, never the page's.

import { callPluginTool } from "../api/client";

export const MAX_MESSAGE = 64 << 10;
export const MAX_IN_FLIGHT = 8;
const TOOL_RE = /^[a-z][a-z0-9_-]{0,47}$/;

export type Theme = "light" | "dark";

/** One handshake per frame element: `accepted` flips on the first valid ready. */
export type HandshakeState = { accepted: boolean };

const isPlain = (v: unknown): v is Record<string, unknown> =>
  typeof v === "object" && v !== null && !Array.isArray(v) && Object.getPrototypeOf(v) === Object.prototype;

/** Only the framed window, with the opaque origin, and exactly {type: "cartographer:ready", version: 2}. */
export function acceptReady(event: MessageEvent, frameWindow: Window | null | undefined, state: HandshakeState): boolean {
  if (state.accepted || !frameWindow || event.source !== frameWindow || event.origin !== "null") return false;
  const d = event.data;
  if (!isPlain(d) || Object.keys(d).length !== 2 || d.type !== "cartographer:ready" || d.version !== 2) return false;
  state.accepted = true;
  return true;
}

/** The init message: exactly these keys, never a token, header or URL. */
export function initMessage(plugin: string, kb: string, theme: Theme) {
  return { type: "cartographer:init", version: 2, plugin, kb, theme };
}

type Id = string | number;
const validId = (v: unknown): v is Id =>
  (typeof v === "string" && v.length <= 64) || (typeof v === "number" && Number.isInteger(v));

const reply = (port: MessagePort, id: Id | null, body: { partial: string } | { result: string } | { error: { message: string } }) =>
  port.postMessage({ id, ...body });

/**
 * Answers the requests that arrive on `port` (the Atlas's end). A bad request is answered and goes nowhere;
 * a tool that streams sends `{id, partial}` messages before its answer; at most MAX_IN_FLIGHT calls are open; `signal` ends them all (the page unmounted). `{id, cancel: true}`
 * aborts every request in flight with that id, each answered `cancelled`.
 */
export function relay(port: MessagePort, plugin: string, kb: string, signal: AbortSignal): void {
  let inFlight = 0;
  // By the id as sent (1 and "1" differ); a page may reuse an id, so each has a set of requests.
  const open = new Map<Id, Set<{ cancelled: boolean; release: () => void; abort: () => void }>>();
  port.onmessage = (event: MessageEvent) => {
    const data: unknown = event.data;
    const id = isPlain(data) && validId(data.id) ? data.id : null;
    const bad = (message: string) => reply(port, id, { error: { message } });
    let size = Infinity;
    try {
      size = JSON.stringify(data).length;
    } catch {
      /* malformed */
    }
    if (!isPlain(data) || id === null || size > MAX_MESSAGE) return bad("bad request");
    const keys = Object.keys(data);
    if (keys.includes("cancel")) {
      if (keys.length !== 2 || data.cancel !== true) return bad("bad request");
      // An unknown or finished id is the normal race with its answer: no reply.
      for (const entry of [...(open.get(id) ?? [])]) {
        entry.cancelled = true;
        entry.abort();
        entry.release();
        bad("cancelled");
      }
      return;
    }
    const { tool, args } = data;
    if (keys.some((k) => k !== "id" && k !== "tool" && k !== "args") || typeof tool !== "string") return bad("bad request");
    if (args !== undefined && !isPlain(args)) return bad("bad request");
    if (!TOOL_RE.test(tool)) return bad("unknown tool");
    if (inFlight >= MAX_IN_FLIGHT) return bad("too many requests");
    inFlight++;
    const controller = new AbortController();
    const unmount = () => controller.abort();
    signal.addEventListener("abort", unmount);
    if (signal.aborted) unmount();
    const same = open.get(id) ?? new Set();
    open.set(id, same);
    let released = false;
    const entry = {
      cancelled: false,
      abort: unmount,
      // Once, whichever of the answer and the cancel comes first; before the reply, so a later cancel is ignored.
      release: () => {
        if (released) return;
        released = true;
        inFlight--;
        signal.removeEventListener("abort", unmount);
        same.delete(entry);
        if (same.size === 0) open.delete(id);
      },
    };
    same.add(entry);
    const settle = (answer: () => void) => {
      const silent = entry.cancelled || signal.aborted;
      entry.release();
      if (!silent) answer();
    };
    const partial = (text: string) => {
      if (!controller.signal.aborted) reply(port, id, { partial: text });
    };
    callPluginTool(plugin, kb, tool, args as Record<string, unknown> | undefined, controller.signal, partial)
      .then((a) => settle(() => ("result" in a ? reply(port, id, { result: a.result }) : bad(String(a.error)))))
      .catch((err: unknown) =>
        settle(() => {
          const status = (err as { status?: number })?.status ?? 0;
          const message = (err as { message?: string })?.message;
          bad(status >= 400 && status < 500 && message ? message : "request failed");
        }),
      );
  };
}
