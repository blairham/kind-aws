# Command reference

<!-- Generated from the commands' own help by `make docs`. Do not edit by hand. -->

```
kind-aws [general options] <command> [options] [args]
```

Options take one dash or two (`-config`, `--config`), and may come before the command.
Errors go to standard error and the exit code is 1.

| Command | What it does |
| --- | --- |
| [`create`](#create) | Create the EKS-shaped kind cluster (if missing) and install its add-ons |
| [`install`](#install) | Install or update the add-ons on the existing cluster |
| [`delete`](#delete) | Delete the cluster, its load balancer proxies and its data |
| [`push`](#push) | Push docker images into the ECR stand-in, by their ECR names |
| [`load`](#load) | Load docker images into the nodes, in place of pulls from a private registry |
| [`kubeconfig`](#kubeconfig) | Print the path of the cluster's kubeconfig |
| [`s3`](#s3) | Work with the S3 stand-in (sync, env) |
| [`s3 env`](#s3-env) | Print variables that point AWS tools at the S3 stand-in |
| [`s3 sync`](#s3-sync) | Upload a local directory into an S3 stand-in bucket |
| [`status`](#status) | Check that each published port reaches the cluster from this machine |
| [`trust`](#trust) | Trust the cluster's CA on this machine (the ACM stand-in's certificates) |
| [`version`](#version) | Print the version |

## create

Create the EKS-shaped kind cluster (if missing) and install its add-ons.

```text
Usage: kind-aws create [options]

  Create the kind cluster kind-aws.yml describes, unless it exists: a control
  plane, plus a worker for each node in each node group, labeled
  eks.amazonaws.com/nodegroup=<group> with the group's labels and taints.
  Then install everything else the file asks for, as install does.

  Run it again at any time: an existing cluster is kept and the add-ons are
  re-applied.

General Options:

  -c, -config=<path>
    The kind-aws.yml describing the cluster. Defaults to ./kind-aws.yml.

  -kubeconfig=<path>
    Where the cluster's kubeconfig is written and read. Defaults to
    $XDG_STATE_HOME/kind-aws/<name>/kubeconfig (~/.local/state/...).

  -no-merge-context
    Leave your kubeconfig alone this time. By default every command that
    finds the cluster running and reachable (create, install, status,
    load, push, s3, trust, kubeconfig) makes sure your kubeconfig
    (KUBECONFIG's, else ~/.kube/config) has its context, kind-<name>: a
    missing one is added and a stale one (an old API server port) updated,
    saying so on stderr only then. Nothing else in it changes, and never
    your current context. delete always removes the context. kind-aws's
    own kubeconfig (-kubeconfig) is kept current either way.

Options:

  -image=<ref>
    kind-aws's own image, which runs the pod identity webhook and agent and
    the load balancer controller. It is pulled into docker if missing, then
    loaded into the nodes. Defaults to ghcr.io/blairham/kind-aws:<version>
    for a release, and kind-aws:dev (make image) for a development build.
```

## install

Install or update the add-ons on the existing cluster.

```text
Usage: kind-aws install [options]

  Apply every add-on kind-aws.yml asks for to its existing cluster, and wait
  for them to be ready:

    metrics-server   always, as on EKS (kubectl top, HPAs)
    storageClasses   each a class on kind's local-path provisioner
    nodeGroups gpus  nvidia.com/gpu advertised on the group's nodes
    rds              a MySQL per instance, and CoreDNS answering the real
                     endpoint name with it, so DB_HOST stays the same
    elasticache      a Valkey or Redis OSS primary (and its read replicas)
                     per replication group at its real endpoint names, with
                     TLS from the cluster's CA and the AUTH token as AWS
                     serves them
    msk              a Kafka broker pod per MSK broker (KRaft), each at its
                     real broker name, on the ports MSK opens: 9092
                     plaintext, 9094 TLS, 9096 SASL/SCRAM
    s3               an S3 API (SeaweedFS) with the buckets, published on
                     this machine; 'kind-aws s3 env' prints how to reach it
    ecr              a registry every node pulls the ECR registries' images
                     from, and nothing else; 'kind-aws push' fills it
    podIdentity      EKS Pod Identity: a webhook that gives pods running as
                     an associated service account EKS's environment and
                     token, and an agent at 169.254.170.23 that exchanges it
                     for the role's credentials (scoped to its buckets)
    loadBalancer     a controller serving LoadBalancer Services of the
                     listed classes: their ports are published on this
                     machine and the address written to their status

  Keys already issued are kept, so pods holding credentials keep working.

General Options:

  -c, -config=<path>
    The kind-aws.yml describing the cluster. Defaults to ./kind-aws.yml.

  -kubeconfig=<path>
    Where the cluster's kubeconfig is written and read. Defaults to
    $XDG_STATE_HOME/kind-aws/<name>/kubeconfig (~/.local/state/...).

  -no-merge-context
    Leave your kubeconfig alone this time. By default every command that
    finds the cluster running and reachable (create, install, status,
    load, push, s3, trust, kubeconfig) makes sure your kubeconfig
    (KUBECONFIG's, else ~/.kube/config) has its context, kind-<name>: a
    missing one is added and a stale one (an old API server port) updated,
    saying so on stderr only then. Nothing else in it changes, and never
    your current context. delete always removes the context. kind-aws's
    own kubeconfig (-kubeconfig) is kept current either way.

Options:

  -image=<ref>
    kind-aws's own image, which runs the pod identity webhook and agent and
    the load balancer controller. It is pulled into docker if missing, then
    loaded into the nodes. Defaults to ghcr.io/blairham/kind-aws:<version>
    for a release, and kind-aws:dev (make image) for a development build.
```

## delete

Delete the cluster, its load balancer proxies and its data.

```text
Usage: kind-aws delete [options]

  Delete the kind cluster, the load balancer controller and every proxy it
  started. Everything in the cluster goes with it: the RDS and S3 stand-ins'
  data and every volume. Its context is removed from your kubeconfig,
  whatever -no-merge-context says.

General Options:

  -c, -config=<path>
    The kind-aws.yml describing the cluster. Defaults to ./kind-aws.yml.

  -kubeconfig=<path>
    Where the cluster's kubeconfig is written and read. Defaults to
    $XDG_STATE_HOME/kind-aws/<name>/kubeconfig (~/.local/state/...).

  -no-merge-context
    Leave your kubeconfig alone this time. By default every command that
    finds the cluster running and reachable (create, install, status,
    load, push, s3, trust, kubeconfig) makes sure your kubeconfig
    (KUBECONFIG's, else ~/.kube/config) has its context, kind-<name>: a
    missing one is added and a stale one (an old API server port) updated,
    saying so on stderr only then. Nothing else in it changes, and never
    your current context. delete always removes the context. kind-aws's
    own kubeconfig (-kubeconfig) is kept current either way.
```

## push

Push docker images into the ECR stand-in, by their ECR names.

```text
Usage: kind-aws push [options] <image>...

  Copy images from docker into the ECR stand-in under the same repository
  and tag, so pods that name the ECR reference pull them, as on EKS:

    kind-aws push 123456789012.dkr.ecr.us-east-1.amazonaws.com/app:v1

  Each image must name one of the ecr: section's registries and a tag (not
  a digest). docker's image is not retagged. The nodes pull those
  registries from the stand-in and from nothing else, so an image that was
  never pushed fails to pull, as one missing from ECR does.

  docker push <address>:<port>/<repo>:<tag> reaches the same registry; pods
  may name an image that way too.

General Options:

  -c, -config=<path>
    The kind-aws.yml describing the cluster. Defaults to ./kind-aws.yml.

  -kubeconfig=<path>
    Where the cluster's kubeconfig is written and read. Defaults to
    $XDG_STATE_HOME/kind-aws/<name>/kubeconfig (~/.local/state/...).

  -no-merge-context
    Leave your kubeconfig alone this time. By default every command that
    finds the cluster running and reachable (create, install, status,
    load, push, s3, trust, kubeconfig) makes sure your kubeconfig
    (KUBECONFIG's, else ~/.kube/config) has its context, kind-<name>: a
    missing one is added and a stale one (an old API server port) updated,
    saying so on stderr only then. Nothing else in it changes, and never
    your current context. delete always removes the context. kind-aws's
    own kubeconfig (-kubeconfig) is kept current either way.
```

## load

Load docker images into the nodes, in place of pulls from a private registry.

```text
Usage: kind-aws load [options] <image>...

  Copy images from docker into every node, under their own names, so pods
  that name them (an ECR reference, for one) start without pulling: their
  pull policy is IfNotPresent unless the tag is latest. Pull each image into
  docker first (for ECR: aws ecr get-login-password | docker login ...).
  Images already in a node at the same ID are skipped.

  With an ecr: section, prefer kind-aws push: pods then pull, as on EKS.

General Options:

  -c, -config=<path>
    The kind-aws.yml describing the cluster. Defaults to ./kind-aws.yml.

  -kubeconfig=<path>
    Where the cluster's kubeconfig is written and read. Defaults to
    $XDG_STATE_HOME/kind-aws/<name>/kubeconfig (~/.local/state/...).

  -no-merge-context
    Leave your kubeconfig alone this time. By default every command that
    finds the cluster running and reachable (create, install, status,
    load, push, s3, trust, kubeconfig) makes sure your kubeconfig
    (KUBECONFIG's, else ~/.kube/config) has its context, kind-<name>: a
    missing one is added and a stale one (an old API server port) updated,
    saying so on stderr only then. Nothing else in it changes, and never
    your current context. delete always removes the context. kind-aws's
    own kubeconfig (-kubeconfig) is kept current either way.

Options:

  -node-group=<name>
    Load only into this node group's nodes. Repeatable. Large images need
    only be where the pods that use them can run.
```

## kubeconfig

Print the path of the cluster's kubeconfig.

```text
Usage: kind-aws kubeconfig [options]

  Print the path of the cluster's kubeconfig. Its context is kind-<name>.
  With the cluster running, its context is also kept in your own
  kubeconfig (see -no-merge-context).

    export KUBECONFIG=$(kind-aws kubeconfig)

General Options:

  -c, -config=<path>
    The kind-aws.yml describing the cluster. Defaults to ./kind-aws.yml.

  -kubeconfig=<path>
    Where the cluster's kubeconfig is written and read. Defaults to
    $XDG_STATE_HOME/kind-aws/<name>/kubeconfig (~/.local/state/...).

  -no-merge-context
    Leave your kubeconfig alone this time. By default every command that
    finds the cluster running and reachable (create, install, status,
    load, push, s3, trust, kubeconfig) makes sure your kubeconfig
    (KUBECONFIG's, else ~/.kube/config) has its context, kind-<name>: a
    missing one is added and a stale one (an old API server port) updated,
    saying so on stderr only then. Nothing else in it changes, and never
    your current context. delete always removes the context. kind-aws's
    own kubeconfig (-kubeconfig) is kept current either way.
```

## s3

Work with the S3 stand-in (sync, env).

```text
Usage: kind-aws s3 <subcommand> [options] [args]

  The S3 stand-in, reached on this machine through the load balancer
  controller, with its admin keys.
```

## s3 env

Print variables that point AWS tools at the S3 stand-in.

```text
Usage: kind-aws s3 env [options]

  Print export lines for the S3 stand-in's endpoint and admin keys, for the
  AWS CLI and SDKs on this machine:

    eval "$(kind-aws s3 env)"
    aws s3 ls

  They replace your AWS credentials in that shell, so open a new one (or
  unset them) before talking to AWS again.

General Options:

  -c, -config=<path>
    The kind-aws.yml describing the cluster. Defaults to ./kind-aws.yml.

  -kubeconfig=<path>
    Where the cluster's kubeconfig is written and read. Defaults to
    $XDG_STATE_HOME/kind-aws/<name>/kubeconfig (~/.local/state/...).

  -no-merge-context
    Leave your kubeconfig alone this time. By default every command that
    finds the cluster running and reachable (create, install, status,
    load, push, s3, trust, kubeconfig) makes sure your kubeconfig
    (KUBECONFIG's, else ~/.kube/config) has its context, kind-<name>: a
    missing one is added and a stale one (an old API server port) updated,
    saying so on stderr only then. Nothing else in it changes, and never
    your current context. delete always removes the context. kind-aws's
    own kubeconfig (-kubeconfig) is kept current either way.
```

## s3 sync

Upload a local directory into an S3 stand-in bucket.

```text
Usage: kind-aws s3 sync [options] <dir> s3://<bucket>/<prefix>

  Upload every file under dir to the bucket in the S3 stand-in (never to
  AWS), skipping files already there at the same size. Use it to seed a
  bucket with a copy of real data, downloaded first:

    aws s3 sync s3://<real-bucket>/data/ ./data/
    kind-aws s3 sync ./data s3://<bucket>/data

General Options:

  -c, -config=<path>
    The kind-aws.yml describing the cluster. Defaults to ./kind-aws.yml.

  -kubeconfig=<path>
    Where the cluster's kubeconfig is written and read. Defaults to
    $XDG_STATE_HOME/kind-aws/<name>/kubeconfig (~/.local/state/...).

  -no-merge-context
    Leave your kubeconfig alone this time. By default every command that
    finds the cluster running and reachable (create, install, status,
    load, push, s3, trust, kubeconfig) makes sure your kubeconfig
    (KUBECONFIG's, else ~/.kube/config) has its context, kind-<name>: a
    missing one is added and a stale one (an old API server port) updated,
    saying so on stderr only then. Nothing else in it changes, and never
    your current context. delete always removes the context. kind-aws's
    own kubeconfig (-kubeconfig) is kept current either way.

Options:

  -workers=<n>
    Uploads at once. Default 16.
```

## status

Check that each published port reaches the cluster from this machine.

```text
Usage: kind-aws status [options]

  Connect to every port the cluster's LoadBalancer Services publish, from
  this machine, and check that this cluster's proxy is what answers. When
  docker runs in a VM (Colima, Docker Desktop, ...) a port another process
  already holds looks published to docker, while connections to it reach
  that process: such a port is listed with the processes listening on it.

  A port lost that way stays lost after the other process exits: free it,
  then restart the Service's proxy container (each problem names it).

  Exits 1 when a port does not reach the cluster. create and install make
  the same check and warn; run this after adding Services of your own.

General Options:

  -c, -config=<path>
    The kind-aws.yml describing the cluster. Defaults to ./kind-aws.yml.

  -kubeconfig=<path>
    Where the cluster's kubeconfig is written and read. Defaults to
    $XDG_STATE_HOME/kind-aws/<name>/kubeconfig (~/.local/state/...).

  -no-merge-context
    Leave your kubeconfig alone this time. By default every command that
    finds the cluster running and reachable (create, install, status,
    load, push, s3, trust, kubeconfig) makes sure your kubeconfig
    (KUBECONFIG's, else ~/.kube/config) has its context, kind-<name>: a
    missing one is added and a stale one (an old API server port) updated,
    saying so on stderr only then. Nothing else in it changes, and never
    your current context. delete always removes the context. kind-aws's
    own kubeconfig (-kubeconfig) is kept current either way.
```

## trust

Trust the cluster's CA on this machine (the ACM stand-in's certificates).

```text
Usage: kind-aws trust [options]

  The ACM stand-in issues the certificates of the ALB stand-in's HTTPS
  listeners, and of ElastiCache's and MSK's TLS, from a CA of the cluster's
  own. Until this machine trusts that CA, clients reject them:
  curl -k, or curl --cacert <(kind-aws trust -print).

  trust adds the CA to this machine's trust store. On macOS that is the login
  keychain, and macOS asks for your password; elsewhere trust prints the
  commands to run, since they need root. create and install never do this:
  it changes what this machine trusts. The CA lives as long as the cluster.

Options:

  -print
    Print the CA certificate (PEM) and change nothing.

  -remove
    Remove the CA from this machine's trust store.

General Options:

  -c, -config=<path>
    The kind-aws.yml describing the cluster. Defaults to ./kind-aws.yml.

  -kubeconfig=<path>
    Where the cluster's kubeconfig is written and read. Defaults to
    $XDG_STATE_HOME/kind-aws/<name>/kubeconfig (~/.local/state/...).

  -no-merge-context
    Leave your kubeconfig alone this time. By default every command that
    finds the cluster running and reachable (create, install, status,
    load, push, s3, trust, kubeconfig) makes sure your kubeconfig
    (KUBECONFIG's, else ~/.kube/config) has its context, kind-<name>: a
    missing one is added and a stale one (an old API server port) updated,
    saying so on stderr only then. Nothing else in it changes, and never
    your current context. delete always removes the context. kind-aws's
    own kubeconfig (-kubeconfig) is kept current either way.
```

## version

Print the version.

```text
Usage: kind-aws version
```
