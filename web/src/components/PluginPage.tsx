import { useEffect, useRef, useState } from "react";
import { fetchPluginPage } from "../api/client";
import type { ExtensionPage } from "../api/types";
import { Page, PageHeader, LoadingRegion, Bone } from "./Page";
import { EmptyState, ErrorState } from "./States";

type Load = { state: "loading" } | { state: "error"; error: unknown } | { state: "ready"; url: string };

/** A plugin's own page, framed sandboxed on an opaque origin; the shell keys it by plugin and KB, so another KB starts a fresh page. */
export function PluginPage({ page, kb }: { page: ExtensionPage; kb: string | null }) {
  const [current, setCurrent] = useState<Load>({ state: "loading" });
  const frame = useRef<HTMLIFrameElement>(null);
  useEffect(() => {
    const controller = new AbortController();
    fetchPluginPage(page.plugin, controller.signal)
      .then((answer) => setCurrent({ state: "ready", url: answer.url }))
      .catch((error: unknown) => !controller.signal.aborted && setCurrent({ state: "error", error }));
    return () => controller.abort();
  }, [page.plugin]);

  // Every load of the frame (the page may move between its own files) is told the KB and the theme, never a credential.
  const onLoad = () => {
    const win = frame.current?.contentWindow;
    if (!win || !kb) return;
    const theme = document.documentElement.dataset.theme ?? (matchMedia("(prefers-color-scheme: dark)").matches ? "dark" : "light");
    // "*": the page's origin is opaque by design, so no origin names it.
    win.postMessage({ type: "cartographer:init", version: 1, plugin: page.plugin, kb, theme }, "*");
  };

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
      ref={frame}
      className="plugin-page__frame"
      title={page.title}
      src={current.url}
      sandbox="allow-scripts"
      referrerPolicy="no-referrer"
      onLoad={onLoad}
    />,
  );
}
