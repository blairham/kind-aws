# AGENTS.md — kind-aws

A local AWS. Today: a kind cluster shaped like EKS (node groups, Pod Identity, ECR, ALB, ACM, metrics-server), with
stand-ins for RDS, ElastiCache, MSK, S3 and STS; and the services layer, which installs the data services (RDS,
ElastiCache, MSK, S3) into any cluster as a namespaced instance (`kind-aws services`). README.md describes what each
stand-in does. The parent `AGENTS.md` (blairham) applies.

The repository is `blairham/kind-aws`, public, renamed from `blairham/kind-eks` (#28; GitHub redirects the old URLs).
It is governed by the `blairham/.github` baseline like the other public Go tools: `make sync REPO=kind-aws` there
renders its lint, pre-commit, Renovate, CodeQL and Scorecard config, and the hand-written workflows call that
baseline's reusable `go-ci.yml` and `go-release.yml`. Never hand-edit a synced file; change the baseline and re-sync.

## The name: `kind-aws`, with `kind-eks` as an alias

The binary is `kind-aws`; `kind-eks` is the pre-rename spelling and keeps working. `make install` (and `make build`)
lay down a `kind-eks` symlink beside it. The help names whichever was typed: `command.appNameFor` reads argv[0] and
keeps it when it is one of the two names, falling back to `command.Name` for anything else (`go run`, a test binary,
a user's own symlink); `RunAs` rewrites the help's command invocations to it (`TestHelpNamesTheAlias`). docs/cli.md
is always generated under `kind-aws`.

- **The command line is the `kind-aws` formula in blairham/homebrew-tap, with bottles** (`homebrew_bottles:`,
  built by blairham/goreleaser through release.yml's `goreleaser-ref`; never `brews:`). It came back ahead of the
  kind-compose target plugin's retirement: kind-compose 0.17 runs a kind-aws target itself, the plugin prints a
  deprecation notice and is published for two more releases, and until then `publish-plugin.yml` still publishes
  `kind-compose/provider/kind-aws`, which `kind-compose plugin exec kind-aws -- <command>` also runs. The
  transitional `kind-eks` formula stays gone.
  Release asset names follow `project_name` (`kind-aws_<Os>_<arch>.tar.gz`), which `publish-plugin.yml` matches.
- **Files and variables take the new name first and keep reading the old:** `kind-aws.yml`, else `kind-eks.yml`
  (`config.DefaultPath`); `KIND_AWS_<x>`, else `KIND_EKS_<x>` (`command.getenv`).
- **In-cluster identities moved and are not migrated:** namespace, labels and annotations, field manager, CoreDNS
  block markers, `hosts.toml` marker, ClusterIssuer `kind-aws-ca`, load balancer classes, the controller and proxy
  containers and the state directory are all `kind-aws`. A cluster created by kind-eks is recreated, not upgraded:
  `install` refuses one that has the `kind-eks` namespace (`stack.RefuseLegacy`), and `delete` also removes
  kind-eks's controller and proxy containers.

## Quick reference

| make | does |
| --- | --- |
| `build` | `build/kind-aws` |
| `image` | `kind-aws:<version>` and `kind-aws:dev`, the image the webhook, agent, load balancer controller and proxies run from |
| `e2e` | the `e2e` package against real kind clusters (needs docker, `make build image`); CI runs it, so leave it to CI |
| `docs` | regenerate `docs/cli.md` from the commands' help (`TestCLIReferenceIsCurrent` fails while it is stale) |
| `test`, `vet`, `fmt`, `tidy` | as everywhere |

## Layout

- `command/` — the CLI (hashicorp/cli + go-flags, Nomad style, as kind-compose). Hidden commands `webhook`, `agent`,
  `lb-controller`, `proxy` and `alb` are the processes the image runs.
- `command/provider.go` — kind-compose's target provider contract (`kindcompose.target.v1`, from
  kind-compose's `pkg/plugin`), served by the same binary when go-plugin's cookie is in its environment
  (`cmd/kind-aws`); published by `publish-plugin.yml` as `kind-compose/provider/kind-aws`. `Ensure`
  creates and installs from `clusterFile` (the file without its data services, so the cluster's own
  instance stays empty) and mounts the home directory only when the file asks (`mountHome:`,
  `createMounts` → `config.File.HostMounts`, never set by the CLI): off by default, since it exposes
  every file under it to the nodes. It never re-installs a cluster that has no `kind-aws-owner` record: one `kind-aws create` made
  would lose its own instance. `Install`/`Uninstall` are the services layer in the project's
  namespace. On a kind-aws cluster `Install` also makes the file's `podIdentity:` entries runtime
  associations (`podIdentityFor`), each with its own `S3Endpoint` (the one the entry names, another project's
  instance it is granted buckets in (#124), else the instance's, which the webhook gives
  its pods in place of the cluster's), and installs the instance with the cluster's session key
  (`Instance.SessionKey`), so its SeaweedFS and localiam accept sessions beside the static keys; a project with
  S3 on a cluster with no key yet makes it (`stack.EnsureSessionKey`, under the associations' lease), since the
  key otherwise comes only with the first association and its S3 would never verify sessions (#124). The
  associations it made are the `kind-aws-project` ConfigMap's `associations` (`stack.ReplaceRuntime`).
  An upgrade re-installs from the cluster's saved file (`installedOr`), never the joining project's.
  The kind handle's `registry_push` (`registryPush`, kind-compose#121) maps each `ecr.registries` name to
  `RegistryHost()`, only with `ecr:`, so kind-compose pushes a `registry:` that keeps the ECR name to the
  stand-in; the nodes' `hosts.toml` already resolve that name there.
  Ownership (`command/provider_owner.go`) is decided from the `kind-aws-owner` record, never the handle:
  a cluster with one (Ensure created it, or `takeOwnership:` took it over from `kind-aws create`, #127,
  after `clusterSectionsDiffer` finds the file's cluster sections match the installed ones) hands every
  project an OWNED handle, so each one's `down -v` calls `Delete`; `Delete` removes the project's user
  key and reads who is left (`otherUsers`) from the same conflict-retried update (`leaveCluster`), so the
  last one out deletes it and anyone earlier succeeds and leaves it running. The creator is a user by its
  user key only. `Uninstall` does not touch the record. No record, or an adopting file: never deleted.
  An upgrade re-installs the saved file whole (`installedOr`), so a taken-over cluster keeps its own
  instance's data services. `up` on an existing cluster warns naming each cluster section of the file that
  differs from the installed config, and whose config it runs (`warnClusterDrift`, #128): those are never applied. A file with `context:` is services-only (`config.File.Adopted`),
  and `config.Load` refuses it.
- `provider/` — kind-aws as a [cluster-providers](https://github.com/blairham/cluster-providers) provider (`Driver`,
  name `kind-aws`): Ensure is create from `Options.Config` under the ref's name, through `internal/lifecycle`; Grant
  is a runtime Pod Identity association (`stack.ChangeAssociations`, the same path as `pod-identity create`);
  capabilities come from the cluster's installed file (`capabilities`). Its sessions offer `cluster.NodeAccess` (the kind node containers, on
  docker's `kind` network), so kind-compose loads images and runs its port proxy as on its own kind clusters. It keeps that module's library rules:
  ownership is a record under `Settings.StateDir` written before create, nothing is written to the process's
  streams (`cluster.NewQuiet`, `io.Discard`), the user's kubeconfig is never touched (`Cluster.DeleteOwn`), and
  `${VAR}` in its file expands from `Settings.Env` (`config.LoadWithEnv`). Its departures are the kind
  provider's: the kind library and docker use the process environment, and create cannot be interrupted. An owned
  cluster with no installed file (an interrupted Ensure) is installed by the next Ensure. Unit tests use a fake
  `backend`; `TestConformance` runs cluster-providers' suite on a real cluster in `e2e.yml`.
- `internal/lifecycle` — what create, install and delete do beside kind (the image, the load balancer controller,
  the add-ons, the registry mirrors, the containers delete clears), shared by the CLI, kind-compose's target provider
  and `provider/`. It writes only to the writer it is given and never touches the user's kubeconfig.
- `addons/` — **a Go module of its own** (`github.com/blairham/kind-aws/addons`): the add-ons and data services,
  meant to install on any cluster. It must never depend on the root module, the kind library, docker or the AWS
  SDK; anything kind-specific (the load balancer controller, the nodes' registry mirrors, image loading) stays in
  the root, and the AWS side of the EKS CoreDNS store (`internal/eksaddon`) is injected. The root requires it
  at a tagged release (`addons/vX.Y.Z`, its own release-please package); `go.work` uses `./addons` for development,
  so a change to both is made in one pull request and the root's requirement is bumped after the module is released.
  `publish-plugin.yml` skips the module's releases. `addons/config` is the bundle's options and its API;
  `stack` (the install, the services layer and the associations), `podidentity`, `kube` and `alb` are public
  only because kind-aws's CLI and image use them, and may change in any release. Make and CI run both modules
  (`MODULES`); `go test ./...` at the root reaches only the first. The module's root package is the bundle's
  entry point, cluster-providers add-ons (`addon.Addon`) on a `cluster.Session`. `addons.Cluster` is the cluster
  add-ons, taking a whole file from `config.Parse` and the image the nodes pull (a provider loads its own). It
  refuses with `UnsupportedError` a section the session's `Capabilities` cannot carry (ECR without `Registry`, ALB
  without a provided load balancer, a node group the cluster lacks), and uninstalls (`stack.Uninstall`) only what
  it made: GPU capacity only where kind-aws's field manager owns the field, cert-manager and metrics-server only
  when they are its own, and nothing while another services instance remains. `addons.Services` is the services
  layer, taking a file from `config.ParseServices` (bytes and a getenv, never a path or the process's
  environment). It does what the target provider's `Install`/`Uninstall` do for kind-compose: on a cluster
  with kind-aws's Pod Identity the file's `podIdentity:` entries become runtime associations recorded in the
  `kind-aws-project` ConfigMap (`addons/podidentity.go`), named for the host copy of each ServiceAccount when the
  session is layered (its `Names()`, in place of kind-compose's `pkg/vcluster`), and their ServiceAccounts are made;
  `Outputs` (`addon.Outputter`, `addons/outputs.go`) are the target provider's outputs and provided services,
  pinned equal by `TestServicesAddonOutputsMatchTheTargetProvider`. It keeps that module's library rules, and marks what it makes `managed-by=kind-aws` like the CLI,
  so the two see one instance; the grid proves both on one cluster (`bundleBesideTheCLI`), and the cluster add-on
  on plain kind (`TestClusterAddonOnPlainKind`) and on k3s made by cluster-providers' `k3s` provider
  (`TestClusterAddonOnK3s`).
- `internal/cluster` — kind cluster creation (node groups → workers with labels and kubeadm taints, and EKS's
  region, zone and instance-type labels: `topologyLabels`) and image loading. The zone and instance-type defaults are
  computed (`File.GroupZones`, `NodeGroup.Type`), never written into the file, so an installed config does not look
  changed to a newer kind-aws.
- `addons/stack` — every add-on's objects, applied with server-side apply (field manager `kind-aws`). Every data
  service's endpoint names (RDS, ElastiCache, MSK's brokers, ...) reach CoreDNS through `dataEndpoints` →
  `corednsRewrite`, one managed block; add a new data service there rather than writing a second block.
- **The services layer** (`addons/stack/instance.go`, `services.go`; `command/services.go`): the data services take
  an `Instance` (namespace, issuer, image registry, storage class, scheduling), never the `Namespace` constant. A
  kind-aws cluster's install is `DefaultInstance()` (namespace `kind-aws`, the `kind-aws-ca` ClusterIssuer) and must
  stay byte-identical (`TestDefaultInstanceIsUnchanged`: a changed volume claim template fails every existing
  cluster's next install). `services install` makes other instances, each with a namespaced CA Issuer and a
  `kind-aws-services` state ConfigMap; uninstall deletes by the `app.kubernetes.io/component` labels
  (`serviceComponents`, and `ca`), so a new data service's objects carry its component label. The block has one section
  per instance (`# kind-aws: instance <namespace>`); rules before any section header are a pre-section block and
  belong to the default instance (`TestCorefileLegacyBlockMigrates`). A name may belong to one section only
  (`refuseShared`). On k3s (detected in `customImportDir`: CoreDNS mounts the whole `coredns-custom` ConfigMap and the
  `.:53` block imports its `*.override` files), which re-applies its CoreDNS manifest on every server start, each
  section is a key of its own there, `kind-aws-<namespace>.override` (`addons/stack/corednscustom.go`), and the
  Corefile is never written. With `-eks-cluster` (#43) the Corefile lives in EKS's managed CoreDNS add-on's
  `configurationValues.corefile` instead (`stack.CorefileStore`, `Instance.Corefile`; `internal/eksaddon` is the
  AWS side, `corefilestore.go` the neutral one): read, given the section, written back with every other value and
  `PRESERVE`, waited for; `kube-system/kind-aws-corefile-store` records that kind-aws added the key, so the last
  instance out removes it. Names in the shared code (Instance, endpoints, sections, CA, state) stay cloud-neutral
  for a later kind-gcp or kind-azure; AWS-specific things are named as AWS. A wait that fails says why
  (`waitServices` → `kube.Client.NotReady`, #80): each of kind-aws's pods in the namespace that is not ready,
  by a container's waiting reason (with its last exit and the end of its previous log), else its latest
  warning, else its phase, and each controller's `FailedCreate` since the wait began. It explains the error
  and never replaces it.
- `addons/stack/instances3.go` — S3 in a services instance. `seaweedObjects` (s3.go) is shared; what differs is who
  SeaweedFS knows: a kind-aws cluster's verifies sessions (`-s3.iam.config`, no association in its config), an
  instance's holds the `kind-aws-iam` Secret's static keys as identities scoped to the granted buckets
  (`s3Actions`), so a changed grant rolls it. Pods are given the explicit endpoint; the real S3 names are never
  rewritten (pods do not trust the instance's CA). Its buckets are made at install by SeaweedFS's own `weed shell` in its pod
  (`createBuckets`, through `kube.Client.Exec`), which then lists them: the shell's exit status does not say
  whether a bucket was made. `s3 sync` goes through `kube.Client.Forward`. An S3 grant without an `s3:` section is accepted by `LoadServices`: kind-compose-provider's
  files carry grants for the host cluster's S3.
- `addons/config/elasticache.go` — the ElastiCache stand-in's config: `aws_elasticache_replication_group`'s
  arguments in camelCase (README maps each one, for a future `kind-aws import` from `terraform show -json`), AWS's
  rules (cited in the code), and `cacheVersions`, the engine versions ElastiCache offers, each with its pinned image.
  A version AWS adds goes there with the image that stands in for it.
- `addons/stack/elasticachecluster.go` (config: `addons/config/elasticachecluster.go`) — cluster mode enabled
  (#25): a StatefulSet of every node (`Parallel`, each shard's nodes in turn), a headless `-nodes` Service
  (`publishNotReadyAddresses`) whose pod records the AWS node names (`<group>-0001-001.<domain>`) are rewritten to,
  and the configuration endpoint's Service over all of them. `elasticache-cluster.sh` (embedded) is each node's
  entrypoint and probe: it announces the node's AWS name, the first node forms the cluster once every node answers,
  and a restarted node (always empty: no nodes.conf survives) rejoins its shard, taking over through a surviving
  replica when it was the primary and forgetting the node it replaces (by name, or failed: a failed node's name is no
  longer shown). Hostnames in cluster replies with TLS, addresses without, as AWS. The shape is recorded on the
  StatefulSet and never changed in place.
- `addons/config/msk.go` — the MSK stand-in's config, the same way: `aws_msk_cluster`'s arguments in camelCase,
  MSK's rules, and `kafkaVersions`, the KafkaVersion values MSK accepts, each with its pinned `apache/kafka` image (or
  its end-of-support date). Broker names are given, never derived: AWS picks their cluster id and cell.
  `addons/stack/msk.go` runs a StatefulSet per cluster (KRaft, a pod per broker advertising its AWS name, a Service
  per broker name) and `msk-start.sh`, the brokers' entrypoint (embedded). Racks and growth
  (`addons/config/mskresize.go`, #38): `broker.rack` is the region's zone IDs round the zones (`MSK_RACKS`, picked
  by ordinal in `msk-start.sh`); an installed cluster grows by whole zones, and `installedMSK` reads its broker,
  voter and zone counts back from the StatefulSet (`MSK_VOTERS`, `MSK_RACKS`) for `MSK.Grow` to pin, since the KRaft
  quorum is fixed at format time. ACLs (`mskacl.go`, #38): `StandardAuthorizer` with MSK's
  `allow.everyone.if.no.acl.found=true`; the internal and controller listeners are SASL_PLAINTEXT/PLAIN as super user
  `kind-aws-broker`, and the IAM loopback listener's only user is super user `kind-aws-iam`, which localiam's proxy logs
  in as (`-kafka-backend-user`, localiam#89), because PLAINTEXT would make them `User:ANONYMOUS` like unauthenticated
  clients. Passwords are in the cluster's Secret (kept across installs), filled into the properties by `msk-start.sh`,
  which also writes `$MSK_ADMIN_CONFIG`. A StatefulSet without `MSK_ADMIN_CONFIG` predates this, and install deletes
  all its pods at once (`restartMSK`): a rolling restart would split the quorum between protocols. MSK Serverless
  (`addons/config/mskserverless.go`, `addons/stack/mskserverless.go`, #37): `mskServerless:` entries stand in
  as provisioned clusters (`MSKServerless.AsMSK`: three IAM-only brokers named `b-<n>.` under the bootstrap's
  domain, Kafka 3.9), and **everything that runs, routes, grants or reports MSK reads `File.AllMSK()`, never
  `File.MSK`** (only validation and the provisioned-only features do); the file itself keeps the two lists apart, so a
  saved config never holds a Serverless cluster twice. What a Serverless cluster adds is its bootstrap name
  (`MSK.ServerlessBootstrap`): a Service over every broker's 9098, a CoreDNS name, a certificate name and one of
  localiam's `-kafka-host` names (`mskHosts`). IAM access control (`mskiam.go`, config
  `addons/config/mskiam.go`, #35), only for a cluster with `sasl.iam`: each broker pod gets localiam's server and
  Kafka proxy on 9098 (TLS, the cluster's certificate), in front of a `CLIENT_IAM` SASL_PLAINTEXT listener on loopback
  19098 that advertises the broker's AWS name on 9098, so metadata needs no rewriting. One proxy spec serves every
  broker: `-kafka-host` lists them all and localiam checks each token against the name the client dialed (its TLS
  SNI, localiam#87). Grants are `podIdentity[].msk.statements`, IAM's Allow statements (actions with `*`/`?`,
  kafka ARNs), translated by `MSKPermissions` into localiam's `msk:` policy. Applied in `applyAssociations`, so a
  grant change rewrites only its Secrets; its localiam is one of `localiamHolders`. Mutual TLS (`mskmtls.go`, config
  `addons/config/mskmtls.go`, #36): each `clientAuthentication.tls` ARN is a cert-manager CA of its own with an
  issuer named `acm-pca-<id>` (a ClusterIssuer, or an Issuer in a services instance), made once per file
  (`PrivateCAs`); install waits for its Secret and copies the CAs' public certificates into
  `msk-<cluster>-client-cas`, which 9094 (`listener.name.client_secure.*`, a PEM truststore) trusts alone, with
  `ssl.client.auth=required`, or `requested` beside unauthenticated access. Other listeners keep `none`.
- `addons/stack/rdsiam.go` (config: `addons/config/rdsiam.go`) — RDS IAM database authentication, only for an
  instance with `iamDatabaseAuthenticationEnabled`: localiam's proxy takes the port (mysqld on loopback 3307), a
  localiam server beside it on loopback is preloaded with the principals (`<instance>-localiam` Secret) and one spec per
  association (`<instance>-localiam-specs`, mounted whole: an items list would change the pod template per
  association), re-read live. IAM users are MySQL `auth_socket` accounts the proxy (uid 999, mysqld's socket
  directory shared, `--plugin-load-add=auth_socket.so`) logs in as once a token verifies; localiam rewrites RDS's
  `CREATE USER ... IDENTIFIED WITH AWSAuthenticationPlugin AS 'RDS'` into one and relays password logins, holding no
  password (#53). mysqld serves TLS on the socket from a certificate `localiam gen-certs` makes at pod start
  (`mysqld-certs`), and the proxy serves clients one from the instance's CA (#54). **localiam never issues credentials here**: on a kind-aws cluster pods sign with the Pod
  Identity agent's sessions and the principals are services without keys, on a services instance they are the static
  keys in its `kind-aws-iam` Secret. Grants are
  `podIdentity[].rds.connect`, rds-db:connect ARNs as IAM writes them, any number of db users per role and instance
  (localiam's `rds.dbUsers`). `LocalIAMImage` is pinned. **Postgres** (`addons/stack/rdspostgres.go`, config `addons/config/rdspostgres.go`: `postgresVersions`, a pinned image per RDS major) has RDS's own IAM model natively: `rds_iam` is a role made at init, Postgres listens on its socket only (an emptyDir shared with the proxy), and `pg_hba.conf` lets `+rds_iam` in there by `peer` for the proxy's OS user (`nobody`, gid `postgres`; `trust` on 14 and 15) and everyone else by `scram-sha-256` (#52). The proxy tells a token from a password by its shape; `rds.force_ssl` is its `-pg-force-ssl`. Without IAM authentication Postgres serves TLS itself (`withPostgresTLS`, #84): the same `rdsCertificate` from the instance's CA, mounted `0640` with the pod's `fsGroup` 999 so the key is root's with postgres's group (which Postgres accepts), and `rds.force_ssl` a `hostnossl ... reject` line in its own `pg_hba.conf`, after the pod's socket and loopback. So every Postgres instance needs the CA (`ServicesNeedCA`).
- `addons/stack/elasticacheiam.go` (config: `addons/config/elasticacheiam.go`) — ElastiCache IAM users (#26), only
  for a group with `iamUsers`: localiam's Redis proxy takes the group's port and TLS (`-redis-iam-users`), the server
  moves to loopback 6380 in plaintext (keeping its certificate for a replica's TLS link, which goes through the
  primary's proxy), and each IAM user is a `--user` with its access string and the proxy's password
  (`<group>-localiam-backend`, made once, kept). Each rule word is its own argument: the server reads one with a
  space as a single word, the user's name. Other logins (the default user's `authToken`, replication) pass through.
  Grants are `podIdentity[].elastiCache.connect`, replicationgroup and user ARNs; both must match, as in IAM
  (`ElastiCacheConnectUsers`, localiam's `elastiCacheUsers`). Applied in `applyAssociations`, as RDS is, so a grant
  change rewrites only its Secrets and restarts nothing; its localiam is one of `localiamHolders`.
- `addons/podidentity` — the webhook (EKS's env, projected token with audience `pods.eks.amazonaws.com`, plus
  `AWS_ENDPOINT_URL_S3` and `AWS_ENDPOINT_URL_STS`) and the agent (TokenReview → association → the pod's own
  credentials). **The agent answers pods on `169.254.170.23:2703`, not EKS's port 80** (`AgentPort`): a host port 80
  on the node (k3s's Traefik through ServiceLB, an ingress controller on kind) is a NAT rule over every local address,
  the agent's included, and took its requests. Port 80 still answers pods admitted before the move. **Per-pod credentials are stateless** (`session.go`): the session token is SeaweedFS's STS session
  JWT, signed with the cluster's session key (`Config.SessionKey`, kept in the `pod-identity` Secret), and the key
  and secret derive from its session id, so the verifiers (SeaweedFS's `-s3.iam.config`, localiam's
  `-session-key-file` in the STS stand-in and each IAM RDS instance) need no registration. Never change the
  derivation without both: it is pinned to a session SeaweedFS minted. localiam accepts a session only while it holds its
  association's service (`svc` claim), which is why every association is preloaded as a principal with a service and
  no key (`servicePrincipals`). **An association has no static keys** (#65): never add any to `Association`. A session's S3
  grants are its session policy (`spol`, `SessionPolicy`) under one `BasePolicy` that allows all of S3, so
  SeaweedFS's config holds no association; every session must carry an `spol`. **The webhook and the agent read
  the config from the `pod-identity` Secret through the API per request** (`SecretConfig`), never from a mount.
  **Trusting the CAs in a pod** (`trust.go`, #27): a pod labeled `kind-aws.blairham.github.io/trust-ca=true`, with
  an association or not, gets an init container (`kind-aws ca-bundle`, from the webhook's own image, `-trust-image`)
  that writes that image's public roots plus the CAs (`KIND_AWS_CA`: the `kind-aws-ca` Secret's certificate in
  `cert-manager` and in the pod's namespace, read per request under a ClusterRole limited to that name) to an
  emptyDir, mounted over `/etc/ssl/certs/ca-certificates.crt` and named by `SSL_CERT_FILE` and its kin.
- `addons/stack/sts.go` — the STS stand-in: localiam's `server -sts-listen` (`LocalIAMImage`), preloaded with the
  associations' services and the session key; a pod's session answers as `eks-<cluster>-<pod>-<uuid>`
  (`podidentity.SessionName`); applied in `podIdentity`, so installs and runtime association changes reach it; it re-reads its files
  (`-reload-interval`) and is never rolled by them. Plain HTTP at `http://sts.<namespace>.svc.cluster.local`, never
  a CoreDNS rewrite of the AWS names (pods do not trust kind-aws's CA). In a services instance with RDS IAM keys it
  runs in the instance's namespace with those keys as IAM users; its component label `sts` is one of
  `serviceComponents`.
- **Runtime associations** (`addons/stack/associations.go`, `command/podidentity.go`): `kind-aws pod-identity
  create|delete|list`, EKS-shaped. Their declarations live in the `pod-identity` Secret's config (`Runtime`), their
  ids in its `Associations` beside the declared ones. A change re-applies RDS, S3 and Pod Identity from the
  file install last applied (`kind-aws-config` Secret, written by every install) plus the runtime declarations, so
  every reader treats both kinds identically; install merges them the same way (`withRuntime`). Changes and installs
  hold the `pod-identity-associations` Lease (`withLease`: 15s, renewed while it works, released on a signal; run the
  change under the context it gives, which ends when the lease is lost). Ids (`a-` + 17) are kept while an
  association stays of the same kind.
  **A change restarts nothing** (#61): no pod template may depend on the associations
  (`TestAnAssociationChangeRestartsNothing`); only Secrets change. It waits for every localiam server to report
  holding its Secrets as written (`waitLocalIAM`: `GET /v1/config` on its loopback API through a port forward,
  after an annotation on the pod prompts the kubelet to sync its volumes). The webhook runs two replicas with a PDB,
  `maxUnavailable: 0` and a preStop drain, so an image roll never leaves it unanswered (#64). It **fails closed**: `failurePolicy: Fail`, and an error deciding on a pod refuses it (`TestAWebhookErrorRefusesThePod`, `TestPodIdentityWebhookFailsClosed`); never admit a pod unchanged for an error.
- `addons/alb` — the ALB stand-in's router: Ingresses of class alb → listener rules in the AWS Load Balancer
  Controller's order (`Build`), served per port; it owns its LoadBalancer Service (`kind-aws/alb`), whose ports follow the
  listeners, and writes the address into each served Ingress's status. On a kind-aws cluster that Service is in
  kind-aws's own class and the address is the host's; on another (`stack.Options.ClusterLoadBalancer`, set by
  `addons.Cluster`; the router's `-service-address`) it has no class, so the cluster's default load balancer
  publishes it, and the address is the one that load balancer gives it (`TestClusterAddonOnK3s` reaches a backend
  there through k3s's ServiceLB). HTTPS
  listeners (the ACM stand-in) serve cert-manager Certificates it makes in `kind-aws` for each Ingress's hosts, from
  the `kind-aws-ca` ClusterIssuer (`addons/stack/certmanager.go`, cert-manager's manifest embedded gzipped: the
  synced hook caps files at 500 KB). **Trusting the CA is only ever `kind-aws trust`**, never create/install: it
  changes the user's keychain. Tests reach it through `trustCommands` and never run it.
- `internal/lb` — the load balancer controller (Docker Engine API over the socket; no docker CLI in the image).
- `internal/s3sync` — admin access to the S3 stand-in (bucket creation, `s3 sync`).
- `internal/registry` — `kind-aws push`: `docker save` for the engine's platform, then go-containerregistry into the
  ECR stand-in. `internal/cluster/mirror.go` writes each node's `hosts.toml`.

## Conventions

- **Exit codes and `-json` are an interface** (`command/exit.go`, `command/report.go`): a failure goes through
  `Meta.result`, which takes its code from the error (`usageError`, `configError`, `notFoundError`,
  `unhealthyError`; anything else is 1), and a code never changes meaning (`TestExitCodesAreStable`): a new kind
  of failure gets a new code. A command that reaches a kind-aws cluster calls `requireCluster` first. A `-json`
  shape only ever gains fields; a command given `-json` sets `Meta.json`, so its failures are JSON on stdout too.
- **The services commands take an explicit `-context`** and build their client with `kube.ConfigForContext`: they
  never read the current context, never write a kubeconfig, and never call `ensureContext` (the cluster is not
  kind-aws's).
- **Never change the user's current context.** Every command that reaches a running cluster calls `Meta.ensureContext`
  (→ `Cluster.EnsureContext`), which merges `kind-<name>` into the user's kubeconfig (KUBECONFIG's, else
  `~/.kube/config`) with `exportContext`'s semantics: same-name entries replaced, everything else and the current
  context untouched (set only in a kubeconfig with no contexts at all), and no write or output when it is already
  right. A new command that reaches the cluster calls it too, before it builds a kube client: the same call refreshes
  kind-aws's own kubeconfig (`Cluster.Kubeconfig()`, the one its clients use) the same way, so a moved API server
  port is followed. `-no-merge-context` (a general option) opts out of the user's kubeconfig only;
  `delete` always removes the context.
- **Keys survive re-installs**: `sharedConfig` reads the `pod-identity` Secret first, and is built once per install
  so the S3 identities and the agent agree (two independent builds on a first install was a real bug).
- **cert-manager and metrics-server are the cluster's if it has its own** (`addons/stack/shared.go`): install applies
  kind-aws's copy only when the cluster serves no such API, or when the one it runs was applied by kind-aws's field
  manager (`kube.AppliedByKindAWS`), which it then upgrades; never over another (k3s ships
  `kube-system/metrics-server`, the name kind-aws's copy has). For metrics-server the Deployment decides before the
  API does: a new k3s server deploys its copy before the API is registered. Another cert-manager must keep ClusterIssuer Secrets
  in `cert-manager`, where kind-aws's CA and the pods that trust it look, or install refuses it.
- kind-aws's own pods do not tolerate node-group taints, except the agent DaemonSet, which must run everywhere.
- **The ECR stand-in replaces the registry, never fronts it**: each `hosts.toml` sets `server` to the stand-in and has
  no `[host]` entries, so a missed pull fails instead of reaching AWS (`TestHostsTOMLReplacesTheRegistry`). kind's
  node image ships `config_path = ''`, so `KindConfig` always patches it; install refuses an older cluster rather
  than writing mirrors its containerd would ignore.
- The S3 stand-in is SeaweedFS, pinned: MinIO's images are no longer pullable (Docker Hub removed, quay needs auth).

## Releases

release-please from the first commit (`initial-version` 0.0.0, empty manifest): merging its pull request tags
`vX.Y.Z` and runs `release.yml`, which publishes the archives and the multi-arch
image `ghcr.io/blairham/kind-aws:X.Y.Z`, all signed and attested (SECURITY.md). A released binary defaults
`-image` to that image (`DefaultImage`); anything that is not a plain `X.Y.Z` build uses `kind-aws:dev`. PR titles are
Conventional Commits (CONTRIBUTING.md).

Only `feat`, `fix` and `deps` commits open a release. To release after other kinds alone, land a commit with a
`Release-As: X.Y.Z` footer that touches a file of the package being released: release-please gives a commit that
touches no file to every package, so an empty one would release `addons` at that version too.

## Testing

The `e2e` package (`.github/workflows/e2e.yml`) drives the built binary against real kind clusters, with `HOME`,
`KUBECONFIG` and `XDG_STATE_HOME` in a temporary directory. It skips unless `KIND_AWS_E2E=1`, so the workflow requires
the `--- PASS:` line. Pull requests run `TestKindAWSCluster` (kind only) and `provider`'s `TestConformance` (cluster-providers' suite); the grid (`KIND_AWS_E2E_GRID=1`: services and
the cluster add-on on a plain kind cluster, and the cluster add-on on k3s; more providers as they land) runs nightly and on demand. A real-cluster check that a pull
request proves by hand belongs there once it can.

Unit tests cover the CLI plumbing; the add-ons are tested against a real cluster. When changing one, prove it both
ways: an associated service account reads its bucket and a `default` one gets no credentials; a read-only role's
write is refused; an associated pod's unchanged `aws sts get-caller-identity` answers its assumed role, with a
tampered secret `SignatureDoesNotMatch`, a deleted runtime association's session `InvalidClientTokenId`, and without
the webhook's `AWS_ENDPOINT_URL_STS` the call reaching real AWS (the control); the RDS endpoint name resolves in-cluster and logs in as the master user; with IAM database authentication, a user the master
user created with `IDENTIFIED WITH AWSAuthenticationPlugin AS 'RDS'` logs in from an associated pod with a token from
the AWS SDK signer, as itself (`CURRENT_USER()`) with its grants only, and an expired token, a pod without the
association, a db user the role is not granted and one never created are refused, while the master user still logs
in with its password; a client verifying the CA (`VERIFY_IDENTITY`) connects by the endpoint name; for Postgres the same with `CREATE USER x; GRANT rds_iam TO x`, `sslmode=verify-full`, plus a token for a user outside `rds_iam` refused at the IAM layer (no line in Postgres's log), a password for an `rds_iam` member refused, and no TLS refused under `rds.force_ssl`; an ElastiCache primary
endpoint takes a write by its AWS name, with transit encryption a plaintext client or a wrong token is refused, and the
reader endpoint refuses a write; a pod produces to and consumes from an MSK cluster through the bootstrap string of
its AWS broker names, metadata returns those names, with `clientBroker: TLS` a plaintext client is refused and with
SCRAM a wrong password is; a pushed ECR image runs, an unpushed one fails with NotFound, and with the mirror
removed the pushed one fails against AWS (the control). For the services layer: on a plain `kind create cluster`
cluster, two instances in two namespaces, each reachable by its AWS names, an undeclared name not rewritten, and
uninstalling one leaving the other (and its section) intact; with `s3:`, on kind and on k3s, a pod with its
association's keys writes and reads its bucket, is refused an ungranted bucket and the other instance, and STS
answers for the same keys; on a cluster made by the previous release, `install`
migrating the block in place with the data services unchanged.
