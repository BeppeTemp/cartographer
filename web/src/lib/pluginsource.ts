/**
 * The address of a plugin's release or commit page, built here from the redacted source a client reports: nothing a client
 * sends is used as a link. It answers nothing when it is not sure.
 */

/** The hosts whose release and commit pages are known, and whose SSH remotes have an https twin. */
const RELEASES: Record<string, string> = {
  "github.com": "/releases/tag/",
  "gitlab.com": "/-/releases/",
  "codeberg.org": "/releases/tag/",
};

/** The commit pages of the same hosts. */
const COMMITS: Record<string, string> = {
  "github.com": "/commit/",
  "gitlab.com": "/-/commit/",
  "codeberg.org": "/commit/",
};

/** The only shape in which a commit enters an address. */
const SHA = /^[0-9a-f]{40}$/;

// Control characters, spaces, backslashes, queries, fragments, and "%", which can hide a dot segment or a slash.
const UNSURE = /[\u0000-\u0020\u007f-\u009f\s\\?#%]|\.\./;

/** The host, port and path of a source; only https has userinfo refused outright, ssh names its login there. */
function parts(source: string): { authority: string; path: string } | undefined {
  const https = /^https:\/\/([^/@]+)(\/.*)?$/.exec(source);
  if (https) return { authority: https[1]!.replace(/:443$/, ""), path: https[2] ?? "" };
  // ssh:// with a port names no https twin, and neither does a password.
  const ssh = source.includes("://")
    ? /^ssh:\/\/(?:[A-Za-z0-9._-]+@)?([A-Za-z0-9.-]+)(\/.*)$/.exec(source)
    : /^[A-Za-z0-9._-]+@([A-Za-z0-9.-]+):(.+)$/.exec(source);
  if (!ssh || !Object.hasOwn(RELEASES, ssh[1]!.toLowerCase())) return undefined;
  return { authority: ssh[1]!, path: `/${ssh[2]!.replace(/^\//, "")}` };
}

/**
 * On a known host, the release page of `version` (a tag), or without a version the page of `commit`; else the page
 * of the repository.
 */
export function releaseURL(source: string | undefined, version?: string, commit?: string): string | undefined {
  if (!source || UNSURE.test(source)) return undefined;
  const found = parts(source);
  if (!found) return undefined;
  const authority = found.authority.toLowerCase();
  const path = found.path.replace(/\/+$/, "").replace(/\.git$/, "").replace(/\/+$/, "");
  const segments = path.split("/").slice(1);
  if (segments.length === 0 || segments.some((s) => s === "" || s === ".")) return undefined;
  const releases = Object.hasOwn(RELEASES, authority) ? RELEASES[authority] : undefined;
  if (releases && segments.length < 2) return undefined;
  let tail = "";
  if (releases && version) tail = releases + encodeURIComponent(version);
  else if (releases && commit && SHA.test(commit)) tail = COMMITS[authority] + commit;
  try {
    const url = new URL(`https://${authority}${path}${tail}`);
    // Checked again: a parser that rewrote the host or the path (a dot tag) makes the address unsure.
    const sure = url.protocol === "https:" && !url.username && !url.password && url.host === authority && url.pathname === encodeURI(path) + tail;
    return sure ? url.href : undefined;
  } catch {
    return undefined;
  }
}
