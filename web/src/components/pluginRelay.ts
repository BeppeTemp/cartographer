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

const reply = (port: MessagePort, id: Id | null, body: { result: string } | { error: { message: string } }) =>
  port.postMessage({ id, ...body });

/**
 * Answers the requests that arrive on `port` (the Atlas's end). A bad request is answered and goes nowhere;
 * at most MAX_IN_FLIGHT calls are open; `signal` ends them all (the page unmounted).
 */
export function relay(port: MessagePort, plugin: string, kb: string, signal: AbortSignal): void {
  let inFlight = 0;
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
    const { tool, args } = data;
    if (keys.some((k) => k !== "id" && k !== "tool" && k !== "args") || typeof tool !== "string") return bad("bad request");
    if (args !== undefined && !isPlain(args)) return bad("bad request");
    if (!TOOL_RE.test(tool)) return bad("unknown tool");
    if (inFlight >= MAX_IN_FLIGHT) return bad("too many requests");
    inFlight++;
    callPluginTool(plugin, kb, tool, args as Record<string, unknown> | undefined, signal)
      .then((a) => (signal.aborted ? undefined : "result" in a ? reply(port, id, { result: a.result }) : bad(String(a.error))))
      .catch((err: unknown) => {
        if (signal.aborted) return;
        const status = (err as { status?: number })?.status ?? 0;
        const message = (err as { message?: string })?.message;
        bad(status >= 400 && status < 500 && message ? message : "request failed");
      })
      .finally(() => {
        inFlight--;
      });
  };
}
