# kind-aws

[![CI](https://github.com/blairham/kind-aws/actions/workflows/ci.yml/badge.svg)](https://github.com/blairham/kind-aws/actions/workflows/ci.yml)
[![Release](https://img.shields.io/github/v/release/blairham/kind-aws?sort=semver)](https://github.com/blairham/kind-aws/releases/latest)
[![CodeQL](https://github.com/blairham/kind-aws/actions/workflows/codeql.yml/badge.svg)](https://github.com/blairham/kind-aws/actions/workflows/codeql.yml)
[![OpenSSF Scorecard](https://api.scorecard.dev/projects/github.com/blairham/kind-aws/badge)](https://scorecard.dev/viewer/?uri=github.com/blairham/kind-aws)
[![Go version](https://img.shields.io/github/go-mod/go-version/blairham/kind-aws)](go.mod)
[![License: Apache-2.0](https://img.shields.io/badge/license-Apache--2.0-blue.svg)](LICENSE)

A local AWS. Today that is a kind cluster shaped like an EKS cluster, with local stand-ins for the AWS services EKS workloads depend on, so
the same manifests (or the same compose project through [kind-compose](https://github.com/blairham/kind-compose))
run on your machine exactly as they run on EKS: same node groups, storage classes, load balancer class, database
hostname, bucket name and Pod Identity association.

| On EKS | kind-aws stand-in |
| --- | --- |
| Managed node groups (labels, taints) | A kind worker per node, labeled `eks.amazonaws.com/nodegroup=<group>` plus the group's labels and taints |
| GPU node group + NVIDIA device plugin | `nvidia.com/gpu` advertised on the group's nodes (the pods run on the CPU) |
| metrics-server add-on | metrics-server, always (pinned release manifest, `--kubelet-insecure-tls` for kind's kubelets) |
| EBS CSI storage classes (`gp3`, ...) | Classes of those names on kind's local-path provisioner |
| AWS Load Balancer Controller (`service.k8s.aws/nlb`) | A controller beside the nodes that publishes each LoadBalancer Service's ports on this machine and writes the address to its status |
| AWS Load Balancer Controller, ALB (`ingressClassName: alb`) | With `loadBalancer.alb`, a router in the cluster serves every alb Ingress's HTTP listeners (`listen-ports`) on this machine, in the controller's rule order, and writes the address to its status |
| ACM (certificates on an ALB's HTTPS listeners) | With `loadBalancer.alb`, cert-manager and a CA of the cluster's own: an Ingress's `certificate-arn` (or its hosts, as ACM's discovery) gets a certificate for its hosts, served on its HTTPS listeners. `kind-aws trust` makes this machine trust the CA |
| RDS (MySQL) | A MySQL per instance with RDS's master user; CoreDNS answers the **real endpoint name** with it, so `DB_HOST` is unchanged |
| ElastiCache (Valkey, Redis OSS; cluster mode disabled) | A primary and `numCacheClusters - 1` read replicas per replication group; CoreDNS answers the **real primary and reader endpoint names**, transit encryption serves TLS on the same port from the cluster's CA, and the AUTH token is required as AWS requires it |
| S3 | An S3 API (SeaweedFS) with the same bucket names, published on this machine |
| ECR | A registry every node pulls the ECR registries' images from, by their ECR names, and nothing else: an image never pushed fails to pull, as one missing from ECR does. `kind-aws push` fills it from docker |
| EKS Pod Identity | A webhook that gives pods running as an associated service account EKS's environment and token, and an agent at `169.254.170.23` that exchanges the token for the role's credentials, allowed exactly the buckets the association names |

## Use

```sh
kind-aws create -c kind-aws.yml  # the cluster and every add-on; run again to update
kubectl --context kind-<name> get nodes
kind-aws push <account>.dkr.ecr.<region>.amazonaws.com/app:v1                      # into the ECR stand-in; pods pull it by that name
kind-aws load -node-group default <account>.dkr.ecr.<region>.amazonaws.com/app:v1   # or side-load it, with no ecr: section
kind-aws s3 sync ./data s3://my-bucket/data                                         # seed a bucket
kind-aws trust                                                                      # trust the ACM stand-in's CA (asks for your password)
eval "$(kind-aws s3 env)"; aws s3 ls                                                # the S3 stand-in from this machine
kind-aws status                                                                     # every published port reaches the cluster
kind-aws delete
```

## Install

```sh
brew install blairham/tap/kind-eks   # until the first kind-aws release: the formula is still kind-eks
make install          # from a checkout, into $(go env GOPATH)/bin, with kind-eks beside it
```

Needs docker (colima, Docker Desktop, ...) and nothing else: kind is used as a library. A release pulls its own
image, `ghcr.io/blairham/kind-aws:<version>`, the first time it needs it. A build from a checkout uses the locally
built `kind-aws:dev`, so run `make image` first (or pass `-image`).

See [docs/cli.md](docs/cli.md) for every command and option, [CONTRIBUTING.md](CONTRIBUTING.md) before opening a
pull request, and [SECURITY.md](SECURITY.md) for what kind-aws can touch and how to verify a release.

## Renamed from kind-eks

kind-aws was called kind-eks. The old name still works: `make install` lays down a `kind-eks` symlink beside
`kind-aws`, and the help names whichever one you typed. `kind-aws.yml` is read first and `kind-eks.yml` is still
read when it is the only one there, and a `KIND_EKS_*` variable is still read when its `KIND_AWS_*` name is unset.

What moved for good is everything a cluster holds: the namespace, labels, field manager, CoreDNS blocks,
ClusterIssuer (`kind-aws-ca`), load balancer class (`kind-aws/alb`) and the containers beside the nodes are all named
`kind-aws` now. **A cluster created by kind-eks must be recreated**: `install` (and `create` over it) refuses it
rather than half-migrating it, and `delete` removes it along with kind-eks's containers. Re-run `kind-aws trust`
afterwards if you trusted the old cluster's CA.

## Kubeconfig

Every command that finds the cluster running and reachable (`create`, `install`, `status`, `load`, `push`, `s3`,
`trust`, `kubeconfig`) makes sure your kubeconfig (`KUBECONFIG`'s, else `~/.kube/config`) has the context
`kind-<name>`, so kubectl and k9s see it. A missing context is added back and a stale one (docker restarted and the API
server moved to another port) is updated, with a line on stderr; when it is already right nothing is written or
printed. Nothing else in your kubeconfig changes, and kind-aws never changes your current context. `delete` removes
the context. `-no-merge-context` leaves your kubeconfig alone for that one command. kind-aws also keeps its own copy
in `$XDG_STATE_HOME/kind-aws/<name>/kubeconfig` (or wherever `-kubeconfig` says), which `status`, `load`, `s3` and
`trust` connect through; the same commands keep its `kind-<name>` entry current too, whatever `-no-merge-context`
says, so they follow the API server to its new port after docker restarts without re-running `install`.

## kind-aws.yml

```yaml
name: forever                  # kind cluster "forever", context kind-forever
region: us-east-1
nodeGroups:
  - name: default
  - name: gpu
    labels: { forever/workload: gpu }
    taints: [{ key: nvidia.com/gpu, value: "true", effect: NoSchedule }]
    gpus: 1
storageClasses: [gp3]
loadBalancer:
  classes: [service.k8s.aws/nlb]
  address: 127.0.0.1           # where published ports bind, and the Service status address
  alb:                         # serve Ingresses of class alb (omit to leave them alone)
    ports: { "80": 8080 }      # optional: publish listener port 80 on 8080 here
    default: false             # true: alb is the default IngressClass
rds:
  - endpoint: app-db.abc123.us-east-1.rds.amazonaws.com
    version: "8.4"
    masterUsername: admin
    masterPassword: ${RDS_PASSWORD}     # expanded from the environment at install
    parameters:                         # the DB parameter group, as mysqld options
      log_bin_trust_function_creators: "1"
elasticache:                            # aws_elasticache_replication_group's names and AWS's rules
  - replicationGroupId: my-redis        # optional; must be the group the endpoint names
    primaryEndpoint: master.my-redis.abc123.use1.cache.amazonaws.com
    readerEndpoint: replica.my-redis.abc123.use1.cache.amazonaws.com   # optional
    engine: valkey                      # or redis
    engineVersion: "8.0"                # one ElastiCache offers for the engine
    port: 6379
    numCacheClusters: 2                 # the primary and one read replica (1 to 6)
    transitEncryptionEnabled: true      # TLS on the same port, as AWS does
    authToken: ${REDIS_AUTH_TOKEN}      # AWS allows it only with transit encryption; so does kind-aws
    parameters:                         # the cache parameter group
      maxmemory-policy: allkeys-lru
s3:
  buckets: [my-bucket]
ecr:
  registries: [123456789012.dkr.ecr.us-east-1.amazonaws.com]  # the nodes pull these from the stand-in
  port: 5001                    # published on this machine: docker push 127.0.0.1:5001/<repo>:<tag> works too
podIdentity:
  - namespace: app
    serviceAccount: data-sync
    roleArn: arn:aws:iam::000000000000:role/data-sync
    s3: { read: [my-bucket] }
```

## How the pieces run

One binary and one image (`ghcr.io/blairham/kind-aws`, distroless). In the cluster's `kind-aws` namespace: the webhook
Deployment, the agent DaemonSet (host network, on every node), SeaweedFS, the registry, one MySQL StatefulSet per RDS
instance, and a primary and a replica Deployment per ElastiCache replication group. Each node's containerd reads
`/etc/containerd/certs.d`, where every ECR registry's `hosts.toml` names the registry's cluster IP as its server (a
cluster created by kind-aws before 0.1.0 lacks that, and must be recreated to use `ecr:`).
With `loadBalancer.alb`, the ALB router (`kind-aws alb`, a Deployment in `kind-aws`) and the `alb` IngressClass.
Beside the nodes, on the `kind` docker network: the load balancer controller container and one proxy container per
LoadBalancer Service. Generated keys and the webhook's certificate are kept across `install`s.

When docker runs in a VM (Colima, Docker Desktop), a published port that another process on this machine already
holds is accepted by docker and silently reaches that other process. `create`, `install` and `kind-aws status` probe
every published port from this machine, and name the process when the answer is not the cluster's proxy. A Service
whose port docker refuses outright gets no address in its status.

### The ALB stand-in

An Ingress written for EKS runs unchanged: the router serves every Ingress of class `alb` (also by the
`kubernetes.io/ingress.class` annotation, or with no class when `alb.default` is set) on the load balancer address, one
listener per HTTP port in `alb.ingress.kubernetes.io/listen-ports` (80 when it is unset), and publishes those ports
through the load balancer stand-in, so `kind-aws status` checks them too. Rules are evaluated as the AWS Load Balancer
Controller orders them: by `group.order`, then by namespace and name, then rules and paths as written; `Prefix` `/p`
matches `/p` and `/p/...`, `Exact` only itself, and `ImplementationSpecific` is an ALB path pattern (`*`, `?`).
Host rules take ALB host patterns. `actions.<name>` annotations (`use-annotation` backends) do forward (weighted, to
Services), redirect and fixed-response. A request no rule matches gets a 404; a backend that cannot be reached, a 502.

Every alb Ingress shares one address, where on EKS each Ingress or group gets its own load balancer: two that use the
same port and overlapping rules meet in one rule list, ordered as above. AWS-only annotations (scheme, target type,
subnets, health checks, load balancer name and attributes) are ignored; `conditions.<name>` is reported in the
router's log and skipped. The listener ports must be free on this machine: `alb.ports` moves one.

### The ACM stand-in

HTTPS listeners (`{"HTTPS": 443}` in `listen-ports`, or 443 alone when `certificate-arn` is set and `listen-ports` is
not) serve a certificate issued by cert-manager (installed with `loadBalancer.alb`, pinned) from the cluster's own CA,
`kind-aws <name> CA`. The ARN's value is not read: the certificate is for the Ingress's hosts (`spec.tls` and its
rules), or for `localhost` and the address when it names none. An HTTPS listener with neither an ARN nor a host is
skipped, as ACM's discovery would find nothing. A listener offers every certificate of the Ingresses on it and
picks by SNI. `ssl-redirect` sends every request on the HTTP listeners to HTTPS with a 301.

Clients reject the certificates until this machine trusts the CA: `curl -k`, `curl --cacert <(kind-aws trust -print)`,
or `kind-aws trust` once, which adds it to the login keychain on macOS (and prints the root commands elsewhere).
`create` and `install` never change what this machine trusts. The CA is kept across `install`s; `kind-aws trust
-remove` takes it out again.

### The ElastiCache stand-in

Each `elasticache:` entry is a replication group with cluster mode disabled, declared with CreateReplicationGroup's
field names, and checked with its rules: `engine` is `valkey` or `redis`, `engineVersion` is one ElastiCache offers
(Valkey 7.2 to 9.2; Redis OSS 4.0.10, 5.0.6, 6.0, 6.2 or 6.x, 7.0 and 7.1), the replication group (the endpoint's first label,
or its second after `master.`) is 1 to 40 letters, digits or hyphens starting with a letter, `numCacheClusters` is 1 to
6, and `authToken` needs `transitEncryptionEnabled` and is 16 to 128 printable characters whose only non-alphanumerics
are `! & # $ ^ < > -`. Each version runs the official `valkey/valkey` or `redis` image, pinned; ElastiCache's Valkey
8.2 runs Valkey 8.1 (it is 8.1 plus valkey-search, which is not carried) and Redis OSS 7.1 runs 7.0.

The config is declarative and AWS-shaped: each field is an `aws_elasticache_replication_group` argument (or attribute)
in camelCase, so translating to and from Terraform, or from `terraform show -json`, is one to one:

| kind-aws.yml | Terraform (`aws_elasticache_replication_group`) | ElastiCache API |
| --- | --- | --- |
| `replicationGroupId` | `replication_group_id` | `ReplicationGroupId` |
| `primaryEndpoint` | `primary_endpoint_address` (attribute) | `NodeGroups[0].PrimaryEndpoint.Address` |
| `readerEndpoint` | `reader_endpoint_address` (attribute) | `NodeGroups[0].ReaderEndpoint.Address` |
| `engine` | `engine` | `Engine` |
| `engineVersion` | `engine_version` (not `engine_version_actual`) | `EngineVersion` |
| `port` | `port` | `Port` |
| `numCacheClusters` | `num_cache_clusters` | `NumCacheClusters` |
| `transitEncryptionEnabled` | `transit_encryption_enabled` | `TransitEncryptionEnabled` |
| `authToken` | `auth_token` | `AuthToken` |
| `parameters` | the `parameter` blocks of the `aws_elasticache_parameter_group` that `parameter_group_name` names | `ModifyCacheParameterGroup`'s `ParameterNameValues` |

Arguments with nothing to stand in for locally (`node_type`, `description`, subnet and security groups, snapshots,
`at_rest_encryption_enabled`, `multi_az_enabled`, `automatic_failover_enabled`) are not part of the config. IAM
authentication (#26) will come as ElastiCache users, as `aws_elasticache_user` with `authentication_mode { type = "iam"
}` and the group's `user_group_ids`; localiam runs only for a group that has such a user.

The primary endpoint name reaches the primary. The reader endpoint name reaches the read replicas, which replicate from
the primary and refuse writes with `READONLY`; with `numCacheClusters: 1` it reaches the primary, as AWS's does.
Servers keep nothing on disk and evict with `volatile-lru`, ElastiCache's defaults, and then apply `parameters`.

With `transitEncryptionEnabled`, every node serves TLS on `port` (a plaintext client is refused) with a certificate for
the endpoint names from the cluster's CA, `kind-aws <name> CA`, which cert-manager installs. Clients that verify the
certificate need that CA: its `ca.crt` is in the `kind-aws/elasticache-<id>-tls` Secret, and `kind-aws trust` makes
this machine trust it. That is the one setting a client changes: AWS's certificates chain to a public CA.

Not emulated for ElastiCache: cluster mode enabled (the `clustercfg.` endpoint and shards), IAM authentication and RBAC
users, `TransitEncryptionMode: preferred`, Multi-AZ failover, backups, and TLS on Redis OSS 4.0.10 and 5.0.6 (their
images cannot serve it, so kind-aws refuses the pair).

Not emulated: ECR authentication and image digests (`kind-aws push` re-serializes the manifest, so pin tags, not
digests), IAM policy beyond bucket read/write, security groups, IRSA, and credential expiry
(issued credentials state a six-hour expiry; the keys behind them are long-lived).
