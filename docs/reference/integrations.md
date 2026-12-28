# kind-compose and cluster-providers

kind-aws is also a library: the root module's `provider` package is a cluster provider, and the `addons` module
installs its add-ons and data services on a cluster another tool made.

## With kind-compose

kind-compose (0.17 or later) runs a `provider: kind-aws` target itself, through kind-aws's cluster provider
([below](#as-a-cluster-provider)) and the addons module's services layer, so a project needs no plugin. Name the backend in a
`backends.yaml` beside `kind-compose.yml`:

```yaml
backends:
  aws:
    cluster:
      provider: kind-aws
      options: {config: kind-aws.yml}
```

The cluster is made from the file's cluster sections, and the file's RDS, ElastiCache, MSK and S3 stand-ins go into
the project's namespace. kind-compose's own documentation describes ownership, mounts and teardown.

The kind-compose target provider plugin this binary used to serve was removed. A file that adopts an existing
cluster by `context:` runs on kind-compose's existing-cluster backend with its data services. For any other cluster,
install the services with `kind-aws services install -context`. A project that an earlier release of the plugin set up
must be torn down with that release (`kind-compose down -v` on kind-compose 0.17) before it moves.

What a project sees is unchanged from the plugin's (`TestServicesAddonOutputsAreStable` pins it):

- The compose files may interpolate the file's names: `KIND_AWS_RDS_<ID>_ENDPOINT` and `_PORT`,
  `KIND_AWS_ELASTICACHE_<ID>_PRIMARY_ENDPOINT` and `_READER_ENDPOINT`, `KIND_AWS_MSK_<NAME>_BOOTSTRAP`
  `KIND_AWS_S3_<BUCKET>_NAME` and `KIND_AWS_S3_ENDPOINT` (the project's in-cluster S3, from the
  namespace kind-compose v0.8.0 or later sends). Here `<ID>` is the resource's identifier, uppercased, with `-` and
  `.` turned into `_`.
- kind-compose fragments can use a service in place of a fragment: each provisioned MSK cluster is
  `msk/<name>`, which provides the `kafka` capability with its `bootstrap`. A project names it as an
  instance (`fragments: {events: {target: <this target>, service: msk/events}}`), and a fragment that
  requires `kafka` uses it instead of making its own broker. Each RDS instance is `rds/<identifier>`,
  providing `postgres` or `mysql` (its engine) with `host`, `port` and `user` (and `database` when
  `dbName` is set), and its master password as the secret `password`: a reference to the instance's
  Secret in the project's namespace, which a fragment reads through `x-kind-compose.secretEnv`, never
  the value.

## As a cluster provider

Package `github.com/blairham/kind-aws/provider` registers kind-aws with
[cluster-providers](https://github.com/blairham/cluster-providers), so a tool that picks its cluster by provider name
can make an EKS-shaped one:

```go
reg := cluster.NewRegistry()
_ = reg.Register(provider.Driver()) // "kind-aws"
p, _ := reg.Open(ctx, "kind-aws", &provider.Options{Config: "kind-aws.yml"},
	cluster.Settings{Owner: "my-tool", StateDir: stateDir})
info, _ := p.Ensure(ctx, cluster.Request{Ref: cluster.Ref{Name: "web"}})
_ = p.Grant(ctx, info.Ref, cluster.Grant{
	Namespace: "web", ServiceAccount: "api", Role: "arn:aws:iam::000000000000:role/api",
})
```

- `Ensure` does what `kind-aws create` does, from `config` (a `kind-aws.yml`; empty means every default) under the
  ref's name, and returns a cluster this owner already made as it is.
- `Grant` is a Pod Identity association, as `kind-aws pod-identity create` makes; `Revoke` and `Grants` match it.
- The capabilities say what the cluster offers: Pod Identity associations, failing closed; the load balancer when
  `loadBalancer.default` is set; the `alb` class; the ECR stand-in's push address; the node groups with their labels
  and taints.
- Ownership is a record under the state directory. A cluster `kind-aws create` made, or any other kind cluster, is
  never deleted or adopted unless asked. The caller's kubeconfig is never read or changed.
- `image` (option) is kind-aws's image for the add-ons. By default it is the release image of the kind-aws version
  the program was built with, or `kind-aws:dev` for an untagged build.
- `clusterOnly` (option) leaves the file's data services out of the cluster's own instance, for a caller that installs
  them into its own namespace with the addons module's `Services` (kind-compose's backends do).
- `mounts` (option) are host directories mounted on every node at the same path when the cluster is made; the file's
  `mountHome: true` adds the home directory.

The CLI is unchanged by it. Unlike `kind-aws create`, `Ensure` does not merge the cluster's context into your
kubeconfig, and there is no option to ask it to yet ([#126](https://github.com/blairham/kind-aws/issues/126)).
