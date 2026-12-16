import { useEffect, useLayoutEffect, useState } from "react";
import { fetchPluginPage } from "../api/client";
import type { ExtensionPage } from "../api/types";
import { Page, PageHeader, LoadingRegion, Bone } from "./Page";
import { EmptyState, ErrorState } from "./States";
import { acceptReady, initMessage, relay, type Theme } from "./pluginRelay";

type Load = { state: "loading" } | { state: "error"; error: unknown } | { state: "ready"; url: string };

/** A plugin's own page, framed sandboxed on an opaque origin; the shell keys it by plugin and KB, so another KB starts a fresh page. */
export function PluginPage({ page, kb }: { page: ExtensionPage; kb: string | null }) {
  const [current, setCurrent] = useState<Load>({ state: "loading" });
  const [frame, setFrame] = useState<HTMLIFrameElement | null>(null);
  useEffect(() => {
    const controller = new AbortController();
    fetchPluginPage(page.plugin, controller.signal)
      .then((answer) => setCurrent({ state: "ready", url: answer.url }))
      .catch((error: unknown) => !controller.signal.aborted && setCurrent({ state: "error", error }));
    return () => controller.abort();
  }, [page.plugin]);

  // The page asks (cartographer:ready), the Atlas answers once with the init message and one MessagePort; the
  // listener is attached before the frame's src can load, one handshake per frame element, and removed after it.
  // A KB change remounts this component, so the next page gets a new port.
  useLayoutEffect(() => {
    if (!frame || !kb) return;
    const state = { accepted: false };
    const stop = new AbortController();
    let port: MessagePort | null = null;
    const theme = (): Theme =>
      (document.documentElement.dataset.theme ?? (window.matchMedia?.("(prefers-color-scheme: dark)").matches ? "dark" : "light")) === "dark"
        ? "dark"
        : "light";
    const sendTheme = () => port?.postMessage({ type: "cartographer:theme", theme: theme() });
    const observer = new MutationObserver(sendTheme);
    const query = window.matchMedia?.("(prefers-color-scheme: dark)");
    const onMessage = (event: MessageEvent) => {
      if (!acceptReady(event, frame.contentWindow, state)) return;
      window.removeEventListener("message", onMessage);
      const channel = new MessageChannel();
      port = channel.port1;
      relay(port, page.plugin, kb, stop.signal);
      observer.observe(document.documentElement, { attributes: true, attributeFilter: ["data-theme"] });
      query?.addEventListener?.("change", sendTheme);
      // "*": the page's origin is opaque by design, so no origin names it.
      (event.source as Window).postMessage(initMessage(page.plugin, kb, theme()), "*", [channel.port2]);
    };
    window.addEventListener("message", onMessage);
    return () => {
      window.removeEventListener("message", onMessage);
      stop.abort();
      observer.disconnect();
      query?.removeEventListener?.("change", sendTheme);
      port?.close();
    };
  }, [frame, kb, page.plugin]);

  const shell = (body: React.ReactNode, busy?: boolean) => (
    <Page label={page.title} busy={busy}>
      <PageHeader eyebrow={`Supplied by plugin ${page.plugin} · runs sandboxed`} title={page.title} subtitle={page.description || undefined} />
      {body}
    </Page>
  );
  if (!kb) return shell(<EmptyState title="Pick a Knowledge Base" detail="This page works on the KB you pick in the top bar." />);
  if (current.state === "loading")
    return shell(
      <LoadingRegion label={`Loading ${page.title}`}>
        <Bone w="60%" h={14} />
      </LoadingRegion>,
      true,
    );
  if (current.state === "error") return shell(<ErrorState error={current.error} />);
  return shell(
    <iframe
      ref={setFrame}
      className="plugin-page__frame"
      title={page.title}
      src={current.url}
      sandbox="allow-scripts"
      referrerPolicy="no-referrer"
    />,
  );
}
