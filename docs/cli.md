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
| [`pod-identity`](#pod-identity) | Create, delete and list Pod Identity associations on a running cluster |
| [`pod-identity create`](#pod-identity-create) | Associate a service account with a role (aws eks create-pod-identity-association) |
| [`pod-identity delete`](#pod-identity-delete) | Delete an association (aws eks delete-pod-identity-association) |
| [`pod-identity list`](#pod-identity-list) | List the associations (aws eks list-pod-identity-associations) |
| [`s3`](#s3) | Work with the S3 stand-in (sync, env) |
| [`s3 env`](#s3-env) | Print variables that point AWS tools at the S3 stand-in |
| [`s3 sync`](#s3-sync) | Upload a local directory into an S3 stand-in bucket |
| [`services`](#services) | Install the data services (RDS, ElastiCache, MSK, S3) into any cluster |
| [`services install`](#services-install) | Install or update the data services as an instance in a namespace |
| [`services status`](#services-status) | Show a services instance's stand-ins and the names CoreDNS rewrites for it |
| [`services uninstall`](#services-uninstall) | Remove a services instance, its data and its CoreDNS section |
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
    loaded into the nodes. Defaults to ghcr.io/kindstack-io/kind-aws:<version>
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
    loaded into the nodes. Defaults to ghcr.io/kindstack-io/kind-aws:<version>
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

## pod-identity

Create, delete and list Pod Identity associations on a running cluster.

```text
Usage: kind-aws pod-identity <subcommand> [options]

  EKS Pod Identity associations made at run time, as aws eks
  create-pod-identity-association, delete-pod-identity-association and
  list-pod-identity-associations make them on EKS. kind-aws.yml's
  podIdentity: associations are applied by install; these sit beside them
  and are treated the same way by the webhook, the agent, the S3 stand-in
  and RDS IAM database authentication. Install keeps them.

  An association names a namespace and service account of the cluster
  itself. A pod synced from a vcluster runs as the vcluster's host-side
  service account when the vcluster syncs service accounts to the host
  (sync.toHost.serviceAccounts.enabled), so its association names that one.
```

## pod-identity create

Associate a service account with a role (aws eks create-pod-identity-association).

```text
Usage: kind-aws pod-identity create [options]

  Create a Pod Identity association: pods created from now on running as the
  service account get the role's credentials, allowed what the grants say.
  It returns once the webhook and the agent (and the S3 stand-in and RDS IAM
  instances, when it grants them anything) have rolled to it. It prints the
  association's id, a-..., as EKS does; a service account that already has
  an association is refused.

    kind-aws pod-identity create -cluster dev -namespace app \
      -service-account data-sync -role-arn arn:aws:iam::000000000000:role/data-sync \
      -s3-read my-bucket

  or, with one entry in kind-aws.yml's podIdentity: shape:

    kind-aws pod-identity create -cluster dev -f association.yml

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

  -cluster=<name>
    The kind-aws cluster, reached through kind-aws's own kubeconfig as the
    other commands reach it. Without -cluster or -context, the cluster
    kind-aws.yml (-c) names.

  -context=<name>
    A kube context naming the cluster instead, in the kubeconfig -kubeconfig
    names (default: KUBECONFIG's files, else ~/.kube/config), which is only
    read. Your current context is never used or changed.

  -json
    Print the result as JSON, shaped as the EKS API's.

  -n, -namespace=<name>, -service-account=<name>, -role-arn=<arn>
    The service account and the role. Required unless -f is given.

  -s3-read=<bucket>, -s3-write=<bucket>
    S3 stand-in buckets the role may read, or read and write. Repeatable.

  -rds-connect=<arn>
    An rds-db:connect resource the role is granted,
    arn:aws:rds-db:<region>:<account>:dbuser:<resource-id>/<db-user>.
    Repeatable.

  -f, -file=<path>
    A YAML file with one association, as kind-aws.yml's podIdentity:
    entries are written (namespace, serviceAccount, roleArn, s3, rds).
```

## pod-identity delete

Delete an association (aws eks delete-pod-identity-association).

```text
Usage: kind-aws pod-identity delete [options] -association-id=<id>

  Delete an association that pod-identity create made. Running pods keep
  the credentials they hold until they expire, as on EKS; new requests for
  credentials are refused. One kind-aws.yml declares is refused: remove it
  there and run kind-aws install. An unknown id is an error.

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

  -cluster=<name>
    The kind-aws cluster, reached through kind-aws's own kubeconfig as the
    other commands reach it. Without -cluster or -context, the cluster
    kind-aws.yml (-c) names.

  -context=<name>
    A kube context naming the cluster instead, in the kubeconfig -kubeconfig
    names (default: KUBECONFIG's files, else ~/.kube/config), which is only
    read. Your current context is never used or changed.

  -json
    Print the result as JSON, shaped as the EKS API's.

  -association-id=<id>
    The association, a-..., as create and list print it. Required.
```

## pod-identity list

List the associations (aws eks list-pod-identity-associations).

```text
Usage: kind-aws pod-identity list [options]

  List the cluster's associations, kind-aws.yml's and pod-identity create's,
  optionally only those of a namespace or service account.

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

  -cluster=<name>
    The kind-aws cluster, reached through kind-aws's own kubeconfig as the
    other commands reach it. Without -cluster or -context, the cluster
    kind-aws.yml (-c) names.

  -context=<name>
    A kube context naming the cluster instead, in the kubeconfig -kubeconfig
    names (default: KUBECONFIG's files, else ~/.kube/config), which is only
    read. Your current context is never used or changed.

  -json
    Print the result as JSON, shaped as the EKS API's.

  -n, -namespace=<name>, -service-account=<name>
    Only the associations of this namespace, or service account.
```

## s3

Work with the S3 stand-in (sync, env).

```text
Usage: kind-aws s3 <subcommand> [options] [args]

  The S3 stand-in, with its admin keys: a kind-aws cluster's, reached on
  this machine through the load balancer controller, or with -context and
  -namespace a services instance's, reached through a port forward.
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

  A services instance is not published on this machine: the lines are for a
  port forward, and the kubectl command that opens it is printed on stderr.
  Keep it running for as long as you use them:

    eval "$(kind-aws s3 env -context <ctx> -namespace <ns>)"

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

  -context=<name>
    Work on a services instance (kind-aws services install) in the cluster
    of this kube context, in the kubeconfig -kubeconfig names (default:
    KUBECONFIG's files, else ~/.kube/config), which is only read. Needs
    -namespace, and takes no kind-aws.yml.

  -n, -namespace=<name>
    The instance's namespace. Needs -context.

  -local-port=<port>
    The local port the instance's port forward listens on. Defaults to the
    stand-in's own port (s3.port).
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

  For a services instance, name it; the upload goes through a port forward
  opened for it:

    kind-aws s3 sync -context <ctx> -namespace <ns> ./data s3://<bucket>/data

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

  -context=<name>
    Work on a services instance (kind-aws services install) in the cluster
    of this kube context, in the kubeconfig -kubeconfig names (default:
    KUBECONFIG's files, else ~/.kube/config), which is only read. Needs
    -namespace, and takes no kind-aws.yml.

  -n, -namespace=<name>
    The instance's namespace. Needs -context.

  -workers=<n>
    Uploads at once. Default 16.
```

## services

Install the data services (RDS, ElastiCache, MSK, S3) into any cluster.

```text
Usage: kind-aws services <subcommand> [options]

  The services layer: the RDS, ElastiCache, MSK and S3 stand-ins alone,
  installed into any cluster (a plain kind cluster, k3s, a namespace of a
  shared dev EKS cluster) as an instance in a namespace. The first three
  answer at the endpoint names kind-aws.yml declares; S3 is reached at an
  endpoint URL of the instance's own, which services status prints. Its stand-ins, Secrets, Services and state live there,
  and it owns its own section of the CoreDNS block, so instances in other
  namespaces of the same cluster never clobber each other. Nodes, registry
  mirrors, load balancers and Pod Identity are never touched.

  The kube context is always named: the services commands never fall back
  to your current context, and never change it. A kind-aws cluster's own
  services are kind-aws install's, in its kind-aws namespace.
```

## services install

Install or update the data services as an instance in a namespace.

```text
Usage: kind-aws services install -context <ctx> -namespace <ns> [options]

  Install kind-aws.yml's rds, elasticache, msk and s3 sections into the
  namespace as one instance, and wait for them to be ready: each stand-in
  runs there, and CoreDNS answers each endpoint name the file declares with
  it, in the instance's own section of the managed block. Only those names
  are rewritten. A name another instance already rewrites is refused. A
  stand-in that is not ready within 5 minutes fails the install, which names
  each of its pods that is not and why: a container's reason and the end of
  its log once it has crashed, a Pending pod's latest warning, a refused
  create.

  S3 is not rewritten: a pod is pointed at it with AWS_ENDPOINT_URL_S3
  (services status prints the URL) and path-style addressing. Without Pod
  Identity, each podIdentity entry gets static keys in the kind-aws-iam
  Secret (<namespace>.<serviceAccount>.AWS_ACCESS_KEY_ID and
  .AWS_SECRET_ACCESS_KEY), with the entry's s3 and rds grants. The buckets
  are created through a port forward.

  TLS (ElastiCache transit encryption, MSK's TLS listeners, the RDS IAM
  proxy, RDS for PostgreSQL) comes from a CA of the instance's own, a
  namespaced cert-manager Issuer. The cluster's
  cert-manager is used when it has one; otherwise kind-aws installs its
  own, which needs cluster-wide rights. docs/rbac.yaml is the role an
  install needs otherwise.

  Run it again at any time to update the instance. From this machine, reach
  a stand-in through the API server: services status prints the
  port-forwards.

  On k3s, which applies its CoreDNS manifest again whenever the server
  starts, the section is instead a key of its own in the coredns-custom
  ConfigMap (kind-aws-<namespace>.override), which k3s imports and keeps.
  When CoreDNS is EKS's managed add-on, -eks-cluster keeps the section in
  the add-on's own configuration values, where an add-on update keeps it.
  Without it, install warns: an add-on update can
  overwrite the Corefile.

Options:

  -f, -c, -config=<path>
    The kind-aws.yml whose rds, elasticache, msk and s3 sections to
    install, and whose podIdentity entries get static keys (below).
    Defaults to ./kind-aws.yml. Its other sections must parse but are
    ignored.

  -context=<name>
    The kube context of the cluster. Required.

  -n, -namespace=<name>
    The instance's namespace. Required. install creates it when missing.

  -kubeconfig=<path>
    The kubeconfig holding the context. Defaults to KUBECONFIG's files, else
    ~/.kube/config, as kubectl reads them. It is only read.

  -image-registry=<host[/path]>
    Pull the stand-ins' Docker Hub images through this registry instead:
    mysql:8.4 becomes <host[/path]>/library/mysql:8.4. For nodes that pull
    only through a mirror, such as an ECR pull-through cache.

  -storage-class=<name>
    The stand-ins' volumes' StorageClass. Defaults to the cluster's
    default class.

  -node-selector=<key=value>
    Run the stand-ins only on nodes with this label. Repeatable.

  -toleration=<key[=value]:Effect>
    Let the stand-ins run on nodes with this taint (key:Effect for any
    value, key alone for any effect, * for every taint). Repeatable.

  -eks-cluster=<name>
    The EKS cluster this is, when its CoreDNS is EKS's managed add-on: the
    instance's section is then kept in the add-on's configuration values
    (its corefile key, beside any values already set) instead of the
    coredns ConfigMap, so an add-on update keeps it, OVERWRITE included.
    Needs AWS credentials (the SDK's usual chain: AWS_PROFILE, ~/.aws, ...)
    allowed eks:DescribeAddon, eks:UpdateAddon and eks:DescribeUpdate.

  -eks-region=<region>
    The EKS cluster's region. Defaults to the AWS configuration's.
```

## services status

Show a services instance's stand-ins and the names CoreDNS rewrites for it.

```text
Usage: kind-aws services status -context <ctx> -namespace <ns> [options]

  Show the instance in the namespace: each stand-in and its readiness, the
  endpoint names its CoreDNS section rewrites, the S3 stand-in's endpoint
  and buckets, and the port-forwards that
  reach each stand-in from this machine through the API server. Works on a
  kind-aws cluster's own instance too (-namespace kind-aws).

  Exits 5 when a stand-in is not ready, or when a name the instance
  installed is missing from its CoreDNS section (as after an EKS add-on
  update overwrote the Corefile).

Options:

  -context=<name>
    The kube context of the cluster. Required.

  -n, -namespace=<name>
    The instance's namespace. Required. install creates it when missing.

  -kubeconfig=<path>
    The kubeconfig holding the context. Defaults to KUBECONFIG's files, else
    ~/.kube/config, as kubectl reads them. It is only read.

  -json
    Print the result as JSON on stdout. A failure is printed there too, as
    {"error": {"kind", "message", "exitCode"}}; the exit code is the same.
```

## services uninstall

Remove a services instance, its data and its CoreDNS section.

```text
Usage: kind-aws services uninstall -context <ctx> -namespace <ns> [options]

  Remove the instance in the namespace: its CoreDNS section first, so its
  names stop resolving, then its stand-ins, their Secrets, Services,
  certificates and volumes (their data goes with them), its CA and its
  state. The namespace goes too when install created it. Other instances,
  their sections, and anything else in the namespace are left alone.

Options:

  -context=<name>
    The kube context of the cluster. Required.

  -n, -namespace=<name>
    The instance's namespace. Required. install creates it when missing.

  -kubeconfig=<path>
    The kubeconfig holding the context. Defaults to KUBECONFIG's files, else
    ~/.kube/config, as kubectl reads them. It is only read.

  -eks-cluster=<name>
    The EKS cluster this is, when its CoreDNS is EKS's managed add-on: the
    instance's section is then kept in the add-on's configuration values
    (its corefile key, beside any values already set) instead of the
    coredns ConfigMap, so an add-on update keeps it, OVERWRITE included.
    Needs AWS credentials (the SDK's usual chain: AWS_PROFILE, ~/.aws, ...)
    allowed eks:DescribeAddon, eks:UpdateAddon and eks:DescribeUpdate.

  -eks-region=<region>
    The EKS cluster's region. Defaults to the AWS configuration's.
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

  Exits 5 when a port does not reach the cluster. create and install make
  the same check and warn; run this after adding Services of your own.

Options:

  -json
    Print the result as JSON on stdout. A failure is printed there too, as
    {"error": {"kind", "message", "exitCode"}}; the exit code is the same.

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
Usage: kind-aws version [options]

  Print the version.

Options:

  -json
    Print the result as JSON on stdout. A failure is printed there too, as
    {"error": {"kind", "message", "exitCode"}}; the exit code is the same.
```
