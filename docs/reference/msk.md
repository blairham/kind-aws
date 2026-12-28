# The MSK stand-in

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

## IAM access control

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

## Mutual TLS with AWS Private CA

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

## ACLs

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

## MSK Serverless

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

## Not emulated

Not emulated for MSK Serverless: its quotas (partitions, throughput, connections) and its restrictions on topic
configuration.

Not emulated for MSK: public access ports (9194, 9196, 9198) and IPv6 ports, Express brokers, ZooKeeper mode, tiered
storage, and the connection to a closed port: AWS's security groups decide that; here the broker name's Service has no
such port, so the client gets no answer.
