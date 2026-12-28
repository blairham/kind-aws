# kind-aws.yml

The file that describes a cluster. Commands read `./kind-aws.yml` unless `-c` names another (and `kind-eks.yml` when
it is the only one there). It is decoded strictly: an unknown key is an error, and `create` exits 3 without doing
anything. `${VAR}` in a password expands from the environment when the file is read, so the secret stays out of it.

Every section is optional but `name`. This example sets most of them; the comments give the defaults. What each
section stands in for is in [The stand-ins](stand-ins.md), and the data services' own keys in [RDS](rds.md),
[ElastiCache](elasticache.md) and [MSK](msk.md).

```yaml
name: forever                  # kind cluster "forever", context kind-forever
region: us-east-1
nodeGroups:
  - name: default
    count: 3                   # optional (default 1)
    instanceType: m5.large     # optional: node.kubernetes.io/instance-type (default t3.medium)
    zones: [us-east-1a, us-east-1b]   # optional: nodes go round these, as topology.kubernetes.io/zone
                               # (default the region's a, b and c)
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
    iamDatabaseAuthenticationEnabled: true   # localiam fronts it and takes RDS IAM auth tokens
    resourceId: db-ABCDEFGHIJKLMNOPQRSTUVWXY1   # aws_db_instance.resource_id, as IAM names it
  - endpoint: reports.abc123.us-east-1.rds.amazonaws.com
    engine: postgres                    # RDS for PostgreSQL (default: mysql)
    version: "17"                       # a major RDS offers, 14 to 18 ("17.4" runs the pinned 17)
    dbName: reports                     # aws_db_instance.db_name (default: only the postgres database)
    masterUsername: postgres
    masterPassword: ${RDS_PG_PASSWORD}
    parameters:                         # the DB parameter group, as Postgres settings
      work_mem: 8MB
      rds.force_ssl: "0"                # RDS's own; on by default from 15
    iamDatabaseAuthenticationEnabled: true
    resourceId: db-ZYXWVUTSRQPONMLKJIHGFEDCB1
elasticache:                            # aws_elasticache_replication_group's names and AWS's rules
  - replicationGroupId: my-redis        # optional; must be the group the endpoint names
    primaryEndpoint: master.my-redis.abc123.use1.cache.amazonaws.com
    readerEndpoint: replica.my-redis.abc123.use1.cache.amazonaws.com   # optional
    engine: valkey                      # or redis
    engineVersion: "8.0"                # one ElastiCache offers for the engine
    port: 6379
    numCacheClusters: 2                 # the primary and one read replica (1 to 6)
    transitEncryptionEnabled: true      # TLS on the same port, as AWS does
    authToken: ${REDIS_AUTH_TOKEN}      # AWS allows it only with transit encryption; so does kind-aws
    parameters:                         # the cache parameter group
      maxmemory-policy: allkeys-lru
msk:                                    # aws_msk_cluster's names and MSK's rules
  - clusterName: orders
    kafkaVersion: "3.9.x.kraft"         # one MSK offers
    brokers:                            # the names AWS gave the brokers, b-1 first
      - b-1.orders.abc123.c2.kafka.us-east-1.amazonaws.com
      - b-2.orders.abc123.c2.kafka.us-east-1.amazonaws.com
    numberOfBrokerNodes: 2              # optional; must match brokers
    brokerNodeGroupInfo:
      clientSubnets: [subnet-a, subnet-b]   # optional; only the count (the AZs) matters
    encryptionInfo:
      encryptionInTransit:
        clientBroker: TLS               # TLS (default) | TLS_PLAINTEXT | PLAINTEXT
    clientAuthentication:               # omitted: unauthenticated, as in AWS
      unauthenticated: true             # 9094 (and 9092 when clientBroker allows plaintext)
      sasl:
        scram: true                     # 9096; needs TLS, as in AWS
    scramSecrets:                       # the SCRAM users (SCRAM-SHA-512)
      - username: app
        password: ${MSK_APP_PASSWORD}   # expanded from the environment at install
    configurationInfo:
      serverProperties: |               # the MSK configuration
        auto.create.topics.enable=true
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
    rds:                        # rds-db:connect, the resources as the role's IAM policy writes them
      connect: [arn:aws:rds-db:us-east-1:000000000000:dbuser:db-ABCDEFGHIJKLMNOPQRSTUVWXY1/data_sync]
```
