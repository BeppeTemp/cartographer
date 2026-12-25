import type { ExtensionComponent } from "../api/types";

/** Version tags and commits as the client reports them; anything else is never made part of a link. */
const TAG = /^v?\d+\.\d+\.\d+$/;
const COMMIT = /^[0-9a-f]{40}$/;

/** Where a forge shows one tag. On an unknown host the repository page is the only address that can be told. */
const TAG_PATH: Record<string, string> = {
  "github.com": "/releases/tag/",
  "codeberg.org": "/releases/tag/",
  "gitlab.com": "/-/tags/",
};
const COMMIT_PATH: Record<string, string> = {
  "github.com": "/commit/",
  "codeberg.org": "/commit/",
  "gitlab.com": "/-/commit/",
};

/**
 * The web page of a git source, or "" when none can be told: https as it is, ssh (`ssh://` or `git@host:path`) on the
 * same host. The address is rebuilt from the host and the path, so it is always https and carries no credential, query
 * or port of another protocol. A host with no dot is an ssh alias of that machine, not an address.
 */
export function repositoryURL(source: string | undefined): string {
  let host: string;
  let path: string;
  const scp = /^(?:[^@/\s]+@)?([^:/\s]+):(?!\/\/)([^\s]+)$/.exec(source ?? "");
  if (scp) [host, path] = [scp[1]!, scp[2]!];
  else {
    try {
      const u = new URL(source ?? "");
      if (u.protocol !== "https:" && u.protocol !== "ssh:") return "";
      host = u.protocol === "https:" ? u.host : u.hostname;
      path = u.pathname;
    } catch {
      return "";
    }
  }
  path = path.replace(/^\/+|\/+$/g, "").replace(/\.git$/, "");
  if (!/^[a-z0-9-]+(\.[a-z0-9-]+)+(:\d+)?$/i.test(host) || !path || /[?#\\]/.test(path)) return "";
  try {
    return new URL(`https://${host}/${path}`).href;
  } catch {
    return "";
  }
}

/** What the source has past the installed version, and the page that shows it ("" when there is none to open). */
export function newerAtSource(c: ExtensionComponent): { label: string; url: string } | null {
  const version = c.newer_version && TAG.test(c.newer_version) ? c.newer_version : "";
  const commit = !version && c.newer_commit && COMMIT.test(c.newer_commit) ? c.newer_commit : "";
  if (!version && !commit) return null;
  const repo = repositoryURL(c.source);
  const page = repo ? (version ? TAG_PATH : COMMIT_PATH)[new URL(repo).host] : undefined;
  return { label: version || `commit ${commit.slice(0, 7)}`, url: page ? `${repo}${page}${version || commit}` : repo };
}
