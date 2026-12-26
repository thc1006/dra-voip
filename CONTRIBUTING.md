# Contributing to DRA VoIP

Everyone who takes part in DRA VoIP is asked to follow the
[Code of Conduct](CODE_OF_CONDUCT.md).

## Sign off every commit

This repository uses the [Developer Certificate of Origin](https://developercertificate.org/)
(DCO). Each commit must end with a `Signed-off-by` trailer, and by adding it you certify the
DCO for that commit. Git writes the trailer from your configured name and email when you
commit with `git commit -s`.

On every pull request, the `dco` job in `.github/workflows/ci.yml` checks each commit of the
pull request with the copy of `hack/verify-dco.sh` on the default branch. A commit fails the
check if it has no `Signed-off-by` trailer whose email matches the commit's author email.
A merge commit needs no sign-off when it holds exactly what git produces by merging its two
parents without conflicts. A merge that resolves a conflict or adds other changes needs
one. A pull request made only of merge commits fails the check, even when they are
signed off. To add a missing sign-off, run `git commit --amend -s` for the last commit or
`git rebase --signoff <base>` for several, then force-push the branch.

Commits made in the GitHub web interface fail this check unless you type the
`Signed-off-by` line into the commit message yourself, with the email that GitHub records
as the commit author. Making the change in a local clone with `git commit -s` avoids the
problem.

## Before you open a pull request

Run `make verify test lint` and make sure it passes. The Go version is set in `go.mod`.
`make verify` also needs `jq`, `python3`, `openssl`, curl 7.71 or later, git 2.43 or later
and a C compiler that can link static programs. It fetches its own shellcheck on Linux;
elsewhere, set `SHELLCHECK` to a shellcheck v0.10.0. Its `verify-codegen` step runs
deepcopy-gen with `go run`, so it needs network access.

Each new source file starts with the license header in `hack/boilerplate/`. This applies to
`.go`, `.c`, `.h` and `.sh` files, `Makefile`, `Containerfile` and Kamailio `.cfg` files,
and `make verify` checks it.

Dependencies must use a license that the
[CNCF allowlist](https://github.com/cncf/foundation/blob/main/policies-guidance/allowed-third-party-license-policy.md)
approves, such as Apache-2.0, BSD or MIT. Please do not add GPL code, or code copied from a
GPL project, to the repository. The GPL tools used for building and testing are fetched at
pinned versions instead; [THIRD_PARTY.md](THIRD_PARTY.md) lists them.

Code, comments, commit messages and documentation are written in English. README.zh-TW.md is
a translation of README.md.

## Pull requests

The pull request template asks what the change does, why it is needed and how you tested
it. Refer to related issues with `Refs #N` and do not write `Fixes #N`. Acceptance tests
run on the main branch, so an issue about an acceptance case is closed by hand after a run
on main passes and its evidence is linked.

A pull request runs `.github/workflows/ci.yml`, and a newer push to it cancels the older run.
Its `e2e-kind` job runs `kind`, `demo`, `g1-kind` and `relay-rules`, the jobs that need kind
clusters, from `.github/workflows/e2e-kind.yml`. For a push to main, `ci.yml` runs its jobs but
`e2e-kind`, `g2-path` and `dco`, and `.github/workflows/ci-kind.yml` runs the kind jobs,
`upgrade-kind` and `upgrade-g3`. Pushes to main share one group in each of the two workflows: the run in
progress finishes, only the newest push waits, and GitHub cancels an older waiting run. A
commit whose run was cancelled that way has no results of its own; when a later run fails,
the maintainers run the failed job on the commits in between to find the merge that broke it.

The workflows of a pull request from a fork start after a maintainer approves the run, and
all of its jobs run on GitHub-hosted runners. For a pull request from a branch of this
repository and for a push to main, the jobs of `.github/workflows/ci.yml` that need no
container runtime (`changes`, `verify`, `lint`, `vuln`, `unit`, `workflow-lint`, `dco`,
`state-compat` and `ci-ok`) may run on runners that the maintainers host, with the same steps
and without a cache. So may `media`, `rollback` and `images`, and for a pull request from this
repository also the `g1-kind` legs that `e2e-kind.yml` lists in its `runs-on`, with rootless
podman in place of docker. Every other job of these workflows runs on GitHub-hosted runners.

## Issues

Please open issues with the forms in this repository. An acceptance case that does not pass
on main has one open issue at a time. If the case fails again, add the new evidence to that
issue. [docs/acceptance.md](docs/acceptance.md) shows the status of every case.
The "good first issue" and "help wanted" labels follow the Kubernetes
[help wanted guidelines](https://www.kubernetes.dev/docs/guide/help-wanted/). Labels are set
by hand here, since the `/help` and `/good-first-issue` commands on that page do not work in
this repository. Whoever triages an issue removes `needs-triage` when adding a `triage/`
label.

Please do not report a security problem in a public issue. [SECURITY.md](SECURITY.md)
explains how to report it privately.
