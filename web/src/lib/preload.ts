import type { Panel } from "./viewstate";

/**
 * Starts, at boot, the download of the chunk the first view needs: the atlas
 * draws with the 3D scene, a lazy chunk, and it was requested only once the
 * snapshot had arrived and the graph view mounted, after the entry chunk and
 * the API round trip instead of beside them (#2620). A failure is left to the
 * view that imports the chunk for real, which reports it (a stale chunk).
 */
export function preloadFor(panel: Panel): void {
  if (panel === "atlas") void import("./graph3d/scene").catch(() => undefined);
}
