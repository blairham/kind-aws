# Contributing

Thank you for considering a contribution. Please read the two rules below before opening a pull
request -- both are non-negotiable.

## 1. Behave like EKS, and never touch what kind-aws did not create

kind-aws's promise is that a workload written for EKS runs unchanged on it: the same node labels and taints, storage
class names, load balancer class, RDS hostname, bucket names and Pod Identity contract. A stand-in that answers
differently from the AWS service it replaces needs a design discussion in an issue first; where it cannot match AWS
(IAM policy, TLS, credential expiry), the README says so rather than the stand-in pretending. And kind-aws must
never change the current kube context, or touch a cluster, container or kubeconfig entry it did not create. See
[`SECURITY.md`](SECURITY.md).

## 2. The Contributor License Agreement

Contributions require a signed CLA; the text is in [`CLA.md`](CLA.md).

**Why.** The project may need to offer different licensing terms in future. That is only possible
if one party can license the whole work, and copyright in a contribution stays with its author
unless licensed onward.

The CLA does **not** take your copyright. You keep it; you grant a license broad enough to include
sublicensing, and you affirm the work is your own -- including that no employer holds rights to it.

## Practical

- Open an issue before a large change, so the design can be agreed first.
- Work on a branch and open a pull request against `main`. Pull requests are squash-merged, with
  the title as the commit subject.
- **The pull request title is a [Conventional Commit](https://www.conventionalcommits.org/en/v1.0.0/)**,
  and it is the changelog entry and the version bump: release-please reads the squash-merged
  subjects. The required **PR title** check fails one that is not.

  | Title | Bump | [`CHANGELOG.md`](CHANGELOG.md) |
  |---|---|---|
  | `feat!:` / `fix!:` (any type with `!`) | minor before 1.0, then major | ⚠ Breaking Changes |
  | `feat:` | minor | Added |
  | `fix:` (a compatible security fix too) | patch | Fixed |
  | `perf:` / `revert:` | patch | Performance / Reverted |
  | `docs:` `ci:` `build:` `refactor:` `test:` `chore:` `style:` | none | hidden |

  The text after the colon is the entry, so write it for someone upgrading.
- Commit messages explain the **why**, not a restatement of the diff.
- Commits must be signed.
- Every `.go` file carries the two-line SPDX header; the pre-commit hook fails without it.
- A new or changed command needs `make docs`: `docs/cli.md` is generated from the commands' help,
  and `TestCLIReferenceIsCurrent` fails while it is out of date.
- `pre-commit install` once per checkout. The hooks format, lint and scan for secrets on every
  commit; never bypass them with `--no-verify`.
- `go test -race ./...` must pass without docker or a cluster, and must never touch your real
  kubeconfig or clusters: point `KUBECONFIG` and `XDG_STATE_HOME` at `t.TempDir()`.
  **New functionality comes with tests in the same pull request.** A bug fix comes with the test
  that would have caught it. Anything that parses user input has a fuzz target.
- A change to an add-on is also run against a real cluster on a scratch name (`kind-aws create
  -no-merge-context` with a throwaway `-kubeconfig`), proved both ways as `AGENTS.md` describes (an
  associated service account gets credentials and a `default` one does not, a write a role lacks is
  refused, ...), and the pull request says what was checked.

## Releases

Releases are release-please's. Every merge to `main` updates one standing pull request,
`chore(main): release X.Y.Z`, with the next version and its `CHANGELOG.md` section. Merging it is
the release: it tags `vX.Y.Z`, and `release-please.yml` calls `release.yml`, which builds, signs and
attests the archives and the image; `publish-plugin.yml` then publishes the plugin. Never tag by hand. `Release-As: X.Y.Z` in a
PR body forces a version. A title that went wrong after the merge is fixed on the merged pull
request: add the messages it should have had between `BEGIN_COMMIT_OVERRIDE` and
`END_COMMIT_OVERRIDE` in its body, **separated by blank lines**. release-please starts at the first
`BEGIN_COMMIT_OVERRIDE` anywhere in the body, so never write that word elsewhere in a PR body.

Please also read the [Code of Conduct](CODE_OF_CONDUCT.md). Security issues go through
[SECURITY.md](SECURITY.md), never a public issue.
