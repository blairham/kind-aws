# AGENTS.md — kind-eks

A kind cluster shaped like EKS, with stand-ins for RDS, S3, ECR, EKS Pod Identity, the AWS Load Balancer Controller and
GPU node groups. README.md describes what each stand-in does. The parent `AGENTS.md` (blairham) applies.

Status: prepared for a **public** repository, `blairham/kind-eks` (not created yet). It is governed by the
`blairham/.github` baseline like the other public Go tools: `make sync REPO=kind-eks` there renders its lint,
pre-commit, Renovate, CodeQL and Scorecard config, and the hand-written workflows call that baseline's reusable
`go-ci.yml` and `go-release.yml`. Never hand-edit a synced file; change the baseline and re-sync.

## Quick reference

| make | does |
| --- | --- |
| `build` | `build/kind-eks` |
| `image` | `kind-eks:<version>` and `kind-eks:dev`, the image the webhook, agent, load balancer controller and proxies run from |
| `docs` | regenerate `docs/cli.md` from the commands' help (`TestCLIReferenceIsCurrent` fails while it is stale) |
| `test`, `vet`, `fmt`, `tidy` | as everywhere |

## Layout

- `command/` — the CLI (hashicorp/cli + go-flags, Nomad style, as kind-compose). Hidden commands `webhook`, `agent`,
  `lb-controller`, `proxy` and `alb` are the processes the image runs.
- `internal/cluster` — kind cluster creation (node groups → workers with labels and kubeadm taints) and image loading.
- `internal/addons` — every add-on's objects, applied with server-side apply (field manager `kind-eks`).
- `internal/podidentity` — the webhook (EKS's env, projected token with audience `pods.eks.amazonaws.com`, plus
  `AWS_ENDPOINT_URL_S3`) and the agent (TokenReview → association → keys).
- `internal/alb` — the ALB stand-in's router: Ingresses of class alb → listener rules in the AWS Load Balancer
  Controller's order (`Build`), served per port; it owns its LoadBalancer Service (`kind-eks/alb`, kind-eks's own
  class), whose ports follow the listeners, and writes the address into each served Ingress's status. HTTPS
  listeners (the ACM stand-in) serve cert-manager Certificates it makes in `kind-eks` for each Ingress's hosts, from
  the `kind-eks-ca` ClusterIssuer (`internal/addons/certmanager.go`, cert-manager's manifest embedded gzipped: the
  synced hook caps files at 500 KB). **Trusting the CA is only ever `kind-eks trust`**, never create/install: it
  changes the user's keychain. Tests reach it through `trustCommands` and never run it.
- `internal/lb` — the load balancer controller (Docker Engine API over the socket; no docker CLI in the image).
- `internal/s3sync` — admin access to the S3 stand-in (bucket creation, `s3 sync`).
- `internal/registry` — `kind-eks push`: `docker save` for the engine's platform, then go-containerregistry into the
  ECR stand-in. `internal/cluster/mirror.go` writes each node's `hosts.toml`.

## Conventions

- **Never change the user's current context.** create/install merge `kind-<name>` into the user's kubeconfig (KUBECONFIG's, else `~/.kube/config`) with kind-compose's `exportContext` semantics: same-name entries replaced, everything else and the current context untouched. `-no-merge-context` opts out.
- **Keys survive re-installs**: `sharedConfig` reads the `pod-identity` Secret first, and is built once per install
  so the S3 identities and the agent agree (two independent builds on a first install was a real bug).
- kind-eks's own pods do not tolerate node-group taints, except the agent DaemonSet, which must run everywhere.
- **The ECR stand-in replaces the registry, never fronts it**: each `hosts.toml` sets `server` to the stand-in and has
  no `[host]` entries, so a missed pull fails instead of reaching AWS (`TestHostsTOMLReplacesTheRegistry`). kind's
  node image ships `config_path = ''`, so `KindConfig` always patches it; install refuses an older cluster rather
  than writing mirrors its containerd would ignore.
- The S3 stand-in is SeaweedFS, pinned: MinIO's images are no longer pullable (Docker Hub removed, quay needs auth).

## Releases

release-please from the first commit (`initial-version` 0.0.0, empty manifest): merging its pull request tags
`vX.Y.Z` and runs `release.yml`, which publishes the archives, the Homebrew formula with bottles, and the multi-arch
image `ghcr.io/blairham/kind-eks:X.Y.Z`, all signed and attested (SECURITY.md). A released binary defaults
`-image` to that image (`DefaultImage`); anything that is not a plain `X.Y.Z` build uses `kind-eks:dev`. PR titles are
Conventional Commits (CONTRIBUTING.md).

## Testing

Unit tests cover the CLI plumbing; the add-ons are tested against a real cluster. When changing one, prove it both
ways: an associated service account reads its bucket and a `default` one gets no credentials; a read-only role's
write is refused; the RDS endpoint name resolves in-cluster and logs in as the master user; a pushed ECR image runs, an
unpushed one fails with NotFound, and with the mirror removed the pushed one fails against AWS (the control).
