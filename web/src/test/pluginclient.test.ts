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
});
