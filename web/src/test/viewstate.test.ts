import { describe, expect, it } from "vitest";
import { artifactPanel, pushView, readViewState, viewStateToSearch, viewTitle } from "../lib/viewstate";

describe("the Artifacts section's panels (D1057)", () => {
  it("routes each kind to its tab", () => {
    expect(artifactPanel("instructions")).toBe("instructions");
    expect(artifactPanel("template")).toBe("templates");
    for (const kind of ["skill", "agent", "hook", "mcp", "something-new"]) expect(artifactPanel(kind)).toBe("artifacts");
  });

  it("round-trips the instructions and templates panels", () => {
    expect(readViewState("?kb=kb-a&panel=instructions").panel).toBe("instructions");
    expect(readViewState("?kb=kb-a&panel=templates").panel).toBe("templates");
    const view = readViewState("?kb=kb-a&panel=templates&artifact=template%2Frunbook");
    expect(view.artifact).toBe("template/runbook");
    expect(viewStateToSearch(view)).toBe("?kb=kb-a&panel=templates&artifact=template%2Frunbook");
    // The instructions are one text: no artifact rides on their panel.
    const instr = readViewState("?kb=kb-a&panel=instructions&artifact=instructions%2Fx");
    expect(instr.artifact).toBeNull();
    expect(viewStateToSearch(instr)).toBe("?kb=kb-a&panel=instructions");
  });

  it("reads an old artifacts link to a template or the instructions as the tab of its kind", () => {
    const tpl = readViewState("?kb=kb-a&panel=artifacts&artifact=template%2Frunbook");
    expect(tpl.panel).toBe("templates");
    expect(tpl.artifact).toBe("template/runbook");
    const instr = readViewState("?kb=kb-a&panel=artifacts&artifact=instructions%2Fmain");
    expect(instr.panel).toBe("instructions");
    expect(instr.artifact).toBeNull();
    const skill = readViewState("?kb=kb-a&panel=artifacts&artifact=skill%2Freview");
    expect(skill.panel).toBe("artifacts");
    expect(skill.artifact).toBe("skill/review");
  });
});

describe("links from removed panels", () => {
  it("reads the retired panel as Activity, where retirements are on the timeline (D1146)", () => {
    expect(readViewState("?kb=kb-a&panel=retired").panel).toBe("activity");
    expect(viewStateToSearch(readViewState("?kb=kb-a&panel=retired"))).toBe("?kb=kb-a&panel=activity");
  });
});

describe("an old Components link", () => {
  it("opens Health", () => {
    // Components was folded into Health: an old link lands there.
    expect(readViewState("?kb=kb-a&panel=components").panel).toBe("settings");
    expect(viewStateToSearch(readViewState("?kb=kb-a&panel=components"))).toBe("?kb=kb-a&panel=settings");
  });
});

describe("the cluster view's state", () => {
  it("round-trips the graph mode and the one open cluster; an older list keeps its last", () => {
    const view = readViewState("?kb=kb-a&graph=nodes&unfold=c%3Ainfra%2Fb%2Cc%3A~tail");
    expect(view.graph).toBe("nodes");
    expect(view.unfold).toEqual(["c:~tail"]);
    expect(readViewState(viewStateToSearch(view))).toEqual(view);
  });

  it("leaves both out by default, and drops what is not a cluster id", () => {
    const view = readViewState("?kb=kb-a&graph=flat&unfold=infra%2Fa,,c:x,c:x");
    expect(view.graph).toBeNull();
    expect(view.unfold).toEqual(["c:x"]);
    expect(viewStateToSearch({ ...view, unfold: [] })).toBe("?kb=kb-a");
  });
});

describe("the dashboard parameter", () => {
  it("is read and written only on the work panel", () => {
    const view = readViewState("?kb=k&panel=work&dashboard=week");
    expect(view.dashboard).toBe("week");
    expect(viewStateToSearch(view)).toBe("?kb=k&panel=work&dashboard=week");
    expect(readViewState("?kb=k&panel=health&dashboard=week").dashboard).toBeNull();
    expect(viewStateToSearch({ ...view, panel: "health" })).toBe("?kb=k&panel=health");
  });
});

describe("the view and its history entries (#2623)", () => {
  it("keeps a concept only on the atlas", () => {
    expect(readViewState("?kb=kb-a&concept=infra%2Fa").concept).toBe("infra/a");
    expect(readViewState("?kb=kb-a&panel=work&concept=infra%2Fa").concept).toBeNull();
  });

  it("pushes no entry for the URL already shown", () => {
    window.history.replaceState(null, "", "/ui/?kb=kb-a&panel=work");
    const before = window.history.length;
    pushView(readViewState("?kb=kb-a&panel=work"));
    expect(window.history.length).toBe(before);
    pushView(readViewState("?kb=kb-a&panel=health"));
    expect(window.history.length).toBe(before + 1);
    expect(window.location.search).toBe("?kb=kb-a&panel=health");
  });

  it("titles each view KB, panel, concept", () => {
    expect(viewTitle(readViewState("?kb=kb-a&panel=health"))).toBe("kb-a · Health");
    expect(viewTitle(readViewState("?kb=kb-a&concept=infra%2Fa"), "Alpha")).toBe("kb-a · Atlas · Alpha");
    expect(viewTitle(readViewState("?kb=kb-a&concept=infra%2Fa"))).toBe("kb-a · Atlas · infra/a");
    expect(viewTitle(readViewState(""))).toBe("Atlas");
    expect(viewTitle(readViewState("?kb=kb-a&panel=ext&ext=p%2Fv"), null, "Deploys")).toBe("kb-a · Deploys");
  });
});
