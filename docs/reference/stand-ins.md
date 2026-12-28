# The stand-ins

What each AWS service an EKS workload depends on becomes on a kind-aws cluster. The data services have pages of their
own: [RDS](rds.md), [ElastiCache](elasticache.md) and [MSK](msk.md); Pod Identity and STS are in
[Pod Identity](pod-identity.md). Every option named here is a key of [kind-aws.yml](config.md).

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

## The ALB stand-in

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

## The ACM stand-in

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

## Not emulated

ECR authentication and image digests (`kind-aws push` re-serializes the manifest, so pin tags, not digests), IAM
policy beyond each stand-in's grants (S3 read and write, `rds-db:connect`, `elasticache:Connect`, MSK's
`kafka-cluster` statements), security groups and IRSA. Each data service's page lists what it leaves out.
