import { describe, expect, it } from "vitest";
import type { ExtensionComponent } from "../api/types";
import { newerAtSource, repositoryURL } from "./pluginsource";

describe("repositoryURL", () => {
  it.each([
    ["https://github.com/team/forks.git", "https://github.com/team/forks"],
    ["https://user:s3cret@github.com/team/forks.git?token=x#y", "https://github.com/team/forks"],
    ["https://git.example.com:8443/team/forks", "https://git.example.com:8443/team/forks"],
    ["git@github.com:team/forks.git", "https://github.com/team/forks"],
    ["ssh://git@gitlab.example.com:2222/team/forks.git", "https://gitlab.example.com/team/forks"],
  ])("%s", (source, want) => expect(repositoryURL(source)).toBe(want));

  it.each([
    undefined, "", "$HOME/plugins/forks", "/srv/plugins/forks", "C:\\plugins\\forks", "http://git.example.com/team/forks",
    "file:///srv/forks.git", "javascript:alert(1)", "data:text/html,x", "git@work:team/forks.git", "https://github.com/",
  ])("no page for %s", (source) => expect(repositoryURL(source)).toBe(""));
});

describe("newerAtSource", () => {
  const comp = (c: Partial<ExtensionComponent>): ExtensionComponent => ({ component: "compass", state: "active", digest: "", ...c });
  const sha = "b".repeat(40);
  it.each([
    [{ newer_version: "v1.3.0", source: "git@github.com:team/forks.git" }, "v1.3.0", "https://github.com/team/forks/releases/tag/v1.3.0"],
    [{ newer_version: "v1.3.0", source: "https://gitlab.com/team/forks.git" }, "v1.3.0", "https://gitlab.com/team/forks/-/tags/v1.3.0"],
    [{ newer_version: "1.3.0", source: "https://git.example.com/team/forks.git" }, "1.3.0", "https://git.example.com/team/forks"],
    [{ newer_commit: sha, source: "https://github.com/team/forks" }, "commit bbbbbbb", `https://github.com/team/forks/commit/${sha}`],
    [{ newer_version: "v1.3.0", source: "git@work:team/forks.git" }, "v1.3.0", ""],
  ])("%o", (c, label, url) => expect(newerAtSource(comp(c))).toEqual({ label, url }));

  it("is null with nothing newer, or with a value of another shape", () => {
    expect(newerAtSource(comp({ source: "https://github.com/team/forks" }))).toBeNull();
    expect(newerAtSource(comp({ newer_version: "../../evil", source: "https://github.com/team/forks" }))).toBeNull();
    expect(newerAtSource(comp({ newer_version: "v2.0.0-rc.1", source: "https://github.com/team/forks" }))).toBeNull();
    expect(newerAtSource(comp({ newer_commit: "zzz", source: "https://github.com/team/forks" }))).toBeNull();
  });
});
