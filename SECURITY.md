# Security Policy

kind-aws is a **local test tool**. Its stand-ins imitate AWS services so workloads run unchanged on a laptop; they
are not security boundaries. The credentials it issues are local (a pod's last six hours; the S3 admin's and a
services instance's do not expire), its databases and buckets hold whatever you seed them with, and it is built for
clusters on machines and networks you control. Never expose what it publishes beyond your machine, and never point it
at real credentials or data you cannot afford to have on a local disk.

## What kind-aws can do

`kind-aws` runs **as you** and drives your container runtime and the cluster it creates:

- **It runs containers.** Through the kind library and the docker CLI it creates the kind cluster's node containers
  (a control plane, plus one per node in each node group). Beside them, on docker's `kind` network, it runs:
  - the **load balancer controller**, which has the docker socket mounted and runs as root. That is equivalent to
    root on the docker host. It needs the socket to start and stop one proxy container per LoadBalancer Service;
  - those **proxy containers**, which publish each Service's ports on `loadBalancer.address` (default
    `127.0.0.1`).
- **It runs privileged workloads in the cluster** (namespace `kind-aws`):
  - the **Pod Identity agent**, a DaemonSet on the host network, as root with `NET_ADMIN`. It adds `169.254.170.23`
    to each node's loopback interface and may create TokenReviews;
  - a **mutating admission webhook** that changes pods in every namespace except `kube-system` and `kind-aws`, but
    only pods running as a service account `kind-aws.yml` associates;
  - **MySQL and SeaweedFS**;
  - **metrics-server**, in `kube-system`.

  It also edits CoreDNS's Corefile, inside a marked block, so each RDS endpoint name resolves in the cluster.
- **It holds local secrets** in the cluster's Secrets: the RDS stand-ins' master password, which you supply, and the
  S3 stand-in's generated keys. They never leave the cluster except through `kind-aws s3 env`, which prints the
  S3 admin keys for your shell.
- **It writes** the cluster's kubeconfig (`$XDG_STATE_HOME/kind-aws/<name>/kubeconfig`, or `-kubeconfig`;
  directories `0700`, files `0600`). `create` and `install` also add that one context, `kind-<name>`, to your own
  kubeconfig, replacing only entries of that name, and `delete` removes it. It **never changes your current
  context**, and it never modifies or deletes a cluster it did not create.
- **Network**: the local docker daemon, the cluster it created, and image pulls: its own image from `ghcr.io`, plus
  SeaweedFS, MySQL and metrics-server. Nothing in kind-aws talks to AWS.

## Supported versions

kind-aws is pre-stable (`v0.x`). Only the latest release receives fixes.

## Verifying a release

Releases are signed with [cosign](https://github.com/sigstore/cosign) keyless signing: the signature is tied to the
GitHub Actions workflow that built the release, not to a key someone could leak. `.github/workflows/release.yml`
runs the shared workflow in [blairham/.github](https://github.com/blairham/.github)
(`.github/workflows/go-release.yml`), so the signing identity is that shared workflow; the certificate also names this
repository. A release is built by a workflow running on `main` (release-please merges and tags, then calls it), so
the certificate names `main` as its ref and the release's commit as its SHA: pin the SHA, which ties the signature to
exactly that tag.

**Downloads.** `checksums.txt` is signed; it lists the digest of every archive. Verify the signature, then the
archives against it:

```sh
VERSION=v0.0.0
SHA=$(gh api "repos/kindstack-io/kind-aws/commits/$VERSION" --jq .sha)
cosign verify-blob \
  --certificate-identity-regexp '^https://github\.com/blairham/\.github/\.github/workflows/go-release\.yml@' \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com \
  --certificate-github-workflow-repository kindstack-io/kind-aws \
  --certificate-github-workflow-sha "$SHA" \
  --bundle checksums.txt.sigstore.json checksums.txt
sha256sum --check --ignore-missing checksums.txt
```

**The image** (`ghcr.io/kindstack-io/kind-aws`, which `create` and `install` load into the cluster) is signed by digest
in every release after v0.0.0 (v0.0.0's image carries only the provenance below). Releases made before the
repository moved to kindstack-io published it as `ghcr.io/blairham/kind-aws`; for those, use `blairham/kind-aws`
wherever `kindstack-io/kind-aws` appears below. Its tags carry no `v`:

```sh
cosign verify "ghcr.io/kindstack-io/kind-aws:${VERSION#v}" \
  --certificate-identity-regexp '^https://github\.com/blairham/\.github/\.github/workflows/go-release\.yml@' \
  --certificate-github-workflow-repository kindstack-io/kind-aws \
  --certificate-github-workflow-sha "$SHA" \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com
```

**Provenance.** Every archive and the image's multi-arch index carry SLSA build provenance, generated by
[`actions/attest-build-provenance`](https://github.com/actions/attest-build-provenance) in the release workflow and
stored in the repository's attestations:

```sh
gh attestation verify kind-aws_Darwin_arm64.tar.gz --repo kindstack-io/kind-aws \
  --signer-workflow blairham/.github/.github/workflows/go-release.yml
gh attestation verify "oci://ghcr.io/kindstack-io/kind-aws:${VERSION#v}" --repo kindstack-io/kind-aws \
  --signer-workflow blairham/.github/.github/workflows/go-release.yml
```

## Reporting a vulnerability

**Do not open a public issue.** Report it privately through GitHub:
[Security → Report a vulnerability](https://github.com/kindstack-io/kind-aws/security/advisories/new).

Please include the affected version or commit, what an attacker can do, and the steps to reproduce. You should
receive a response within a week.

In scope, among others:

- kind-aws modifying or deleting a cluster, container, kube context or kubeconfig entry it did not create, or
  changing your current context;
- the Pod Identity agent issuing a role's credentials to a pod whose service account is not associated with it, or
  for a token that is not a valid, unexpired service-account token for `pods.eks.amazonaws.com`;
- an S3 stand-in identity allowed a bucket or an action its association does not grant;
- the webhook mutating a pod whose service account has no association;
- a port published on an address other than `loadBalancer.address`;
- a state file or kubeconfig created readable by other users.

Out of scope: the stand-ins being weaker than AWS by design, as listed at the top and in the README (long-lived
keys, no IAM policy beyond bucket read and write, no TLS to the stand-ins), and what your own workloads do inside
the cluster.
