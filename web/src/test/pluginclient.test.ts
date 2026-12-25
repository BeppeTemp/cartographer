import { afterEach, describe, expect, it, vi } from "vitest";
import { callPluginTool, setToken } from "../api/client";

describe("callPluginTool", () => {
  afterEach(() => {
    vi.unstubAllGlobals();
    setToken(null);
  });

  it("is a POST with the relay header, the JSON type, the bearer and a JSON body", async () => {
    setToken("tok");
    const fetchMock = vi.fn().mockResolvedValue(new Response(JSON.stringify({ result: "x" }), { status: 200 }));
    vi.stubGlobal("fetch", fetchMock);
    expect(await callPluginTool("acme", "kb-a", "list", { n: 1 })).toEqual({ result: "x" });
    const [url, init] = fetchMock.mock.calls[0] as [string, RequestInit & { headers: Record<string, string>; body: string }];
    expect(url).toBe("/api/ui/v1/plugins/acme/call");
    expect(init.method).toBe("POST");
    expect(init.headers).toMatchObject({ "X-Cartographer-Relay": "1", "Content-Type": "application/json", Authorization: "Bearer tok" });
    expect(init.credentials).toBe("same-origin");
    expect(JSON.parse(init.body)).toEqual({ kb: "kb-a", tool: "list", args: { n: 1 } });
  });

  it("raises an ApiError with the server's message on a refusal", async () => {
    vi.stubGlobal("fetch", vi.fn().mockResolvedValue(new Response(JSON.stringify({ error: { code: "not_atlas_callable", message: "nope" } }), { status: 403 })));
    await expect(callPluginTool("acme", "kb-a", "w", undefined)).rejects.toMatchObject({ status: 403, message: "nope" });
  });

  /** An answer streamed in these chunks; `open` leaves the body unfinished. */
  function streamed(chunks: (string | Uint8Array)[], { open = false, cancel = vi.fn() } = {}) {
    const body = new ReadableStream<Uint8Array>({
      start(c) {
        for (const chunk of chunks) c.enqueue(typeof chunk === "string" ? new TextEncoder().encode(chunk) : chunk);
        if (!open) c.close();
      },
      cancel,
    });
    const fetchMock = vi.fn().mockResolvedValue(new Response(body, { headers: { "Content-Type": "application/x-ndjson" } }));
    vi.stubGlobal("fetch", fetchMock);
    return fetchMock;
  }

  // AC-plugin-page-stream-14
  it("hands over each partial in order, across chunks that split a line and a character", async () => {
    const bytes = new TextEncoder().encode('{"partial":"caf\u00e9"}\n{"partial":" au"}\n{"result":"done"}\n');
    const cut = bytes.indexOf(0xc3) + 1; // inside the two bytes of é
    const fetchMock = streamed([bytes.slice(0, 4), bytes.slice(4, cut), bytes.slice(cut, cut + 9), bytes.slice(cut + 9)]);
    const got: string[] = [];
    expect(await callPluginTool("acme", "kb-a", "ask", undefined, undefined, (t) => got.push(t))).toEqual({ result: "done" });
    expect(got).toEqual(["caf\u00e9", " au"]);
    const [, init] = fetchMock.mock.calls[0] as [string, { headers: Record<string, string> }];
    expect(init.headers.Accept).toBe("application/x-ndjson, application/json;q=0.9");
  });

  // AC-plugin-page-stream-14: the last line holds the whole result, so the cap of a partial does not apply to it.
  it("takes a result longer than a partial line, and an error line", async () => {
    const long = "x".repeat(200 << 10);
    streamed([`{"partial":"a"}\n{"result":"${long}"}\n`]);
    expect(await callPluginTool("acme", "kb-a", "ask", undefined, undefined, () => {})).toEqual({ result: long });
    streamed(['{"partial":"a"}\n{"error":"model said no"}\n']);
    expect(await callPluginTool("acme", "kb-a", "ask", undefined, undefined, () => {})).toEqual({ error: "model said no" });
  });

  // AC-plugin-page-stream-15
  it("reads a plain JSON answer as before, whether or not a stream was asked for", async () => {
    const fetchMock = vi.fn().mockImplementation(async () => new Response('{"result":"x"}', { headers: { "Content-Type": "application/json" } }));
    vi.stubGlobal("fetch", fetchMock);
    const onPartial = vi.fn();
    expect(await callPluginTool("acme", "kb-a", "list", undefined, undefined, onPartial)).toEqual({ result: "x" });
    expect(await callPluginTool("acme", "kb-a", "list", undefined)).toEqual({ result: "x" });
    expect(onPartial).not.toHaveBeenCalled();
    expect((fetchMock.mock.calls[1] as [string, { headers: Record<string, string> }])[1].headers.Accept).toBe("application/json");
  });

  // AC-plugin-page-stream-15
  it.each([
    ["no final line", '{"partial":"a"}\n'],
    ["an unterminated final line", '{"result":"a"}'],
    ["a line that is not JSON", "nope\n"],
    ["another shape", '{"result":"a","x":1}\n'],
    ["a text that is not a string", '{"partial":1}\n'],
    ["a partial over the cap", `{"partial":"${"x".repeat(128 << 10)}"}\n{"result":"a"}\n`],
  ])("fails a stream with %s", async (_, body) => {
    streamed([body]);
    await expect(callPluginTool("acme", "kb-a", "ask", undefined, undefined, () => {})).rejects.toBeInstanceOf(Error);
  });

  // AC-plugin-page-stream-16
  it("cancels the read when the signal aborts mid-stream", async () => {
    const cancel = vi.fn();
    streamed(['{"partial":"a"}\n'], { open: true, cancel });
    const controller = new AbortController();
    const got: string[] = [];
    const call = callPluginTool("acme", "kb-a", "ask", undefined, controller.signal, (t) => {
      got.push(t);
      queueMicrotask(() => controller.abort());
    });
    await expect(call).rejects.toMatchObject({ name: "AbortError" });
    expect(cancel).toHaveBeenCalled();
    expect(got).toEqual(["a"]);
  });
});
