# Components

What runs where on a kind-aws cluster, how kind-aws keeps your kubeconfig, and how the code is laid out.

## How the pieces run

One binary and one image (`ghcr.io/blairham/kind-aws`, distroless). In the cluster's `kind-aws` namespace: the webhook
Deployment, the agent DaemonSet (host network, on every node), the STS stand-in, SeaweedFS, the registry, one MySQL or Postgres StatefulSet per RDS
instance, a primary and a replica Deployment per ElastiCache replication group (one StatefulSet of every node with cluster mode
enabled), and a StatefulSet (a pod per broker)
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

The services commands are different: they always take `-context`, never read your current context and never write a
kubeconfig, because the cluster is not kind-aws's.

## Code layout

The repository holds two Go modules. `go.work` joins them for development, and `make` runs both.

| Path | What it is |
| --- | --- |
| `cmd/kind-aws`, `command/` | The CLI. The hidden commands `webhook`, `agent`, `lb-controller`, `proxy` and `alb` are the processes the image runs |
| `provider/` | kind-aws as a [cluster-providers](https://github.com/blairham/cluster-providers) provider ([kind-compose and cluster-providers](../reference/integrations.md)) |
| `internal/lifecycle` | What create, install and delete do beside kind, shared by the CLI and `provider/` |
| `internal/cluster` | kind cluster creation (node groups, EKS's topology labels), image loading, the nodes' registry mirrors |
| `internal/lb` | The load balancer controller, through the Docker Engine API |
| `internal/registry`, `internal/s3sync` | `kind-aws push`, and admin access to the S3 stand-in |
| `addons/` | **A module of its own** (`github.com/blairham/kind-aws/addons`): the add-ons and data services, meant to install on any cluster. It never depends on the root module, the kind library, docker or the AWS SDK |
| `addons/config` | `kind-aws.yml`: its types, defaults and AWS's validation rules |
| `addons/stack` | Every add-on's objects, applied with server-side apply (field manager `kind-aws`), and the services layer's instances |
| `addons/podidentity` | The Pod Identity webhook and agent |
| `addons/alb` | The ALB stand-in's router |
