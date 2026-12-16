# kind-eks

[![CI](https://github.com/blairham/kind-eks/actions/workflows/ci.yml/badge.svg)](https://github.com/blairham/kind-eks/actions/workflows/ci.yml)
[![Release](https://img.shields.io/github/v/release/blairham/kind-eks?sort=semver)](https://github.com/blairham/kind-eks/releases/latest)
[![CodeQL](https://github.com/blairham/kind-eks/actions/workflows/codeql.yml/badge.svg)](https://github.com/blairham/kind-eks/actions/workflows/codeql.yml)
[![OpenSSF Scorecard](https://api.scorecard.dev/projects/github.com/blairham/kind-eks/badge)](https://scorecard.dev/viewer/?uri=github.com/blairham/kind-eks)
[![Go version](https://img.shields.io/github/go-mod/go-version/blairham/kind-eks)](go.mod)
[![License: Apache-2.0](https://img.shields.io/badge/license-Apache--2.0-blue.svg)](LICENSE)

A kind cluster shaped like an EKS cluster, with local stand-ins for the AWS services EKS workloads depend on, so
the same manifests (or the same compose project through [kind-compose](https://github.com/blairham/kind-compose))
run on your machine exactly as they run on EKS: same node groups, storage classes, load balancer class, database
hostname, bucket name and Pod Identity association.

| On EKS | kind-eks stand-in |
| --- | --- |
| Managed node groups (labels, taints) | A kind worker per node, labeled `eks.amazonaws.com/nodegroup=<group>` plus the group's labels and taints |
| GPU node group + NVIDIA device plugin | `nvidia.com/gpu` advertised on the group's nodes (the pods run on the CPU) |
| metrics-server add-on | metrics-server, always (pinned release manifest, `--kubelet-insecure-tls` for kind's kubelets) |
| EBS CSI storage classes (`gp3`, ...) | Classes of those names on kind's local-path provisioner |
| AWS Load Balancer Controller (`service.k8s.aws/nlb`) | A controller beside the nodes that publishes each LoadBalancer Service's ports on this machine and writes the address to its status |
| AWS Load Balancer Controller, ALB (`ingressClassName: alb`) | With `loadBalancer.alb`, a router in the cluster serves every alb Ingress's HTTP listeners (`listen-ports`) on this machine, in the controller's rule order, and writes the address to its status |
| ACM (certificates on an ALB's HTTPS listeners) | With `loadBalancer.alb`, cert-manager and a CA of the cluster's own: an Ingress's `certificate-arn` (or its hosts, as ACM's discovery) gets a certificate for its hosts, served on its HTTPS listeners. `kind-eks trust` makes this machine trust the CA |
| RDS (MySQL) | A MySQL per instance with RDS's master user; CoreDNS answers the **real endpoint name** with it, so `DB_HOST` is unchanged |
| S3 | An S3 API (SeaweedFS) with the same bucket names, published on this machine |
| ECR | A registry every node pulls the ECR registries' images from, by their ECR names, and nothing else: an image never pushed fails to pull, as one missing from ECR does. `kind-eks push` fills it from docker |
| EKS Pod Identity | A webhook that gives pods running as an associated service account EKS's environment and token, and an agent at `169.254.170.23` that exchanges the token for the role's credentials, allowed exactly the buckets the association names |

## Use

```sh
kind-eks create -c kind-eks.yml  # the cluster and every add-on; run again to update
kubectl --context kind-<name> get nodes
kind-eks push <account>.dkr.ecr.<region>.amazonaws.com/app:v1                      # into the ECR stand-in; pods pull it by that name
kind-eks load -node-group default <account>.dkr.ecr.<region>.amazonaws.com/app:v1   # or side-load it, with no ecr: section
kind-eks s3 sync ./data s3://my-bucket/data                                         # seed a bucket
kind-eks trust                                                                      # trust the ACM stand-in's CA (asks for your password)
eval "$(kind-eks s3 env)"; aws s3 ls                                                # the S3 stand-in from this machine
kind-eks status                                                                     # every published port reaches the cluster
kind-eks delete
```

## Install

```sh
brew install blairham/tap/kind-eks
make install          # from a checkout, into $(go env GOPATH)/bin
```

Needs docker (colima, Docker Desktop, ...) and nothing else: kind is used as a library. A release pulls its own
image, `ghcr.io/blairham/kind-eks:<version>`, the first time it needs it. A build from a checkout uses the locally
built `kind-eks:dev`, so run `make image` first (or pass `-image`).

See [docs/cli.md](docs/cli.md) for every command and option, [CONTRIBUTING.md](CONTRIBUTING.md) before opening a
pull request, and [SECURITY.md](SECURITY.md) for what kind-eks can touch and how to verify a release.

## Kubeconfig

`create` and `install` add the context `kind-<name>` to your kubeconfig, so kubectl and k9s see it, and never change
your current context (`-no-merge-context` skips this). kind-eks also keeps its own copy in
`$XDG_STATE_HOME/kind-eks/<name>/kubeconfig` (or wherever `-kubeconfig` says).

## kind-eks.yml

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

One binary and one image (`ghcr.io/blairham/kind-eks`, distroless). In the cluster's `kind-eks` namespace: the webhook
Deployment, the agent DaemonSet (host network, on every node), SeaweedFS, the registry and one MySQL StatefulSet per RDS
instance. Each node's containerd reads `/etc/containerd/certs.d`, where every ECR registry's `hosts.toml` names the
registry's cluster IP as its server (a cluster created by kind-eks before 0.1.0 lacks that, and must be recreated to use
`ecr:`).
With `loadBalancer.alb`, the ALB router (`kind-eks alb`, a Deployment in `kind-eks`) and the `alb` IngressClass.
Beside the nodes, on the `kind` docker network: the load balancer controller container and one proxy container per
LoadBalancer Service. Generated keys and the webhook's certificate are kept across `install`s.

When docker runs in a VM (Colima, Docker Desktop), a published port that another process on this machine already
holds is accepted by docker and silently reaches that other process. `create`, `install` and `kind-eks status` probe
every published port from this machine, and name the process when the answer is not the cluster's proxy. A Service
whose port docker refuses outright gets no address in its status.

### The ALB stand-in

An Ingress written for EKS runs unchanged: the router serves every Ingress of class `alb` (also by the
`kubernetes.io/ingress.class` annotation, or with no class when `alb.default` is set) on the load balancer address, one
listener per HTTP port in `alb.ingress.kubernetes.io/listen-ports` (80 when it is unset), and publishes those ports
through the load balancer stand-in, so `kind-eks status` checks them too. Rules are evaluated as the AWS Load Balancer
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
`kind-eks <name> CA`. The ARN's value is not read: the certificate is for the Ingress's hosts (`spec.tls` and its
rules), or for `localhost` and the address when it names none. An HTTPS listener with neither an ARN nor a host is
skipped, as ACM's discovery would find nothing. A listener offers every certificate of the Ingresses on it and
picks by SNI. `ssl-redirect` sends every request on the HTTP listeners to HTTPS with a 301.

Clients reject the certificates until this machine trusts the CA: `curl -k`, `curl --cacert <(kind-eks trust -print)`,
or `kind-eks trust` once, which adds it to the login keychain on macOS (and prints the root commands elsewhere).
`create` and `install` never change what this machine trusts. The CA is kept across `install`s; `kind-eks trust
-remove` takes it out again.

Not emulated: ECR authentication and image digests (`kind-eks push` re-serializes the manifest, so pin tags, not
digests), IAM policy beyond bucket read/write, security groups, IRSA, and credential expiry
(issued credentials state a six-hour expiry; the keys behind them are long-lived).
