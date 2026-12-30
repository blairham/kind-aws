# AGENTS.md — kind-aws

**kind-aws has moved to [localcloud-io/localcloud-aws](https://github.com/localcloud-io/localcloud-aws).** It lives on
there as the `eks/` module (`github.com/localcloud-io/localcloud-aws/eks`, copied without history at 541fde6), with
its image `ghcr.io/localcloud-io/localcloud-aws-eks` and the plugins `localcloud-io/cluster/provider/kind-aws` and
`localcloud-io/cluster/addon/eks`. This repository is in its **maintenance-only end state**: its last release says
where kind-aws went, and nothing more is built here. The parent `AGENTS.md` (blairham) applies.

## For agents

- **No feature work here.** A feature, a bug fix in the add-ons or the provider, a new stand-in, a docs change about
  how kind-aws works: all of it goes to localcloud-aws (its `AGENTS.md`, section "The eks module", and `docs/eks/`).
  File it there, not here.
- What may still land here: a fix to the move notice or the migration table in README.md, and a fix a security
  report needs for users still on the last release. Anything else, ask first.
- **The move notice is an interface.** Every command people run prints `movedNotice` (`command/commands.go`) as one
  line on stderr, before anything else; the hidden commands (the image's own processes) print nothing.
  `TestEveryCommandSaysKindAWSHasMoved` holds that stdout, exit codes and `-json` output are unchanged. Keep it so.
- Exit codes and `-json` shapes never change meaning (`command/exit.go`, `TestExitCodesAreStable`).
- **Archiving** the repository happens later and only on Blair's go-ahead. Do not archive it, delete its images,
  releases or the `kind-compose/provider/kind-aws` plugin: users pin them.
- The kind-aws issues still open belong to localcloud-aws; re-file one there (with a line
  "Moved from blairham/kind-aws#N") and close it here with a link.

## Quick reference

| make | does |
| --- | --- |
| `build` | `build/kind-aws` |
| `test`, `vet`, `fmt`, `tidy` | as everywhere, in both modules (the root and `addons/`) |
| `docs` | regenerate `docs/cli.md` from the commands' help (`TestCLIReferenceIsCurrent` fails while it is stale) |

The repository is still governed by the `blairham/.github` baseline (`make sync REPO=kind-aws` there renders its lint,
pre-commit, Renovate, CodeQL and Scorecard config). Never hand-edit a synced file.

## Layout

`command/` is the CLI, `provider/` the cluster-providers provider, `addons/` a Go module of its own (the add-ons and
data services), `internal/` the kind side, `e2e/` the real-cluster tests. Their current versions, and the long form of
each rule they kept, are in localcloud-aws's `eks/` and its `AGENTS.md`.

## Releases

release-please (`release.yml`): merging its pull request tags `vX.Y.Z` and publishes the archives, the image
`ghcr.io/blairham/kind-aws:X.Y.Z` and the `kind-compose/provider/kind-aws` plugin, signed (SECURITY.md). Only `feat`,
`fix` and `deps` commits open a release; CHANGELOG.md is release-please's. PR titles are Conventional Commits.

## Testing

Unit tests need no docker or cluster (`make test`). The `e2e` package (`.github/workflows/e2e.yml`) drives the built
binary against real kind clusters and skips unless `KIND_AWS_E2E=1`; leave it to CI.
