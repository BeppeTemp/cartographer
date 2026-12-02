---
topic: project-governance
---

# D2509 — Every contributed commit certifies the DCO with its author's sign-off

**Decision.** From this decision on, every commit a pull request adds carries `Signed-off-by: <author name> <author email>`, the Developer Certificate of Origin 1.1. The `dco` workflow (`scripts/dco-check.sh --warn`) checks the PR's range, merges and bot-authored commits skipped, and today only informs: a commit without its author's sign-off is listed in a warning on the pull request, and the job stays green. A maintainer's queued change is signed off by `make ready` with the maintainer's git identity.

**Why.** A company that adopts or redistributes the project, and a contributor who joins it, need a written statement that each change was the sender's to give under the license. The DCO gives it per commit with no agreement to sign or store. It costs one flag on `git commit` and one rewrite for a contributor who forgot it. A blocking check would turn that forgotten flag into a red pull request while nearly every change is the maintainer's, whose commits `make ready` signs anyway.

**Alternatives rejected.** A contributor license agreement: a signature service and a legal text to keep, for rights the DCO plus the license already grant. A GitHub App for the check: a third party with access to the repository, for a check a script does from commit messages. Checking the sign-off line only by presence: anyone's line would pass, so the name and email must be the author's. Asking the authors of past commits for a written declaration: the project accepts the risk instead, as projects usually do when they introduce the DCO.

**Consequences.** The sign-off applies to commits from here on. The history before it has commits without one, among them external contributors' and bots'; the project accepts that risk and asks for no declaration. The check becomes mandatory if and when external contributors arrive regularly: the workflow drops `--warn` and the ruleset of `main` lists `dco` among its required checks, a repository setting. Without `--warn` the script already fails on a missing sign-off. `make signoff` and its `signoff` status are a different thing (the gate ran on a sha), which CONTRIBUTING says.
