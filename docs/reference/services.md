# Services in any cluster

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
- [docs/rbac.yaml](../rbac.yaml) is the least a services install needs: a Role in the instance's namespace, plus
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
  RDS tokens, and the instance's [STS stand-in](pod-identity.md#the-sts-stand-in) answers `GetCallerIdentity` for it as an IAM user.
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
