# Pod Identity and STS

A pod running as a service account that a `podIdentity:` entry of [kind-aws.yml](config.md) names gets
EKS's environment and token from the webhook, and its role's credentials from the agent at `169.254.170.23`, as on EKS.
This page covers changing associations on a running cluster, the credentials the agent issues, and the STS stand-in
that answers for them. A services instance has no Pod Identity; see [Services in any cluster](services.md).

## Pod Identity associations at run time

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

## Per-pod credentials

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

## The STS stand-in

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
