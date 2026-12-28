# Getting started

This makes an EKS-shaped cluster with two nodes in one node group, an S3 bucket and an ECR registry, seeds the
bucket, runs an image by its ECR name, and deletes it all. It needs docker and nothing else: kind is used as a
library.

## 1. Install

kind-aws reaches you through kind-compose's plugin registry; see [Quick start](../README.md#quick-start). From a
checkout of this repository instead:

```sh
make build image      # build/kind-aws, and the image kind-aws:dev that a development build installs
export PATH="$PWD/build:$PATH"
```

A release pulls its own image, `ghcr.io/blairham/kind-aws:<version>`, the first time it needs it, so `make image` is
only for a build from a checkout.

## 2. Describe the cluster

In an empty directory, `kind-aws.yml`:

```yaml
name: demo
nodeGroups:
  - name: default
    count: 2
s3:
  buckets: [demo]
ecr:
  registries: [123456789012.dkr.ecr.us-east-1.amazonaws.com]
```

Everything else takes EKS's defaults: region `us-east-1`, instance type `t3.medium`, the nodes round the region's
zones. [kind-aws.yml](reference/config.md) has every section.

The file is checked strictly before anything is made. Misspell `nodeGroups` and `create` exits 3 having done nothing:

```text
Error: kind-aws.yml: error unmarshaling JSON: while decoding JSON: json: unknown field "nodeGroup"
```

## 3. Create it

```sh
kind-aws create
```

This makes the kind cluster `demo`, loads kind-aws's image into its nodes, starts the load balancer controller
beside them, installs the add-ons, and waits for them. It takes a few minutes the first time. It ends with where
things are:

```text
cluster demo is ready
  kubeconfig: ~/.local/state/kind-aws/demo/kubeconfig (context kind-demo)
  S3:         http://127.0.0.1:8333 (eval "$(kind-aws s3 env)" for its admin keys)
  ECR:        127.0.0.1:5001 (kind-aws push <ecr image>, or docker push 127.0.0.1:5001/<repo>:<tag>)
```

`create` also adds the context `kind-demo` to your kubeconfig and says so on stderr; your current context is left as
it was. Pass `-no-merge-context` to leave your kubeconfig alone. Run `create` again at any time: the cluster is kept
and the add-ons are re-applied.

## 4. Look at the nodes

```sh
kubectl --context kind-demo get nodes -L eks.amazonaws.com/nodegroup,topology.kubernetes.io/zone,node.kubernetes.io/instance-type
```

```text
NAME                 STATUS   ROLES           AGE     VERSION   NODEGROUP   ZONE         INSTANCE-TYPE
demo-control-plane   Ready    control-plane   2m18s   v1.37.0               us-east-1a   t3.medium
demo-worker          Ready    <none>          2m7s    v1.37.0   default     us-east-1a   t3.medium
demo-worker2         Ready    <none>          2m7s    v1.37.0   default     us-east-1b   t3.medium
```

The workers carry EKS's labels, so a manifest that selects a node group or spreads over zones schedules as it does on
EKS. kind-aws's own pods (Pod Identity's webhook and agent, the STS, S3 and ECR stand-ins) run in the `kind-aws`
namespace.

## 5. Seed and read the bucket

```sh
mkdir data && echo hello > data/hello.txt
kind-aws s3 sync ./data s3://demo/data
```

```text
1 uploaded, 0 already there
```

`s3 sync` writes to the S3 stand-in only, never to AWS. To use the AWS CLI against the stand-in from this machine:

```sh
eval "$(kind-aws s3 env)"     # AWS_ENDPOINT_URL_S3, the admin keys and the region
aws s3 ls s3://demo/data/
```

```text
2026-12-28 09:26:31          6 hello.txt
```

In the cluster, the bucket keeps its name. A pod's access comes from a Pod Identity association: see
[Pod Identity and STS](reference/pod-identity.md).

## 6. Run an image by its ECR name

```sh
docker tag busybox:1.37 123456789012.dkr.ecr.us-east-1.amazonaws.com/hello:v1
kind-aws push 123456789012.dkr.ecr.us-east-1.amazonaws.com/hello:v1
kubectl --context kind-demo run hello --restart=Never \
  --image=123456789012.dkr.ecr.us-east-1.amazonaws.com/hello:v1 -- echo hello from ECR
kubectl --context kind-demo logs hello
```

```text
hello from ECR
```

The nodes pull the ECR registry's names from the stand-in and from nothing else. An image that was never pushed
fails to pull, as one missing from ECR does, rather than reaching AWS:

```sh
kubectl --context kind-demo run missing --restart=Never \
  --image=123456789012.dkr.ecr.us-east-1.amazonaws.com/missing:v1
kubectl --context kind-demo get pod missing     # ImagePullBackOff
```

## 7. Check the published ports

```sh
kind-aws status
```

```text
127.0.0.1:5001         kind-aws/ecr                    ok
127.0.0.1:8333         kind-aws/s3                     ok
```

`status` connects to every port the cluster publishes and checks that the cluster answers. When docker runs in a VM, a
port another process already holds can look published while reaching that process; `status` names it and exits 5.

## 8. Delete it

```sh
kind-aws delete
```

```text
Deleted nodes: ["demo-worker" "demo-worker2" "demo-control-plane"]
removed context kind-demo from ~/.kube/config
deleted kind cluster demo
```

`delete` removes the cluster, the load balancer controller and its proxies, and the context it added. The bucket's
data goes with it.

## Next

- [kind-aws.yml](reference/config.md): node groups, load balancers, and the RDS, ElastiCache and MSK stand-ins.
- [The stand-ins](reference/stand-ins.md): what each AWS service becomes.
- [Services in any cluster](reference/services.md): the data services in a cluster kind-aws did not make.
- [CLI reference](cli.md): every command and option.
