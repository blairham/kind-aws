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
| Managed node groups (labels, taints, zones, instance types) | A kind worker per node, labeled `eks.amazonaws.com/nodegroup=<group>`, EKS's `topology.kubernetes.io/region` and `zone` (the group's nodes in turn round its zones) and `node.kubernetes.io/instance-type` (only the label: a node is as big as docker makes it), plus the group's labels and taints. The control plane is in the region's first zone |
| GPU node group + NVIDIA device plugin | `nvidia.com/gpu` advertised on the group's nodes (the pods run on the CPU) |
| metrics-server add-on | metrics-server, always (pinned release manifest, `--kubelet-insecure-tls` for kind's kubelets) |
| EBS CSI storage classes (`gp3`, ...) | Classes of those names on kind's local-path provisioner |
| AWS Load Balancer Controller (`service.k8s.aws/nlb`) | A controller beside the nodes that publishes each LoadBalancer Service's ports on this machine and writes the address to its status |
| AWS Load Balancer Controller, ALB (`ingressClassName: alb`) | With `loadBalancer.alb`, a router in the cluster serves every alb Ingress's HTTP listeners (`listen-ports`) on this machine, in the controller's rule order, and writes the address to its status |
| ACM (certificates on an ALB's HTTPS listeners) | With `loadBalancer.alb`, cert-manager and a CA of the cluster's own: an Ingress's `certificate-arn` (or its hosts, as ACM's discovery) gets a certificate for its hosts, served on its HTTPS listeners. `kind-aws trust` makes this machine trust the CA |
| RDS (MySQL, PostgreSQL) | A MySQL or Postgres per instance with RDS's master user; CoreDNS answers the **real endpoint name** with it, so `DB_HOST` is unchanged; with `iamDatabaseAuthenticationEnabled`, RDS IAM auth tokens through localiam |
| ElastiCache (Valkey, Redis OSS) | A primary and `numCacheClusters - 1` read replicas per replication group, or with cluster mode enabled shards of a primary and replicas; CoreDNS answers the **real primary, reader, configuration and node endpoint names**, transit encryption serves TLS on the same port from the cluster's CA, and the AUTH token is required as AWS requires it |
| MSK (provisioned and Serverless) | A Kafka broker pod per broker (three for a Serverless cluster, behind its bootstrap name) (KRaft, the official `apache/kafka` image), each advertising its **real broker name**, which CoreDNS answers, on the ports MSK opens: 9092 plaintext, 9094 TLS (mutual TLS with private CAs), 9096 SASL/SCRAM, 9098 IAM, as `clientBroker` and `clientAuthentication` decide. TLS from the cluster's CA |
| S3 | An S3 API (SeaweedFS) with the same bucket names, published on this machine |
| ECR | A registry every node pulls the ECR registries' images from, by their ECR names, and nothing else: an image never pushed fails to pull, as one missing from ECR does. `kind-aws push` fills it from docker |
| EKS Pod Identity | A webhook that gives pods running as an associated service account EKS's environment and token, and an agent at `169.254.170.23` that exchanges the token for the role's credentials, allowed exactly the buckets the association names |
| STS (`GetCallerIdentity`) | localiam's STS stand-in, which the webhook points pods at (`AWS_ENDPOINT_URL_STS`): `aws sts get-caller-identity` answers the association's assumed role, and the keys never reach AWS |
| The AWS API endpoints | With `api:`, one endpoint on this machine (port 4566, LocalStack's) that answers the stand-ins' AWS APIs: S3 and STS relayed to their stand-ins, which verify the signature, and the RDS, ElastiCache and MSK control planes' reads. `AWS_ENDPOINT_URL=http://127.0.0.1:4566` and the AWS CLI and SDKs work unchanged |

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

### From scripts

`status`, `services status`, `version` and the `pod-identity` commands take `-json` and print their result as JSON
on stdout. With `-json` a failure is printed there too, as `{"error": {"kind", "message", "exitCode"}}`, while the
message still goes to stderr. Fields are only ever added.

Every command exits with one of these codes, which never change meaning:

| Code | Kind | Means |
| --- | --- | --- |
| 0 | | done |
| 1 | `error` | failed, for a reason below that has no code of its own |
| 2 | `usage` | the command line is wrong (unknown command or option, missing argument, options that do not go together); nothing was done |
| 3 | `config` | `kind-aws.yml` is missing or invalid; nothing was done |
| 4 | `not_found` | the cluster does not exist |
| 5 | `unhealthy` | a check found a problem: `status` (a port does not reach the cluster) or `services status` (a stand-in is not ready, or a rewrite is missing) |

## Services in any cluster

The data services (RDS, ElastiCache, MSK, S3) also install on their own into **any** cluster: a plain `kind create
cluster`, a k3s container, or a namespace of a shared dev EKS cluster. The same AWS-shaped `kind-aws.yml` gives the
same stand-ins wherever it runs, RDS, ElastiCache and MSK at the same AWS endpoint names; only its `rds`,
`elasticache`, `msk` and `s3` sections and its `podIdentity` grants are used, and nodes, registry mirrors, load
balancers and Pod Identity are never touched.

```sh
kind-aws services install   -context kind-dev -namespace team-a -f kind-aws.yml   # run again to update
kind-aws services status    -context kind-dev -namespace team-a                   # stand-ins, names, port-forwards
kind-aws services uninstall -context kind-dev -namespace team-a
```

- **An install is an instance in a namespace.** Its stand-ins, Secrets, Services and state (the `kind-aws-services`
  ConfigMap) live there. Each instance owns its own section of kind-aws's CoreDNS block, named for its namespace, so
  instances side by side never clobber each other, and uninstall removes only its own objects and section (and the
  namespace, when install created it). An endpoint name belongs to one instance per cluster: a second instance
  declaring it is refused.
- **Only the declared names are rewritten**, each by an anchored rule for exactly that name, so the real AWS names
  around them (another RDS instance in the account, the AWS APIs) resolve as they always do.
- **The context is always named** (`-context`), from `KUBECONFIG`'s files or `~/.kube/config` (or `-kubeconfig`);
  the services commands never use or change your current context.
- **TLS** comes from a CA of the instance's own, a namespaced cert-manager `Issuer`. A cluster that already runs
  cert-manager keeps it; otherwise kind-aws installs its own (cluster-wide rights needed), and uninstall leaves it.
- **Fitting the cluster:** `-image-registry` pulls the stand-ins' Docker Hub images through a mirror (an ECR
  pull-through cache on locked-down nodes), `-storage-class` picks the volumes' class (default: the cluster's
  default class), and `-node-selector` and `-toleration` place the stand-ins.
- **From this machine**, reach a stand-in through the API server only: `kubectl port-forward` (status prints the
  commands). Nothing is published on node ports.
- [docs/rbac.yaml](docs/rbac.yaml) is the least a services install needs: a Role in the instance's namespace, plus
  the `coredns` ConfigMap and Deployment in `kube-system` (and on k3s the `coredns-custom` ConfigMap).
- **k3s** applies its CoreDNS manifest again whenever the server starts, which would drop a section from the
  Corefile. Where CoreDNS mounts the `coredns-custom` ConfigMap and imports its `*.override` keys into the `.:53`
  block (k3s's supported extension point), each instance's section is instead a key of its own there,
  `kind-aws-<namespace>.override`, and uninstall removes only that key. A section a k3s Corefile still has from an
  earlier install moves there on the instance's next install.
- **A vcluster** runs its CoreDNS unprivileged, with the root server block on `.:1053`: the section goes in whichever
  port the root block (`.`) is served on, so an instance installed through a vcluster's context lands in the
  vcluster's own CoreDNS, never the host's.
- **Credentials are static keys**, as there is no Pod Identity to issue any: with `s3:` or an RDS instance with IAM
  authentication, each `podIdentity:` association in the file gets a key pair, as an IAM user has on AWS, kept in the
  instance's `kind-aws-iam` Secret (`<namespace>.<serviceAccount>.AWS_ACCESS_KEY_ID` and `.AWS_SECRET_ACCESS_KEY`).
  Give a pod its association's pair as `AWS_ACCESS_KEY_ID` and `AWS_SECRET_ACCESS_KEY`: one pair signs S3 requests and
  RDS tokens, and the instance's [STS stand-in](#the-sts-stand-in) answers `GetCallerIdentity` for it as an IAM user.
- **RDS IAM database authentication**: a client signs its token with those keys, and the association's `rds.connect`
  decides which db user it may connect as, exactly as on a kind-aws cluster. ElastiCache IAM users are the same, with
  `elastiCache.connect`.
- **S3** is at the instance's own endpoint, which `services status` prints. The real S3 names are not rewritten, as a
  pod would reject the certificate. The association's `s3` grants apply as on a kind-aws cluster, and another
  instance's keys and buckets are separate:

  ```yaml
  env:
    - { name: AWS_ENDPOINT_URL_S3, value: "http://s3.team-a.svc.cluster.local:8333" }   # s3.<namespace>, s3.port
    - { name: AWS_REGION, value: us-east-1 }
    - name: AWS_ACCESS_KEY_ID
      valueFrom: { secretKeyRef: { name: kind-aws-iam, key: app.api.AWS_ACCESS_KEY_ID } }
    - name: AWS_SECRET_ACCESS_KEY
      valueFrom: { secretKeyRef: { name: kind-aws-iam, key: app.api.AWS_SECRET_ACCESS_KEY } }
  ```

  `secretKeyRef` reads a Secret in the pod's own namespace, so copy the pair there when that is not the instance's.
  Address buckets by path (`<endpoint>/<bucket>`), because `<bucket>.s3.<namespace>...` does not resolve: boto3 and
  the AWS CLI do so for a custom endpoint, other SDKs have an option (`UsePathStyle`, `forcePathStyle`). From this
  machine, `kind-aws s3 sync -context <ctx> -namespace <ns> ./data s3://<bucket>/data` seeds a bucket through a
  port-forward it opens, and `kind-aws s3 env` with the same options prints the admin's variables for a port-forward
  you keep running. Changing a grant and installing again restarts the stand-in, which keeps its objects.
- **EKS's managed CoreDNS add-on** can overwrite the Corefile on an add-on update. With `-eks-cluster=<name>`
  (and `-eks-region` if the AWS configuration's is not the cluster's), `services install` and `uninstall` keep each
  instance's section in the add-on's own configuration values instead, as its `corefile` key, which EKS applies on
  every update, `OVERWRITE` included. Every other value already set on the add-on is kept, a `corefile` someone else
  set is extended rather than replaced, and when the last instance goes the key goes too if kind-aws added it, so
  the add-on renders its default again. It needs AWS credentials (the SDK's usual chain) allowed
  `eks:DescribeAddon`, `eks:UpdateAddon` and `eks:DescribeUpdate`; updates use `--resolve-conflicts PRESERVE`.
  Without the option, install and status detect the add-on (it applies as field manager `eks`) and say how to keep
  the sections: update the add-on with `--resolve-conflicts PRESERVE`, and run `services install` again after an
  update that rewrote it (`services status` exits 5 when a section is missing).

A kind-aws cluster's own data services are simply the default instance, in its `kind-aws` namespace with the
cluster's CA; `kind-aws install` manages it, and the services commands refuse that namespace for install and
uninstall. A cluster made before instances had sections has a single block, which its next `install` turns into the
default instance's section in place (the same rules, under a section header).

## As a kind-compose target provider

The same binary is a kind-compose target provider, published as `kind-compose/provider/kind-aws`.
kind-compose resolves, verifies and pins it, then runs it when a target names it:

```yaml
requires:
  providers:
    kind-compose/provider/kind-aws: "^0.9"
targets:
  local:
    provider: kind-aws
    config: kind-aws.yml
```

- **A cluster file** (no `context:`): `up` creates the kind cluster. It mounts nothing from this
  machine unless the file says `mountHome: true`, which mounts your home directory on every node so
  the project's bind mounts under it work; that exposes every file in it to the cluster, so it is
  off by default. The key is read only when `up` creates the cluster, and the CLI ignores it. It installs the cluster-wide pieces (Pod Identity,
  ECR, ALB, ACM, the load balancer controller), then puts the file's RDS, ElastiCache, MSK and S3
  stand-ins in the project's namespace. A cluster you made with `kind-aws create` keeps mounting
  nothing: the provider uses an existing cluster as it is.
  With `ecr:`, the target's `registry:` can keep its EKS value
  (`<account>.dkr.ecr.<region>.amazonaws.com/team`): the provider tells kind-compose (0.16.0 or later;
  older ones ignore it) to
  push built images for each `ecr.registries` name to the ECR stand-in at `127.0.0.1:<ecr.port>`, and the
  pods pull them under the ECR name through the nodes' mirror, so nothing is pushed to AWS.
  On a cluster that already exists, the file's cluster sections (node groups, ECR, load balancer,
  ...) are not applied: the cluster keeps the config it was created with, and upgrades re-install that
  one. `up` warns naming each section that differs and the project whose config the cluster runs.
- **A services-only file** names an existing cluster with `context:` (and optionally `kubeconfig:`,
  relative to the file). The provider creates nothing and installs the services into the project's
  namespace, as `kind-aws services install -context` does. The CLI's `create` and `install` refuse
  such a file.
  When that context is a vcluster someone else made (kind-compose-provider makes one per run),
  `vcluster:` says so: `name`, and its host's `hostContext`, `hostKubeconfig` and `hostNamespace`.
  Pod Identity is then made on the host, exactly as under kind-compose's `isolation: vcluster`, and
  the vcluster must sync ServiceAccounts to its host (`sync.toHost.serviceAccounts`).
- `down -v` uninstalls the project's services and takes the project off the cluster's users. The
  last one out deletes a cluster the provider created (or took over, below) for projects, whichever
  project created it: while another project or a services instance still uses it, `down -v`
  succeeds and leaves it running. A cluster made by `kind-aws create` and one a services-only file
  adopts are never deleted. Who uses a cluster is recorded in it: the `kind-aws-owner` ConfigMap in
  the `kind-aws` namespace (its creator, how it came to be the provider's, its users, mounts and the
  kind-aws version of its components), and a `kind-aws-project` ConfigMap beside each instance.
- **Taking over a cluster made by `kind-aws create`**: with `takeOwnership: true` in the file, `up`
  records the project as the creator of an existing cluster that has no `kind-aws-owner` record,
  provided the file's cluster sections (node groups, ECR, load balancer, ...) match what the cluster
  was installed with; it is refused otherwise, naming the sections that differ. From then on the
  cluster is the provider's: a newer kind-aws upgrades its components from the installed config
  (its own instance's data services included), it still mounts nothing, and the last project out
  deletes it. The CLI ignores the key.
- **Pod Identity**: on a cluster kind-aws made (by the provider or by `kind-aws create`), the file's
  `podIdentity:` entries become runtime associations, as `kind-aws pod-identity create` makes, so a
  pod with the service account gets its own session exactly as on EKS. Its `AWS_ENDPOINT_URL_S3` is
  the project's own S3, and the project's S3 and RDS IAM accept those sessions as well as the
  instance's static keys. An entry may instead grant buckets in another project's S3 on the same
  cluster, as separate workloads in one AWS account share buckets, by naming that instance in
  `s3Endpoint` (the project needs no `s3:` of its own); its grants apply there as they would at home:

  ```yaml
  podIdentity:
    - namespace: login
      serviceAccount: app
      roleArn: arn:aws:iam::111122223333:role/login
      s3: { read: [shared] }
      s3Endpoint: http://s3.platform.svc.cluster.local:8333   # the platform project's instance
  ```

  A project that runs S3 makes the cluster's session key on its first install, even before any
  association exists, so its S3 accepts the sessions other projects' associations bring later. The associations a project made are listed in its `kind-aws-project`
  ConfigMap: a re-install replaces them, `down -v` deletes them, and one somebody else made for the
  same service account is refused. On any other cluster the static keys stand in.
  Install makes each entry's service account in the project's namespace if it is missing (compose has
  no way to declare one), and `down -v` deletes the ones it made. Under `isolation: vcluster` the
  services go into the vcluster and the associations are made on its host, for the copy of each
  service account the vcluster syncs there (kind-compose's `pkg/vcluster.HostName`), which is the one
  its pods run as: the host's webhook and agent need to know nothing about vclusters. Those pods
  are given the project's own STS (the cluster's is not resolvable in a vcluster), and the project's
  STS and RDS IAM hold the sessions under the host copy's name, which is the name a session carries.
- `describe` names where each service keeps its credentials (the RDS master password, an
  ElastiCache AUTH token, MSK's SCRAM users) and the instance's CA, as Secrets in the project's
  namespace. It never shows a credential's value.
- When a newer kind-aws ensures a shared cluster, it upgrades the cluster-wide pieces from the file
  the cluster was installed from (its `kind-aws-config` Secret), never from the file of whichever
  project ensures it next.
- The compose files may interpolate the file's names: `KIND_AWS_RDS_<ID>_ENDPOINT` and `_PORT`,
  `KIND_AWS_ELASTICACHE_<ID>_PRIMARY_ENDPOINT` and `_READER_ENDPOINT`, `KIND_AWS_MSK_<NAME>_BOOTSTRAP`
  `KIND_AWS_S3_<BUCKET>_NAME` and `KIND_AWS_S3_ENDPOINT` (the project's in-cluster S3, from the
  namespace kind-compose v0.8.0 or later sends). Here `<ID>` is the resource's identifier, uppercased, with `-` and
  `.` turned into `_`.
- kind-compose fragments can use a service in place of a fragment: each provisioned MSK cluster is
  `msk/<name>`, which provides the `kafka` capability with its `bootstrap`. A project names it as an
  instance (`fragments: {events: {target: <this target>, service: msk/events}}`), and a fragment that
  requires `kafka` uses it instead of making its own broker. Each RDS instance is `rds/<identifier>`,
  providing `postgres` or `mysql` (its engine) with `host`, `port` and `user` (and `database` when
  `dbName` is set), and its master password as the secret `password`: a reference to the instance's
  Secret in the project's namespace, which a fragment reads through `x-kind-compose.secretEnv`, never
  the value.

## As a cluster provider

Package `github.com/blairham/kind-aws/provider` registers kind-aws with
[cluster-providers](https://github.com/blairham/cluster-providers), so a tool that picks its cluster by provider name
can make an EKS-shaped one:

```go
reg := cluster.NewRegistry()
_ = reg.Register(provider.Driver()) // "kind-aws"
p, _ := reg.Open(ctx, "kind-aws", &provider.Options{Config: "kind-aws.yml"},
	cluster.Settings{Owner: "my-tool", StateDir: stateDir})
info, _ := p.Ensure(ctx, cluster.Request{Ref: cluster.Ref{Name: "web"}})
_ = p.Grant(ctx, info.Ref, cluster.Grant{
	Namespace: "web", ServiceAccount: "api", Role: "arn:aws:iam::000000000000:role/api",
})
```

- `Ensure` does what `kind-aws create` does, from `config` (a `kind-aws.yml`; empty means every default) under the
  ref's name, and returns a cluster this owner already made as it is.
- `Grant` is a Pod Identity association, as `kind-aws pod-identity create` makes; `Revoke` and `Grants` match it.
- The capabilities say what the cluster offers: Pod Identity associations, failing closed; the load balancer when
  `loadBalancer.default` is set; the `alb` class; the ECR stand-in's push address; the node groups with their labels
  and taints.
- Ownership is a record under the state directory. A cluster `kind-aws create` made, or any other kind cluster, is
  never deleted or adopted unless asked. The caller's kubeconfig is never read or changed.
- `image` (option) is kind-aws's image for the add-ons. By default it is the release image of the kind-aws version
  the program was built with, or `kind-aws:dev` for an untagged build.

The CLI and the kind-compose plugin are unchanged by it.

## Install

kind-compose installs it, the way Terraform installs a provider. Install kind-compose
(`brew install blairham/tap/kind-compose`) and require kind-aws in your project's `kind-compose.yml`:

```yaml
requires:
  providers:
    kind-compose/provider/kind-aws: "~> 0.16"
```

`kind-compose init` (or the first command that needs it) fetches the signed build from
`ghcr.io/blairham/kind-compose/provider/kind-aws`, verifies it and pins it in `kind-compose.lock`. Run its own command
line at the locked version with `kind-compose plugin exec kind-aws -- <command>`, for example
`kind-compose plugin exec kind-aws -- create -c kind-aws.yml`; `kind-compose providers path kind-aws` prints the binary.
The commands in this README are written as `kind-aws <command>` for short.

```sh
make install          # a local build, into $(go env GOPATH)/bin, with kind-eks beside it
kind-compose dev link kind-compose/provider/kind-aws "$(go env GOPATH)/bin/kind-aws"   # and have kind-compose run it
```

There is no Homebrew formula any more. If you installed `kind-aws` or `kind-eks` from `blairham/tap`, remove them
(`brew uninstall kind-eks kind-aws`); kind-compose's copy replaces them.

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
    count: 3                   # optional (default 1)
    instanceType: m5.large     # optional: node.kubernetes.io/instance-type (default t3.medium)
    zones: [us-east-1a, us-east-1b]   # optional: nodes go round these, as topology.kubernetes.io/zone
                               # (default the region's a, b and c)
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
    iamDatabaseAuthenticationEnabled: true   # localiam fronts it and takes RDS IAM auth tokens
    resourceId: db-ABCDEFGHIJKLMNOPQRSTUVWXY1   # aws_db_instance.resource_id, as IAM names it
  - endpoint: reports.abc123.us-east-1.rds.amazonaws.com
    engine: postgres                    # RDS for PostgreSQL (default: mysql)
    version: "17"                       # a major RDS offers, 14 to 18 ("17.4" runs the pinned 17)
    dbName: reports                     # aws_db_instance.db_name (default: only the postgres database)
    masterUsername: postgres
    masterPassword: ${RDS_PG_PASSWORD}
    parameters:                         # the DB parameter group, as Postgres settings
      work_mem: 8MB
      rds.force_ssl: "0"                # RDS's own; on by default from 15
    iamDatabaseAuthenticationEnabled: true
    resourceId: db-ZYXWVUTSRQPONMLKJIHGFEDCB1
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
msk:                                    # aws_msk_cluster's names and MSK's rules
  - clusterName: orders
    kafkaVersion: "3.9.x.kraft"         # one MSK offers
    brokers:                            # the names AWS gave the brokers, b-1 first
      - b-1.orders.abc123.c2.kafka.us-east-1.amazonaws.com
      - b-2.orders.abc123.c2.kafka.us-east-1.amazonaws.com
    numberOfBrokerNodes: 2              # optional; must match brokers
    brokerNodeGroupInfo:
      clientSubnets: [subnet-a, subnet-b]   # optional; only the count (the AZs) matters
    encryptionInfo:
      encryptionInTransit:
        clientBroker: TLS               # TLS (default) | TLS_PLAINTEXT | PLAINTEXT
    clientAuthentication:               # omitted: unauthenticated, as in AWS
      unauthenticated: true             # 9094 (and 9092 when clientBroker allows plaintext)
      sasl:
        scram: true                     # 9096; needs TLS, as in AWS
    scramSecrets:                       # the SCRAM users (SCRAM-SHA-512)
      - username: app
        password: ${MSK_APP_PASSWORD}   # expanded from the environment at install
    configurationInfo:
      serverProperties: |               # the MSK configuration
        auto.create.topics.enable=true
s3:
  buckets: [my-bucket]
ecr:
  registries: [123456789012.dkr.ecr.us-east-1.amazonaws.com]  # the nodes pull these from the stand-in
  port: 5001                    # published on this machine: docker push 127.0.0.1:5001/<repo>:<tag> works too
api:                            # the AWS API gateway (omit for none)
  port: 4566                    # published on this machine (default 4566)
  accountId: "000000000000"     # the account its ARNs name (default 000000000000)
podIdentity:
  - namespace: app
    serviceAccount: data-sync
    roleArn: arn:aws:iam::000000000000:role/data-sync
    s3: { read: [my-bucket] }
    rds:                        # rds-db:connect, the resources as the role's IAM policy writes them
      connect: [arn:aws:rds-db:us-east-1:000000000000:dbuser:db-ABCDEFGHIJKLMNOPQRSTUVWXY1/data_sync]
```

## How the pieces run

One binary and one image (`ghcr.io/blairham/kind-aws`, distroless). In the cluster's `kind-aws` namespace: the webhook
Deployment, the agent DaemonSet (host network, on every node), the STS stand-in, SeaweedFS, the registry, one MySQL or Postgres StatefulSet per RDS
instance, a primary and a replica Deployment per ElastiCache replication group, and a StatefulSet (a pod per broker)
per MSK cluster. Each node's containerd reads
`/etc/containerd/certs.d`, where every ECR registry's `hosts.toml` names the registry's cluster IP as its server (a
cluster created by kind-aws before 0.1.0 lacks that, and must be recreated to use `ecr:`).
With `loadBalancer.alb`, the ALB router (`kind-aws alb`, a Deployment in `kind-aws`) and the `alb` IngressClass.
Beside the nodes, on the `kind` docker network: the load balancer controller container and one proxy container per
LoadBalancer Service. Generated keys and the webhook's certificate are kept across `install`s.

**The pod identity webhook fails closed.** A pod created while no webhook answers, or one the webhook cannot decide on
(it could not read its config), is refused with the reason, never started without the identity its association gives
it; its controller retries until the webhook answers. The `kind-aws` and `kube-system` namespaces are left out of its
reach, so the webhook itself always starts.

When docker runs in a VM (Colima, Docker Desktop), a published port that another process on this machine already
holds is accepted by docker and silently reaches that other process. `create`, `install` and `kind-aws status` probe
every published port from this machine, and name the process when the answer is not the cluster's proxy. A Service
whose port docker refuses outright gets no address in its status.

### Pod Identity associations at run time

`kind-aws pod-identity create`, `delete` and `list` change a running cluster's associations as `aws eks
create-pod-identity-association`, `delete-` and `list-` do on EKS, without editing kind-aws.yml:

```sh
kind-aws pod-identity create -cluster dev -namespace app -service-account data-sync \
  -role-arn arn:aws:iam::000000000000:role/data-sync -s3-read my-bucket   # prints a-...
kind-aws pod-identity create -cluster dev -f association.yml   # one podIdentity: entry
kind-aws pod-identity list   -cluster dev -namespace app -json
kind-aws pod-identity delete -cluster dev -association-id a-0123456789abcdefg
```

They take the same grants as a `podIdentity:` entry (`-s3-read`, `-s3-write`, `-rds-connect`) and are treated the
same way: the webhook, the agent, the S3 identities, the STS stand-in and RDS IAM's localiam see both kinds, and `install` keeps the
runtime ones (it refuses a file that now declares one of them; delete it first). Each has an id, `a-` and 17
characters as EKS's, kept for as long as it exists. A service account has one association, as on EKS. `create`
returns once every add-on that reads associations holds the change, so a pod created after it is matched and its
credentials are accepted everywhere. **A change restarts nothing**: the webhook and the agent read the associations
from the `pod-identity` Secret per request, SeaweedFS holds no association (each session carries its grants), and
localiam (the STS stand-in, and RDS IAM beside each instance) re-reads its Secret-mounted files and reports what it
holds, which `create` and `delete` wait on.
`-cluster` reaches the cluster through kind-aws's own kubeconfig; `-context` names a kube context instead (in
`-kubeconfig`, else KUBECONFIG's files). Only a cluster `kind-aws create` made has Pod Identity: a services instance
is refused (its `podIdentity:` entries are static keys), and a cluster installed by an older kind-aws needs one
`kind-aws install` first, which records the file the changes are applied from (the `kind-aws/kind-aws-config`
Secret). Changes are serialized by a Lease, `kind-aws/pod-identity-associations`, which a change renews while it works: one
that was killed blocks the next for at most 15 seconds.

**Pods in a vcluster.** An association names the cluster's own namespace and service account, as on EKS. A pod a
vcluster syncs runs on this cluster, so its association names its host-side service account; that exists only when
the vcluster syncs service accounts (`sync.toHost.serviceAccounts.enabled: true`, vcluster 0.38). Without it every
synced pod runs as `vc-workload-<vcluster>` and no association can single one out. vcluster 0.38 names the synced
account `<name>-x-<namespace>-x-<vcluster>` in the vcluster's host namespace (over 63 characters, the first 52, a
`-` and the first 10 hex digits of the full name's SHA-256). For `AWS_ENDPOINT_URL_S3` to resolve in the vcluster,
replicate the S3 stand-in's Service into it (`networking.replicateServices.fromHost: [{from: kind-aws/s3, to:
kind-aws/s3}]`). kind-compose-provider does both for each run.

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

### The AWS API gateway

With `api:`, kind-aws runs one endpoint for the AWS APIs, published on this machine like the S3 stand-in, so the AWS
CLI, the SDKs and Terraform's provider reach the cluster's stand-ins through the endpoint override they already have:

```sh
export AWS_ENDPOINT_URL=http://127.0.0.1:4566
aws rds describe-db-instances           # the RDS stand-ins, by their real endpoint names
aws elasticache describe-replication-groups
aws kafka get-bootstrap-brokers --cluster-arn "$(aws kafka list-clusters-v2 --query 'ClusterInfoList[0].ClusterArn' --output text)"
eval "$(kind-aws s3 env)"; unset AWS_ENDPOINT_URL_S3; aws s3 ls   # S3, with the admin's keys
curl -s http://127.0.0.1:4566/_kind-aws/health                      # what it answers
```

A request goes to the service its signature names (SigV4's credential scope), as AWS routes it by host name:

| Service | Answered by | Operations |
| --- | --- | --- |
| S3 | the S3 stand-in (SeaweedFS), relayed unchanged | all it serves; the signature is verified there |
| STS | the STS stand-in (localiam), relayed unchanged | all it serves (`GetCallerIdentity`, `AssumeRole`, ...); the signature is verified there |
| RDS | the gateway, from the installed `kind-aws.yml` | `DescribeDBInstances` |
| ElastiCache | the gateway, from the installed `kind-aws.yml` | `DescribeReplicationGroups` |
| MSK (`kafka`) | the gateway, from the installed `kind-aws.yml` | `ListClusters`, `ListClustersV2`, `DescribeCluster`, `DescribeClusterV2`, `GetBootstrapBrokers` |

Any other service gets HTTP 501 `NotImplemented` and any other operation `InvalidAction` (query protocol) or
`NotImplemented` (REST-JSON): an error the SDKs report as such, never a made-up answer. ARNs name `api.accountId`.
The gateway does not yet verify signatures itself for the services it answers, and changes nothing: creating and
deleting resources through it is next ([docs/aws-api.md](docs/aws-api.md)). Use S3 through it path-style (the CLI's
default for an endpoint URL; `UsePathStyle` in the SDKs).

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

**In a pod**, label it `kind-aws.blairham.github.io/trust-ca: "true"` and a client that verifies with the system trust
store connects unchanged, by the AWS names, to every stand-in that serves TLS (ElastiCache, MSK, the RDS proxy, the
ALB). The pod identity webhook gives it an init container that writes the image's public roots plus kind-aws's CAs
(the cluster's, and a services instance's in the pod's namespace) to an emptyDir, and every container that bundle
over `/etc/ssl/certs/ca-certificates.crt` (the system file on Debian, Ubuntu and Alpine) and as `SSL_CERT_FILE`,
`AWS_CA_BUNDLE` and `REQUESTS_CA_BUNDLE`, with the CAs alone as `NODE_EXTRA_CA_CERTS`. A container keeps a variable it
sets and its own mount at that file. Java's trust store is not covered.

### Per-pod credentials

As EKS's `AssumeRoleForPodIdentity` does, the agent issues each pod it TokenReviews its own temporary credentials:
an `ASIA...` access key, a secret, a session token, and an expiration six hours out, which the SDKs refresh through
the agent as they do on EKS. Two pods of one association have two keys and two role sessions, and each key stops
working when it expires (deleting the pod does not revoke it, as on AWS).

Nothing is registered anywhere: the session token is [SeaweedFS's stateless STS
session](https://github.com/seaweedfs/seaweedfs/tree/master/weed/iam/sts) (an HS256 JWT signed with a cluster
session key, from whose session id the key and secret are derived), so every verifier given that key checks a
credential on its own from its first request, with no race against the agent and nothing lost when it restarts.
The key is made on the first install and kept in the `pod-identity` Secret. The S3 stand-in verifies sessions with
SeaweedFS's own STS (`-s3.iam.config`): every session names one base policy and carries its association's bucket
grants as its session policy, which SeaweedFS also requires to allow, as STS does with a session policy passed to
`AssumeRole` (no grants is an explicit deny). So SeaweedFS is configured with no association, and a session keeps its
S3 grants until it expires even once its association is deleted, as credentials EKS issued do. The STS stand-in and
RDS IAM's localiam verify with `-session-key-file`, binding each session to its association, so deleting the
association refuses its sessions there at once.

These are the only credentials an association has. kind-aws before 0.5.0 gave every pod of one the same static keys,
which 0.5.0 still accepts and a later `install` removes. Pods holding credentials 0.5.0 issued carry on through it;
pods still holding the older keys (for up to six hours after 0.5.0 was installed) need a restart.

### The STS stand-in

Every cluster with Pod Identity runs an STS stand-in, [localiam](https://github.com/blairham/localiam)'s
(`localiam server -sts-listen`, the same pinned image as RDS IAM), as the `sts` Deployment and Service in `kind-aws`.
The webhook sets `AWS_ENDPOINT_URL_STS=http://sts.kind-aws.svc.cluster.local` on every pod it mutates, so the
unchanged `aws sts get-caller-identity` (or any SDK's `GetCallerIdentity`) is answered in the cluster, and the keys
the agent hands out never reach AWS:

```console
$ kubectl -n app exec pod/api-7d9f-x2x8l -- aws sts get-caller-identity
{
    "UserId": "AROAKZLBEZXOLWZZOVAY5:eks-dev-api-7d9f-x2x8l-1b4e28ba-2fa1-41d2-883f-0016d3cca427",
    "Account": "111122223333",
    "Arn": "arn:aws:sts::111122223333:assumed-role/api/eks-dev-api-7d9f-x2x8l-1b4e28ba-2fa1-41d2-883f-0016d3cca427"
}
```

- **It answers for every pod's own credentials** (see [Per-pod credentials](#per-pod-credentials)), every
  association's, declared and runtime, with the pod's role session: `eks-<cluster>-<pod>-<uuid>`, as EKS names it,
  the cluster and pod part cut to keep STS's 64 characters. `pod-identity create` and `delete` return once it holds
  the change, so a deleted association's credentials get `InvalidClientTokenId` from then on, before they expire. An
  expired credential gets `ExpiredToken`, a wrong secret `SignatureDoesNotMatch`, and every action but
  `GetCallerIdentity` (`AssumeRole` included) `InvalidAction`. The `AROA...` id is derived from the role ARN, so it
  is stable.
- **Only a pod that is pointed at it reaches it.** It is plain HTTP at an in-cluster name, for the reason the S3
  stand-in is: pods do not trust kind-aws's CA, so a stand-in at `sts.amazonaws.com` (a CoreDNS rewrite) could only
  answer a TLS client with a certificate the pod rejects, and those names are not rewritten. A pod the webhook did
  not mutate, or a container that sets its own `AWS_ENDPOINT_URL_STS`, talks to whatever it names.
- **In a services instance** (no Pod Identity), an instance with S3 or RDS IAM authentication has static keys in its
  `kind-aws-iam` Secret, and the same stand-in runs in the instance's namespace, answering for them as the IAM users
  they stand for: `arn:aws:iam::<role's account>:user/<namespace>.<serviceAccount>`. Point a client at it with
  `AWS_ENDPOINT_URL_STS=http://sts.<namespace>.svc.cluster.local`, beside the keys; from this machine,
  `services status` prints its port-forward. Uninstall removes it, and so does an install with no keys left.

### RDS IAM database authentication

An `rds:` instance with `iamDatabaseAuthenticationEnabled: true` (`aws_db_instance`'s
`iam_database_authentication_enabled`) takes RDS IAM auth tokens, as AWS does; without it nothing changes and no
localiam runs. [localiam](https://github.com/blairham/localiam)'s proxy (`ghcr.io/blairham/localiam`, pinned) then
holds the instance's port, and mysqld listens on loopback inside the pod behind it, so the proxy is the only way in:

- **IAM users** are created as on RDS, by the master user, with AWS's own statements:
  `CREATE USER jane IDENTIFIED WITH AWSAuthenticationPlugin AS 'RDS'` (and `ALTER USER 'jane'@'%' REQUIRE SSL` if you
  like), then `GRANT`s. A session runs as that user with its grants only (`CURRENT_USER()` is `jane@%`), and a user
  that was never created is refused, as on RDS. They log in with a token from the unchanged SDK signer (`aws rds generate-db-auth-token`, aws-sdk-go-v2's
  `feature/rds/auth`, ...) signed for the endpoint name and port, through `mysql_clear_password` over TLS, which they
  must ask for as they do on AWS (`--ssl-mode=REQUIRED --enable-cleartext-plugin`, or go-sql-driver's `tls=true`
  with `allowCleartextPasswords=true`). Without TLS, with an expired token (15 minutes), a token for another user or
  endpoint, or a role that is not granted the user, the login fails with 1045, the error RDS sends.
- **TLS** is served from the cluster's CA, `kind-aws <name> CA` (a services instance's own CA), for the endpoint name,
  so a client that verifies the server (`--ssl-mode=VERIFY_IDENTITY`, go-sql-driver's `tls=<config with RootCAs>`)
  changes only its CA bundle: its `ca.crt` is in the `<namespace>/rds-<id>-tls` Secret, and `kind-aws trust` makes
  this machine trust it. AWS's certificates chain to the RDS CA bundle instead. cert-manager renews the certificate
  in place and the proxy serves the renewal at the next connection, with no restart.
- **The master user**, and any other user with a password, logs in with it on the same endpoint and port, TLS or not,
  as on AWS.
- **Grants** come from `podIdentity:`: an association's `rds.connect` lists `rds-db:connect` resources as an IAM
  policy writes them, `arn:aws:rds-db:<region>:<account>:dbuser:<resource-id>/<db-user>`. The resource id is the
  instance's `resourceId` (`aws_db_instance.resource_id`, which AWS assigns), or `*` for every instance; the user is a
  name or `*`. A role may be granted several users on one instance. `region` must be the cluster's, or `*`.
- **One credential source:** the Pod Identity agent stays the only issuer. The instance's localiam server (beside
  the proxy, on loopback) holds the cluster's session key and every association's service, so it verifies each
  pod's own credentials ([Per-pod credentials](#per-pod-credentials)) and applies the association's grant. Changing
  the associations restarts nothing: localiam re-reads its files (`-reload-interval`), and `pod-identity create`
  and `delete` return once it reports holding them.
- **How:** a stock MySQL has no `AWSAuthenticationPlugin`, so the proxy rewrites that clause of `CREATE USER` and
  `ALTER USER` to MySQL's own `auth_socket` plugin, `IDENTIFIED WITH auth_socket AS 'mysql'`: no password, and only
  a process running as mysqld's `mysql` user on its Unix socket may log in as the account. The proxy is that process
  (it runs as uid 999 and shares the socket's directory), and it logs in as the user only after the token verifies.
  Password logins are relayed to MySQL, so the proxy holds no password. See kind-aws#53 for the measurements.
- **What differs from RDS:** `SHOW CREATE USER` and `mysql.user.plugin` say `auth_socket`, not
  `AWSAuthenticationPlugin` (so a Terraform `mysql_user` with `auth_plugin = "AWSAuthenticationPlugin"` shows a
  diff); the clause is not rewritten inside `PREPARE ... FROM` or a stored routine; `USER()` and access-denied
  messages name `localhost` rather than the client's address; and `COM_CHANGE_USER` over TLS is refused and closes
  the connection (`COM_RESET_CONNECTION`, which pools use, works).

### RDS for PostgreSQL

`engine: postgres` runs the official `postgres` image pinned for the instance's major version (14, 15, 16, 17 or
18: the majors RDS offers in standard support; 13 is past its end of life), with the master user as RDS creates it,
`dbName` created, the parameter group's settings (`-c`), the endpoint name answered by CoreDNS, and the data on a
volume that survives the pod. Port 5432 by default. The `rds_iam` role exists on every instance, as on RDS.

With `iamDatabaseAuthenticationEnabled: true`, everything above holds for Postgres too (TLS from the cluster's CA,
`rds.connect` grants, Pod Identity's per-pod sessions or a services instance's keys), with RDS for PostgreSQL's own
model:

- **IAM users** are created as on RDS: `CREATE USER app; GRANT rds_iam TO app;`, then `GRANT`s. `app` logs in with a
  token (`aws rds generate-db-auth-token`, aws-sdk-go-v2's `feature/rds/auth`, ...) as its password, over TLS
  (`sslmode=require`, or `verify-full` with `sslrootcert` the `ca.crt` above), and the session is `app`'s
  (`current_user`) with its grants only. Without TLS, with an expired or tampered token, a token for another user or
  endpoint, a role that is not granted the user, a user outside `rds_iam` or never created, or a password, the login
  fails with `FATAL: PAM authentication failed for user "app"`, RDS's error. `GRANT rds_iam TO` the master user makes
  it IAM-only, as on RDS.
- **The master user**, and every user not in `rds_iam`, logs in with its password. `rds.force_ssl` follows RDS: on by
  default from Postgres 15, so a client without TLS gets `no pg_hba.conf entry ... no encryption`; set it to `"0"`
  in `parameters` to allow one.
- **How:** Postgres listens on no TCP address, only on its Unix socket, which it shares with localiam's proxy. Its
  `pg_hba.conf` lets a member of `rds_iam` in there without a password only as the proxy's OS user
  (`peer map=rds_iam`; on 14 and 15, whose `pg_ident.conf` cannot name a role, `trust` behind the socket's `0770`
  mode), and every other role with its password (`scram-sha-256`). The proxy asks each TLS client for cleartext, as
  RDS asks an IAM user: a token is verified, then logs the proxy in as its user, which Postgres allows only for a
  member of `rds_iam`, so a token for anyone else is refused at the IAM layer and never reaches Postgres; anything
  else is a password, which the proxy logs in with. See kind-aws#52 for the measurements.
- **What differs from RDS:** the master user is a superuser (RDS's is a member of `rds_superuser`, which does not exist
  here, nor do the other `rds_*` roles but `rds_iam`); a password login over TLS is answered with cleartext and then
  SCRAM by the proxy rather than SCRAM end to end, so a client with `require_auth=scram-sha-256` or
  `channel_binding=require` is refused (without TLS the SCRAM exchange is end to end), and a role with an md5
  password cannot log in; sessions arrive over the socket, so `inet_client_addr()` is NULL and `pg_stat_ssl` says
  `f`; one image per major, so `16.4` runs the pinned 16; libpq 17's `sslnegotiation=direct` is not supported.
- **Without `iamDatabaseAuthenticationEnabled`** Postgres serves TLS itself on the instance's port, from the
  instance's CA for the endpoint name, so `sslmode=verify-full` with `sslrootcert` the `ca.crt` above connects by
  that name, and `rds.force_ssl` is the same as with IAM: a client without TLS gets `pg_hba.conf rejects connection
  ... no encryption`. Inside the pod, its socket and loopback are trusted, as in the official image. The certificate
  lasts as long as the CA and is not renewed under the server (kind-aws#84).

### The ElastiCache stand-in

Each `elasticache:` entry is a replication group (cluster mode disabled unless `clusterMode: enabled`, below), declared with CreateReplicationGroup's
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
| `clusterMode` | `cluster_mode` | `ClusterMode` |
| `configurationEndpoint` | `configuration_endpoint_address` (attribute) | `ConfigurationEndpoint.Address` |
| `numNodeGroups` | `num_node_groups` | `NumNodeGroups` |
| `replicasPerNodeGroup` | `replicas_per_node_group` | `ReplicasPerNodeGroup` |
| `transitEncryptionEnabled` | `transit_encryption_enabled` | `TransitEncryptionEnabled` |
| `authToken` | `auth_token` | `AuthToken` |
| `parameters` | the `parameter` blocks of the `aws_elasticache_parameter_group` that `parameter_group_name` names | `ModifyCacheParameterGroup`'s `ParameterNameValues` |

Arguments with nothing to stand in for locally (`node_type`, `description`, subnet and security groups, snapshots,
`at_rest_encryption_enabled`, `multi_az_enabled`, `automatic_failover_enabled`) are not part of the config.

The primary endpoint name reaches the primary. The reader endpoint name reaches the read replicas, which replicate from
the primary and refuse writes with `READONLY`; with `numCacheClusters: 1` it reaches the primary, as AWS's does.
Servers keep nothing on disk and evict with `volatile-lru`, ElastiCache's defaults, and then apply `parameters`.

With `transitEncryptionEnabled`, every node serves TLS on `port` (a plaintext client is refused) with a certificate for
the endpoint names from the cluster's CA, `kind-aws <name> CA`, which cert-manager installs. Clients that verify the
certificate need that CA: its `ca.crt` is in the `kind-aws/elasticache-<id>-tls` Secret, and `kind-aws trust` makes
this machine trust it. That is the one setting a client changes: AWS's certificates chain to a public CA. A pod
labeled `kind-aws.blairham.github.io/trust-ca: "true"` needs not even that (see the ACM stand-in).

#### Cluster mode enabled

`clusterMode: enabled` makes the group a cluster of `numNodeGroups` shards (1 to 500, default 1), each a primary and
`replicasPerNodeGroup` replicas (0 to 5), with the hash slots spread evenly over the shards. It is reached by its
`configurationEndpoint` (`clustercfg.<group>.<hash>.<region>.cache.amazonaws.com`), and has no primary or reader
endpoint and no `numCacheClusters`, as in AWS:

```yaml
elasticache:
  - configurationEndpoint: clustercfg.sessions.abc123.use1.cache.amazonaws.com
    clusterMode: enabled
    numNodeGroups: 3
    replicasPerNodeGroup: 1
    engine: valkey
    engineVersion: "8.0"
    transitEncryptionEnabled: true
    authToken: ${REDIS_AUTH_TOKEN}
```

Every node has AWS's name, `<group>-<shard>-<node>` under the configuration endpoint's domain
(`sessions-0002-001.sessions.abc123.use1.cache.amazonaws.com`), and CoreDNS answers it with that node's pod. With
transit encryption the cluster names its nodes by those names in `CLUSTER SHARDS`, `CLUSTER SLOTS` and `MOVED`, and the
certificate is AWS's wildcard over the domain, so a cluster client (go-redis `ClusterClient`, redis-py `RedisCluster`)
given only the configuration endpoint verifies every node it is redirected to. Without it, nodes are named by address,
as AWS names them. It needs Valkey or Redis OSS 7.0+ here, the first to announce node names.

Nodes keep nothing on disk, so a restarted node rejoins empty: as a replica of its shard (a surviving replica takes over
first if it was the primary, so no data is lost), or as the primary again, empty, when its shard had no replica. The
shape cannot change on an installed cluster (install says how to recreate it), and switching `clusterMode` replaces the
group's nodes.

#### IAM authentication

`iamUsers` are the group's ElastiCache users with IAM authentication (`aws_elasticache_user` with
`authentication_mode { type = "iam" }`, in the group's `user_group_ids`), each with its `userId` (IAM requires the
user name to be the same) and its `accessString` (default `on ~* +@all`). As in AWS they need `transitEncryptionEnabled`
and Valkey 7.2+ or Redis OSS 7.0+. They also need an `authToken`, which stands for the user group's default user's
password: AWS keeps AUTH tokens and user groups apart, but the stand-in's default user is the one a login that is not
an IAM user's must know.

```yaml
elastiCache:
  - primaryEndpoint: master.my-redis.abc123.use1.cache.amazonaws.com
    engine: valkey
    engineVersion: "8.0"
    transitEncryptionEnabled: true
    authToken: ${REDIS_AUTH_TOKEN}
    iamUsers:
      - userId: app-user
      - userId: batch
        accessString: "on ~batch:* +@all"
podIdentity:
  - namespace: app
    serviceAccount: api
    roleArn: arn:aws:iam::111122223333:role/api
    elastiCache:
      connect:                          # elasticache:Connect's resources, as the role's policy writes them
        - arn:aws:elasticache:us-east-1:111122223333:replicationgroup:my-redis
        - arn:aws:elasticache:us-east-1:111122223333:user:app-user
```

A pod signs a `connect` token for the replication group with its credentials, as the SDK does, and sends it as the
password of `AUTH <userId>` (or `HELLO 3 AUTH`). As with IAM, a role may connect only when its `elastiCache.connect`
names both the replication group and the user (`*` for either is any); a token for another group, an expired one, or
one from a role without the grant gets `WRONGPASS`. Once in, the user's access string applies.

localiam (`ghcr.io/blairham/localiam`) runs only for a group with IAM users, as for RDS: its proxy takes `port` and the
TLS, the servers move to loopback, and a localiam server beside it holds the principals and the grants. It logs a
verified user in to the server as that user, with a password only it has. Every other login (the default user's
`authToken`, a replica's link to the primary) goes to the server as it is. The reason for each refusal is in the
`localiam-proxy` container's log. A changed grant restarts nothing.

Not emulated for ElastiCache: resharding an installed cluster, IAM users with cluster mode enabled, `clusterMode: compatible`, password-authenticated RBAC
users, `TransitEncryptionMode: preferred`, Multi-AZ failover, backups, and TLS on Redis OSS 4.0.10 and 5.0.6 (their
images cannot serve it, so kind-aws refuses the pair).

### The MSK stand-in

Each `msk:` entry is an Amazon MSK provisioned cluster, declared with `aws_msk_cluster`'s argument names in camelCase
(CreateCluster's, nested as Terraform nests them) and checked with MSK's rules:

- `kafkaVersion` is one MSK creates clusters with: `3.8.x`, `3.9.x` (each also `.kraft`), `4.0.x.kraft`,
  `4.1.x.kraft` or `4.2.x.kraft`. 3.6.0 and 3.7.x are past MSK's end of support and refused with that reason. Every
  version runs KRaft (the ZooKeeper spellings too) from the official `apache/kafka` image at the newest patch of its
  line, pinned: 3.8.1, 3.9.2, 4.0.2, 4.1.2 and 4.2.2, as MSK's `.x` versions follow the patches.
- **The broker count:** MSK spreads brokers evenly over two or three Availability Zones, one at least in each, so the
  count must be a multiple of the zone count. With `brokerNodeGroupInfo.clientSubnets` (two or three, one per zone)
  the count must be a multiple of their number; without it, the count must be at least 2 and a multiple of 2 or 3.
  `numberOfBrokerNodes`, when given, must equal the number of `brokers`.
- **Encryption and authentication** follow the API's notes: SASL needs `clientBroker` `TLS` or `TLS_PLAINTEXT` and
  `inCluster` (default true); SASL with `TLS_PLAINTEXT` needs `unauthenticated` too; a `clientAuthentication` block
  must enable some method; `scramSecrets` need `sasl.scram`. `clientBroker` defaults to `TLS`, and without a
  `clientAuthentication` block clients are unauthenticated, both as in AWS. `clusterName` is 1 to 64 characters.

**Broker names are given, not derived.** AWS names a broker `b-<n>.<cluster>.<id>.c<cell>.kafka.<region>.amazonaws.com`,
and the `<id>` and `c<cell>` parts are chosen by AWS when the cluster is created; nothing in the cluster's arguments
predicts them. So `brokers` lists the names AWS handed out (from the bootstrap broker strings, or
`aws kafka list-nodes`), `b-1` first, and kind-aws checks that they have that shape and share one domain. A derived
pattern would produce names no real client was ever configured with. They are matched case-insensitively (AWS's own
examples are mixed case; DNS is not).

Which client listeners open is MSK's decision, made from `clientBroker` and `clientAuthentication`:

| Port | Listener | Open when |
| --- | --- | --- |
| 9092 | plaintext | `clientBroker` is `PLAINTEXT` or `TLS_PLAINTEXT` |
| 9094 | TLS, with a client certificate under mutual TLS | `clientBroker` is `TLS` or `TLS_PLAINTEXT`, and clients may be unauthenticated or `clientAuthentication.tls` is set |
| 9096 | SASL/SCRAM (SCRAM-SHA-512) over TLS | `clientAuthentication.sasl.scram` |

Each broker is its own pod, `msk-<cluster>-<n-1>`, and advertises its AWS name on every listener, so a client that
bootstraps from the names and follows the metadata reaches each broker by its real name. CoreDNS answers each broker
name with a Service of its own (`msk-<cluster>-b-<n>`) exposing just the open ports; a port MSK keeps closed is not
on it, and the broker does not listen on it either. The first three brokers (of those first installed) are also the
KRaft controllers (MSK runs its controllers out of sight); brokers reach each other and the controllers on ports MSK
gives clients nothing on (19092, 19093), over SASL/PLAIN as a super user (see ACLs). Each broker keeps its data on a
1Gi volume of the default storage class (local-path on kind).

Each broker's `broker.rack` is the ID of its Availability Zone, as on MSK: b-1 in the first zone, b-2 in the second,
round the zones (the client subnets, or two or three as the broker count implies). There is no account to ask for the
subnets' real zone IDs, so they are the region's first ones, `use1-az1` upward for us-east-1. A client that sets
`client.rack` fetches from the closest replica once a configuration sets `replica.selector.class` to
`org.apache.kafka.common.replica.RackAwareReplicaSelector`, as on MSK.

An installed cluster grows as MSK's UpdateBrokerCount does: name more brokers and install again. Brokers are added in
multiples of the cluster's zones and join as brokers only (the controllers stay those it was installed with); existing
partitions stay where they are until reassigned. Install refuses fewer brokers (MSK cannot remove them) and a change of
zones.

The TLS listeners serve a certificate for `*.<the brokers' domain>` (as AWS's does) and each broker name, from the
cluster's CA, `kind-aws <name> CA`. Clients that verify it need that CA: its `ca.crt` is in the
`kind-aws/msk-<cluster>-tls` Secret (`ssl.truststore.type=PEM`, `ssl.truststore.location=<that file>`), and
`kind-aws trust` makes this machine trust it. That is the one setting a client changes: AWS's certificates chain to a
public CA.

SCRAM users are `scramSecrets`; a password may name environment variables (`${MSK_APP_PASSWORD}`), expanded at install,
as RDS's `masterPassword` is. Each broker sets every listed user's password once it answers, and removes SCRAM users
the file no longer lists; a changed user list or password rolls the brokers. Usernames and passwords may not contain
whitespace, commas, brackets or quotes (they pass through `kafka-configs`).

The brokers start from MSK's default configuration (`auto.create.topics.enable=false`, one partition per topic,
`default.replication.factor` 3 and `min.insync.replicas` 2 for three zones or 2 and 1 for two, unclean leader election
on; the internal topics' replication follows the default), then apply `configurationInfo.serverProperties`, whose
keys win. Keys that make up the listeners and the quorum (`listeners`, `advertised.listeners`, `node.id`,
`process.roles`, `ssl.*`, `listener.name.*`, ...) are MSK's to set, and refused.

**Footprint:** each broker's JVM heap is `-Xms128m -Xmx256m`, and its pod requests 512Mi of memory and 100m of CPU
(a broker sits near 390Mi). A two-broker cluster therefore asks for about 1Gi.

The config maps one to one onto Terraform and the MSK API, so a future `kind-aws import` can generate it from
`terraform show -json`:

| kind-aws.yml | Terraform | MSK API |
| --- | --- | --- |
| `clusterName` | `aws_msk_cluster.cluster_name` | `ClusterName` |
| `kafkaVersion` | `kafka_version` | `KafkaVersion` |
| `numberOfBrokerNodes` | `number_of_broker_nodes` | `NumberOfBrokerNodes` |
| `brokers` | the hosts of the `bootstrap_brokers*` attributes, or `aws_msk_broker_nodes`' `node_info_list[].endpoints` | `ListNodes`' `BrokerNodeInfo.Endpoints`, or `GetBootstrapBrokers` |
| `brokerNodeGroupInfo.clientSubnets` | `broker_node_group_info.client_subnets` | `BrokerNodeGroupInfo.ClientSubnets` |
| `encryptionInfo.encryptionInTransit.clientBroker` | `encryption_info.encryption_in_transit.client_broker` | `EncryptionInfo.EncryptionInTransit.ClientBroker` |
| `encryptionInfo.encryptionInTransit.inCluster` | `encryption_info.encryption_in_transit.in_cluster` | `EncryptionInfo.EncryptionInTransit.InCluster` |
| `clientAuthentication.unauthenticated` | `client_authentication.unauthenticated` | `ClientAuthentication.Unauthenticated.Enabled` |
| `clientAuthentication.sasl.scram` | `client_authentication.sasl.scram` | `ClientAuthentication.Sasl.Scram.Enabled` |
| `clientAuthentication.sasl.iam` | `client_authentication.sasl.iam` | `ClientAuthentication.Sasl.Iam.Enabled` |
| `podIdentity[].msk.statements` | the `Allow` statements of the role's `aws_iam_policy` with `kafka-cluster:*` actions | the role's policy |
| `clientAuthentication.tls.certificateAuthorityArns` | `client_authentication.tls.certificate_authority_arns` | `ClientAuthentication.Tls.CertificateAuthorityArnList` |
| `scramSecrets[].username`, `.password` | the `secret_string` (`{"username", "password"}`) of each secret in `aws_msk_scram_secret_association.secret_arn_list` | `BatchAssociateScramSecret`'s `SecretArnList` |
| `configurationInfo.serverProperties` | `server_properties` of the `aws_msk_configuration` that `configuration_info.arn` names | `CreateConfiguration`'s `ServerProperties` |

Arguments with nothing to stand in for locally (`instance_type`, storage and throughput, security groups, encryption at
rest, monitoring and logging, tags) are not part of the config.

#### IAM access control

`clientAuthentication.sasl.iam` opens 9098, SASL over TLS, with both mechanisms MSK's clients use: `AWS_MSK_IAM`
(franz-go, aws-msk-iam-auth) and OAUTHBEARER (aws-msk-iam-sasl-signer). As in AWS it needs `clientBroker` TLS or
TLS_PLAINTEXT. A pod's role grants what it may do with its policy's statements, copied in as IAM writes them:

```yaml
podIdentity:
  - namespace: app
    serviceAccount: api
    roleArn: arn:aws:iam::111122223333:role/api
    msk:
      statements:
        - actions: [kafka-cluster:Connect]
          resources: [arn:aws:kafka:us-east-1:111122223333:cluster/orders/*]
        - actions: [kafka-cluster:DescribeTopic, kafka-cluster:ReadData, kafka-cluster:WriteData]
          resources: [arn:aws:kafka:us-east-1:111122223333:topic/orders/*/events]
        - actions: [kafka-cluster:AlterGroup, kafka-cluster:DescribeGroup]
          resources: [arn:aws:kafka:us-east-1:111122223333:group/orders/*/api-*]
```

Every connection must authenticate with a token signed for the broker it dialed, and every produce, fetch and group or
transactional request is authorized against the statements: a role without `kafka-cluster:Connect` is refused at
login, one without `WriteData` on a topic gets `TOPIC_AUTHORIZATION_FAILED`, and one without a group's
`AlterGroup` gets `GROUP_AUTHORIZATION_FAILED`. Actions take IAM's `*` and `?`. A resource's name may end in `*`. The
cluster UUID in an ARN is not checked (AWS assigns it). `Describe*` and cluster-level actions are accepted and grant
nothing more.

localiam runs only for a cluster with IAM: in each broker pod its Kafka proxy takes 9098 and the TLS, and a localiam
server beside it holds the principals and the grants. The broker listens behind it on loopback (the proxy logs in to
it as a super user, see ACLs), advertising its AWS name on 9098, so metadata sends clients back through the proxies with
nothing rewritten. The reason for each refusal is in the `localiam-proxy` container's log. A changed grant restarts
nothing.

#### Mutual TLS with AWS Private CA

`clientAuthentication.tls.certificateAuthorityArns` makes 9094 take clients by certificate, as MSK does: the client
presents one signed by one of the listed private CAs, or the TLS handshake fails. As in AWS it needs `clientBroker` TLS
(or TLS_PLAINTEXT with unauthenticated too). With `unauthenticated: true` as well, 9094 still asks for a certificate
but lets a client in without one, or with one no listed CA signed, as an anonymous client.

```yaml
msk:
  - clusterName: orders
    ...
    clientAuthentication:
      tls:
        certificateAuthorityArns:
          - arn:aws:acm-pca:us-east-1:111122223333:certificate-authority/11111111-2222-3333-4444-555555555555
```

Each ARN stands for a CA of its own, made once however many clusters name it: a cert-manager CA whose issuer is named
`acm-pca-<id>`, a ClusterIssuer on a kind-aws cluster (an Issuer in the instance's namespace for `kind-aws services`).
A workload gets its client certificate where in AWS it would ask the private CA, from a Certificate on that issuer:

```yaml
apiVersion: cert-manager.io/v1
kind: Certificate
metadata: {name: orders-client, namespace: app}
spec:
  secretName: orders-client
  commonName: app
  usages: [client auth]
  issuerRef: {kind: ClusterIssuer, name: acm-pca-11111111-2222-3333-4444-555555555555}
```

The brokers trust exactly the cluster's CAs (their certificates, in the `msk-<cluster>-client-cas` ConfigMap), so a
certificate from another cluster's CA, or kind-aws's own, is refused. A client's principal is its certificate's
distinguished name, as on MSK, which ACLs name (below).

#### ACLs

The brokers authorize with Kafka ACLs, as MSK's do: they run Kafka's `StandardAuthorizer` with MSK's
`allow.everyone.if.no.acl.found=true`, so a topic, group or cluster no ACL names is open to every client, and one an ACL
names is open only as its ACLs say. The principals are MSK's: `User:ANONYMOUS` on 9092 and on an unauthenticated 9094,
`User:<username>` for SCRAM, and the certificate's distinguished name for mutual TLS. Clients manage ACLs as they would
on MSK, with `kafka-acls.sh` or the AdminClient over any listener; while no ACL names the cluster, any client may. A
configuration can set `allow.everyone.if.no.acl.found=false`, as on MSK.

IAM clients are not held to ACLs, as on MSK: their grants decide (above). The brokers' own traffic is not either: they
reach each other and the controllers as `kind-aws-broker`, and localiam's proxy reaches them as `kind-aws-iam`, both
super users with passwords in the `msk-<cluster>` Secret. In a broker, `/tmp/admin.properties` is a client config for
the internal listener (19092) as `kind-aws-broker`, for `kafka-*.sh --command-config`.

A cluster installed before ACLs restarts all its brokers together on its next install: its internal listeners change
protocol, and a quorum restarted a broker at a time would be split between the two.

#### MSK Serverless

`mskServerless:` mirrors `aws_msk_serverless_cluster`, with the bootstrap name AWS assigned given as provisioned broker
names are:

```yaml
mskServerless:
  - clusterName: events
    bootstrap: boot-x7k2m9qa.c2.kafka-serverless.us-east-1.amazonaws.com
    vpcConfigs:
      - subnetIds: [subnet-0a1b, subnet-2c3d]       # required as in AWS, unused here
    clientAuthentication: {sasl: {iam: {enabled: true}}}
```

| kind-aws.yml | Terraform (`aws_msk_serverless_cluster`) | API (`CreateClusterV2`, `Serverless`) |
| --- | --- | --- |
| `clusterName` | `cluster_name` | `ClusterName` |
| `vpcConfigs[].subnetIds`, `securityGroupIds` | `vpc_config.subnet_ids`, `security_group_ids` | `VpcConfigs` |
| `clientAuthentication.sasl.iam.enabled` | `client_authentication.sasl.iam.enabled` | `ClientAuthentication.Sasl.Iam` |
| `bootstrap` | the `bootstrap_brokers_sasl_iam` attribute, without the port | `GetBootstrapBrokers` |

It stands in as three brokers, IAM only on 9098 behind localiam, exactly as a provisioned cluster with
`sasl.iam` (above): three because Serverless fixes a topic's replication factor at 3, so a client that asks for it gets
it. The bootstrap name resolves to a Service over all three (`msk-<cluster>-boot`); each broker advertises a name of its
own under the bootstrap's domain, `b-<n>.<id>.c<N>.kafka-serverless.<region>.amazonaws.com`, which metadata returns
and CoreDNS answers. Grants are `podIdentity[].msk.statements` with the cluster's ARNs, as for a provisioned cluster,
and ACLs work the same way. The brokers run Kafka 3.9 (Serverless names no version) with MSK's defaults for three
zones. A provisioned and a Serverless cluster may not share a name.

Not emulated for MSK Serverless: its quotas (partitions, throughput, connections) and its restrictions on topic
configuration.

Not emulated for MSK: public access ports (9194, 9196, 9198) and IPv6 ports, Express brokers, ZooKeeper mode, tiered
storage, and the connection to a closed port: AWS's security groups decide that; here the broker name's Service has no
such port, so the client gets no answer.

Not emulated: ECR authentication and image digests (`kind-aws push` re-serializes the manifest, so pin tags, not
digests), IAM policy beyond bucket read/write, security groups and IRSA.
