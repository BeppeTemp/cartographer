---
topic: deployment-release
amends: D1482
---

# D2525 — The tray notices that its executable was replaced and restarts, or says so

**Decision.** At start the tray records the identity of its executable (the path it was launched as, the resolved target, the target's size and mtime). On every poll tick (not when the menu opens) it re-reads it; when two consecutive checks find the target gone or different, it logs `tray: executable changed (<old> -> <new>)`. Where the service manager relaunches on a non-zero exit (macOS launchd, `KeepAlive/SuccessfulExit=false`) it logs `tray: restarting on the new executable` and exits non-zero and comes back on the new binary; where it does not (Windows) it logs `tray: restart the tray to use it` once, keeps running and shows one menu row, `Cartographer was upgraded: restart the tray`. A launch path that is gone (a plist naming a versioned Cellar path) shows the row the same way, but the tray keeps checking on each tick: when a build appears at that path again it exits for the relaunch where the manager relaunches. Quit stays exit 0.

**Why.** The Agents rows are judged by the tray's own code, and that process outlives a binary replacement. A Homebrew upgrade runs neither `sync` nor `upgrade-repair`, the only paths that restarted the tray (D1482), so an old tray compared a lockfile written by the new `sync` against old rules and showed a stale status (#2518). Two checks must agree so a file caught mid-replacement does not restart it.

**Alternatives rejected.** A launchd `WatchPaths` entry: needs a plist change on installed trays and does not cover Windows. Restarting the tray from `brew` hooks: Cartographer does not own that upgrade path. Exiting on Windows too: the Scheduled Task does not relaunch, so the icon would vanish.

**Consequences.** A tray run by hand on macOS (no launchd) quits on an upgrade instead of restarting. The Windows row is text only: no tray-restart action exists. The check is per tick, so an upgrade is noticed within two poll intervals.
