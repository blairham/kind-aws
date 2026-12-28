# The ElastiCache stand-in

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
labeled `kind-aws.blairham.github.io/trust-ca: "true"` needs not even that (see [the ACM stand-in](stand-ins.md#the-acm-stand-in)).

## Cluster mode enabled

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

## IAM authentication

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

## Not emulated

Not emulated for ElastiCache: resharding an installed cluster, IAM users with cluster mode enabled, `clusterMode: compatible`, password-authenticated RBAC
users, `TransitEncryptionMode: preferred`, Multi-AZ failover, backups, and TLS on Redis OSS 4.0.10 and 5.0.6 (their
images cannot serve it, so kind-aws refuses the pair).
