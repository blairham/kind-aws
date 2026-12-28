# kind-aws

[![CI](https://github.com/blairham/kind-aws/actions/workflows/ci.yml/badge.svg)](https://github.com/blairham/kind-aws/actions/workflows/ci.yml)
[![CodeQL](https://github.com/blairham/kind-aws/actions/workflows/codeql.yml/badge.svg)](https://github.com/blairham/kind-aws/actions/workflows/codeql.yml)
[![OpenSSF Scorecard](https://api.securityscorecards.dev/projects/github.com/blairham/kind-aws/badge)](https://scorecard.dev/viewer/?uri=github.com/blairham/kind-aws)
[![Go Reference](https://pkg.go.dev/badge/github.com/blairham/kind-aws/provider.svg)](https://pkg.go.dev/github.com/blairham/kind-aws/provider)
[![Go version](https://img.shields.io/github/go-mod/go-version/blairham/kind-aws)](go.mod)
[![License: Apache-2.0](https://img.shields.io/badge/license-Apache--2.0-blue.svg)](LICENSE)

**kind-aws** is a local AWS. Today that is a kind cluster shaped like an EKS cluster, with local stand-ins for the
AWS services EKS workloads depend on, so the same manifests (or the same compose project through
[kind-compose](https://github.com/blairham/kind-compose)) run on your machine as they run on EKS: same node groups,
storage classes, load balancer class, database hostname, bucket name and Pod Identity association. Its data services
also install on their own into any cluster.

## Why

A workload written for EKS names AWS things: an RDS endpoint, a bucket, an ECR image, a node group label, a load
balancer class, a role its service account is associated with. Run it on a plain local cluster and each of those has
to be rewritten or mocked, and the local copy stops being the thing that ships. kind-aws keeps the names: CoreDNS
answers the **real endpoint names** with local stand-ins, the nodes pull ECR names from a local registry, and Pod
Identity hands pods their role's credentials, which the stand-ins accept and AWS never sees.

It is built to run beside everything else on a laptop, so it **never touches what it did not create**: it never
changes your current kube context, never modifies or deletes a cluster it did not create, and the ECR stand-in
replaces the registry rather than fronting it, so a missed pull fails instead of reaching AWS.

## What works

| | |
|---|---|
| Nodes | EKS managed node groups as kind workers, with EKS's node group, region, zone and instance-type labels, the group's labels and taints, and GPU capacity |
| Load balancers | LoadBalancer Services published on this machine; Ingresses of class `alb` served in the AWS Load Balancer Controller's rule order; HTTPS listeners with certificates from the cluster's CA (ACM) |
| Data services | RDS (MySQL, PostgreSQL, IAM database authentication), ElastiCache (Valkey, Redis OSS, cluster mode, IAM users), MSK (provisioned and Serverless, SCRAM, IAM, mutual TLS, ACLs) and S3, at their AWS names |
| ECR | A registry the nodes pull the ECR names from; `kind-aws push` fills it from docker |
| Identity | EKS Pod Identity with per-pod temporary credentials, associations changed at run time, and an STS stand-in for `GetCallerIdentity` |
| Services in any cluster | The data services as a namespaced instance in any cluster: plain kind, k3s, a vcluster, or a namespace of a shared EKS cluster |
| Libraries | A [cluster-providers](https://github.com/blairham/cluster-providers) provider (`provider`) and an add-on module (`addons`), which kind-compose runs |
| Scripts | `-json` output and exit codes that never change meaning |

The full table of what each AWS service becomes is in [The stand-ins](docs/reference/stand-ins.md).

## Quick start

kind-compose installs the kind-aws command line, the way Terraform installs a provider. A project that runs on
kind-aws through kind-compose does not need this ([kind-compose and cluster-providers](docs/reference/integrations.md));
it is for running kind-aws's own commands. Install kind-compose (`brew install blairham/tap/kind-compose`) and require
kind-aws in your project's `kind-compose.yml`:

```yaml
requires:
  providers:
    kind-compose/provider/kind-aws: "~> 0.16"
```

`kind-compose init` (or the first command that needs it) fetches the signed build from
`ghcr.io/blairham/kind-compose/provider/kind-aws`, verifies it and pins it in `kind-compose.lock`. Run its own command
line at the locked version with `kind-compose plugin exec kind-aws -- <command>`, for example
`kind-compose plugin exec kind-aws -- create -c kind-aws.yml`; `kind-compose providers path kind-aws` prints the binary.
The commands in these docs are written as `kind-aws <command>` for short. From a checkout:

```sh
make install          # a local build, into $(go env GOPATH)/bin, with kind-eks beside it
kind-compose dev link kind-compose/provider/kind-aws "$(go env GOPATH)/bin/kind-aws"   # and have kind-compose run it
```

There is no Homebrew formula any more. If you installed `kind-aws` or `kind-eks` from `blairham/tap`, remove them
(`brew uninstall kind-eks kind-aws`); kind-compose's copy replaces them.

It needs docker (colima, Docker Desktop, ...) and nothing else: kind is used as a library. A release pulls its own
image, `ghcr.io/blairham/kind-aws:<version>`, the first time it needs it. A build from a checkout uses the locally
built `kind-aws:dev`, so run `make image` first (or pass `-image`).

With a [`kind-aws.yml`](docs/reference/config.md) in the current directory:

```sh
kind-aws create                                                                     # the cluster and every add-on; run again to update
kubectl --context kind-<name> get nodes
kind-aws push <account>.dkr.ecr.<region>.amazonaws.com/app:v1                      # into the ECR stand-in; pods pull it by that name
kind-aws load -node-group default <account>.dkr.ecr.<region>.amazonaws.com/app:v1   # or side-load it, with no ecr: section
kind-aws s3 sync ./data s3://my-bucket/data                                         # seed a bucket
eval "$(kind-aws s3 env)"; aws s3 ls                                                # the S3 stand-in from this machine
kind-aws trust                                                                      # trust the ACM stand-in's CA (asks for your password)
kind-aws status                                                                     # every published port reaches the cluster
kind-aws delete
```

[Getting started](docs/getting-started.md) walks through it, from an empty directory to a deleted cluster.

## Renamed from kind-eks

kind-aws was called kind-eks. The old name still works: `make install` lays down a `kind-eks` symlink beside
`kind-aws`, and the help names whichever one you typed. `kind-aws.yml` is read first and `kind-eks.yml` is still
read when it is the only one there, and a `KIND_EKS_*` variable is still read when its `KIND_AWS_*` name is unset.

What moved for good is everything a cluster holds: the namespace, labels, field manager, CoreDNS blocks,
ClusterIssuer (`kind-aws-ca`), load balancer class (`kind-aws/alb`) and the containers beside the nodes are all named
`kind-aws` now. **A cluster created by kind-eks must be recreated**: `install` (and `create` over it) refuses it
rather than half-migrating it, and `delete` removes it along with kind-eks's containers. Re-run `kind-aws trust`
afterwards if you trusted the old cluster's CA.

## How it runs

One binary and one image (`ghcr.io/blairham/kind-aws`, distroless). `create` makes the kind cluster from the file's
node groups, then installs the add-ons into its `kind-aws` namespace: the Pod Identity webhook and agent, the STS
stand-in, SeaweedFS for S3, the ECR registry, and a StatefulSet or Deployment per RDS instance, ElastiCache group and
MSK cluster, each answered by CoreDNS at its AWS names. Beside the nodes, on docker's `kind` network, a load balancer
controller runs one proxy container per LoadBalancer Service to publish its ports on this machine. `create` and
`install` are safe to run again: generated keys and certificates are kept.

Every command that reaches the cluster makes sure your kubeconfig has the context `kind-<name>`, replacing only entries
of that name and never changing your current context; `-no-merge-context` leaves your kubeconfig alone, and `delete`
removes the context. The services commands always take an explicit `-context` and never write a kubeconfig.
[Components](docs/architecture/components.md) has the details and the code layout.

## Documentation

| | |
|---|---|
| [Getting started](docs/getting-started.md) | a cluster with a bucket and an ECR image, used and torn down |
| [kind-aws.yml](docs/reference/config.md) | every section of the file, with its defaults |
| [The stand-ins](docs/reference/stand-ins.md) | what each AWS service becomes, and the ALB and ACM stand-ins |
| [Pod Identity and STS](docs/reference/pod-identity.md) | runtime associations, per-pod credentials, the STS stand-in |
| [RDS](docs/reference/rds.md), [ElastiCache](docs/reference/elasticache.md), [MSK](docs/reference/msk.md) | each data service, how it maps onto Terraform and the AWS API, and what differs |
| [Services in any cluster](docs/reference/services.md) | the data services as a namespaced instance in a cluster kind-aws did not make |
| [kind-compose and cluster-providers](docs/reference/integrations.md) | kind-aws as a kind-compose backend and as a Go library |
| [From scripts](docs/reference/scripting.md) | `-json` and the exit codes |
| [CLI reference](docs/cli.md) | every command and option, generated from the commands' help |
| [Components](docs/architecture/components.md) | what runs where, kubeconfig handling, code layout |
| [Docs index](docs/README.md) | everything above, by kind |

### Known gaps

- **Not emulated anywhere:** ECR authentication and image digests (`kind-aws push` re-serializes the manifest, so pin
  tags, not digests), security groups, IRSA, and IAM policy beyond each stand-in's grants (S3 read and write,
  `rds-db:connect`, `elasticache:Connect`, MSK's `kafka-cluster` statements).
- **No ECR pull-through cache rules**: an image must be pushed before a pod can pull it
  ([#125](https://github.com/blairham/kind-aws/issues/125)).
- **As a cluster provider**, `Ensure` never merges the cluster's context into your kubeconfig, and there is no option
  to ask it to ([#126](https://github.com/blairham/kind-aws/issues/126)).
- **RDS:** MySQL IAM users show as `auth_socket`, not `AWSAuthenticationPlugin`; Postgres has no `rds_superuser` or
  other `rds_*` roles but `rds_iam`, and runs one pinned image per major. See [what differs](docs/reference/rds.md).
- **ElastiCache:** no resharding of an installed cluster, IAM users with cluster mode enabled, `clusterMode:
  compatible`, password-authenticated RBAC users, `TransitEncryptionMode: preferred`, Multi-AZ failover or backups.
- **MSK:** no public access or IPv6 ports, Express brokers, ZooKeeper mode or tiered storage; Serverless has no quotas
  or topic restrictions.
- **Elsewhere:** Java's trust store is not covered by the in-pod CA bundle, and a node is only as big as docker makes
  it (`instanceType` is only a label).

## Tests

```sh
make test     # go test -race in both modules (the root and addons/)
```

Unit tests need no docker or cluster. The add-ons are tested against real clusters by the `e2e` package, which drives
the built binary against kind with `HOME`, `KUBECONFIG` and `XDG_STATE_HOME` in a temporary directory and skips
unless `KIND_AWS_E2E=1`. CI runs it on every pull request (`make e2e` needs docker and `make build image`), and a
wider grid (services and the cluster add-on on plain kind and k3s) nightly. `make docs` regenerates
[docs/cli.md](docs/cli.md), which `TestCLIReferenceIsCurrent` keeps current.

## Contributing

Contributions are welcome: read [CONTRIBUTING.md](CONTRIBUTING.md) first. Contributions require a
signed [CLA](CLA.md), and this project follows a [Code of Conduct](CODE_OF_CONDUCT.md).

## Security

kind-aws is a local test tool: its stand-ins are not security boundaries. Report vulnerabilities privately, never in a
public issue: see [SECURITY.md](SECURITY.md), which also says what kind-aws can touch on your machine. Releases are
signed with cosign; see [Verifying a release](SECURITY.md#verifying-a-release).

## License

[Apache License 2.0](LICENSE). See [NOTICE](NOTICE).
