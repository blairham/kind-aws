# kind-aws

> **kind-aws has moved to [localcloud-io/localcloud-aws](https://github.com/localcloud-io/localcloud-aws).** It
> lives on there as the `eks/` module, `github.com/localcloud-io/localcloud-aws/eks`, released with localcloud-aws
> from 0.1.0. This repository gets no more feature work: its last release only points there. Use the tables below to
> move; [localcloud-aws's eks docs](https://github.com/localcloud-io/localcloud-aws/tree/main/docs/eks) describe
> everything kind-aws did.

Every kind-aws command now prints one line on stderr saying so. Its stdout, exit codes and `-json` output are
unchanged.

## Migration

### Code, images and plugins

| kind-aws | Now |
|---|---|
| Repository `blairham/kind-aws` | [`localcloud-io/localcloud-aws`](https://github.com/localcloud-io/localcloud-aws), directory `eks/` |
| Package `github.com/blairham/kind-aws/provider` | `github.com/localcloud-io/localcloud-aws/eks/provider` |
| Module `github.com/blairham/kind-aws/addons` (package `addons`) and its packages | Module `github.com/localcloud-io/localcloud-aws/eks` (package `eks`); the packages keep their names: `.../eks/stack`, `.../eks/config`, `.../eks/podidentity`, `.../eks/kube`, `.../eks/alb` |
| Image `ghcr.io/blairham/kind-aws:<version>` | `ghcr.io/localcloud-io/localcloud-aws-eks:<version>`, released with localcloud-aws from 0.1.0 |
| kind-compose plugin `kind-compose/provider/kind-aws` | `localcloud-io/cluster/provider/kind-aws` (the provider); `localcloud-io/cluster/addon/eks` (the add-ons and data services on any cluster; options `config`, `image`, `namespace`); `localcloud-io/cluster/addon/localaws` (localcloud-aws's AWS gateway as an add-on). See [the plugins](https://github.com/localcloud-io/localcloud-aws/blob/main/docs/reference/plugins.md) |
| kind-compose `provider: kind-aws` | Unchanged: it stays as an alias and resolves to `localcloud-io/cluster/provider/kind-aws` |
| S3 stand-in: SeaweedFS | localcloud-aws's own gateway. **Breaking:** SeaweedFS's buckets and objects are not migrated (its files stay on the `s3-data` claim). The admin keys, the Service names, ports and endpoints are unchanged, and the buckets in `s3.buckets` are created again. See [upgrading from SeaweedFS](https://github.com/localcloud-io/localcloud-aws/blob/main/docs/eks/stand-ins.md#the-s3-stand-in) |

Clusters keep kind-aws's in-cluster names (the `kind-aws` namespace, its labels, field manager and CoreDNS blocks,
the `kind-aws-ca` ClusterIssuer), so a cluster made by kind-aws keeps working, except for its S3 data (above). The
eks add-on's outputs keep their `KIND_AWS_*` names.

The existing kind-aws images and the `kind-compose/provider/kind-aws` plugin stay up: nothing that pins them breaks.

### Configuration: `kind-aws.yml`

The same file format ([kind-aws.yml](https://github.com/localcloud-io/localcloud-aws/blob/main/docs/eks/config.md)).
Nothing reads `./kind-aws.yml` on its own any more; it goes in one of two places:

- **The eks add-on's `config` option**, as the file's contents, inline (a YAML block scalar), in localcloud's
  `localcloud.yaml` `addons:` or a kind-compose backend's `addons:`:

  ```yaml
  addons:
    - name: eks
      options:
        config: |
          name: dev
          s3:
            buckets: [uploads]
  plugins:
    localcloud-io/cluster/addon/eks: ">= 0.1, < 0.2"
  ```

- **The kind-aws provider's `config` option**, as the file's path, in a kind-compose backend whose cluster has
  `provider: kind-aws`.

`${VAR}` in the file expands from the host's environment in both.

### The CLI

There is no kind-aws CLI in localcloud-aws. Each command, and what replaces it:

| `kind-aws` | Now |
|---|---|
| `create` | `localcloud start` with the eks add-on in `localcloud.yaml`'s `addons:`, or kind-compose with a backend on `provider: kind-aws` |
| `install` | The same, run again: an install is idempotent. On a cluster you made, the eks add-on |
| `delete` | `localcloud stop -v`, or `kind-compose down -v` |
| `push <ecr image>` | A plain `docker push` to the ECR stand-in: `docker tag <image> 127.0.0.1:<ecr.port>/<repo>:<tag>` (port 5001 by default), then `docker push` it; pods pull it by its ECR name |
| `load` | `kind load docker-image <image> --name <cluster>` (`--nodes` for some nodes); kind-compose loads a project's images itself |
| `kubeconfig` | `kind export kubeconfig --name <cluster>`, or `kind-compose kubeconfig`. A provider option to merge the context: [localcloud-aws#82](https://github.com/localcloud-io/localcloud-aws/issues/82) |
| `status` | None yet: [localcloud-aws#79](https://github.com/localcloud-io/localcloud-aws/issues/79) |
| `trust` | None yet: [localcloud#13](https://github.com/localcloud-io/localcloud/issues/13) |
| `pod-identity create`, `delete`, `list` | None yet: [localcloud-aws#77](https://github.com/localcloud-io/localcloud-aws/issues/77). Declared associations (`podIdentity:` in the file) work as before |
| `s3 env`, `s3 sync` | None yet: [localcloud-aws#78](https://github.com/localcloud-io/localcloud-aws/issues/78) |
| `services install`, `uninstall`, `status` | The eks add-on, with `namespace` for the instance, on any cluster a host (localcloud, kind-compose) installs add-ons on; its status is the host's. The `-image-registry`, `-storage-class`, `-node-selector`, `-toleration` and `-eks-cluster` options: [localcloud-aws#80](https://github.com/localcloud-io/localcloud-aws/issues/80) |
| `version` | None needed: a host pins each plugin's version in its lock file (`localcloud.lock`, `kind-compose.lock`) |
| `webhook`, `agent`, `alb`, `ca-bundle`, `lb-controller`, `proxy` (the image's own processes) | The eks image's entrypoint (`eks/cmd/eks`), with the same names and flags |

kind-aws's open issues moved too: ECR pull-through cache rules are
[localcloud-aws#81](https://github.com/localcloud-io/localcloud-aws/issues/81), and the provider's kubeconfig
option [localcloud-aws#82](https://github.com/localcloud-io/localcloud-aws/issues/82).

## The last release

The last release is the newest on [this repository's releases page](https://github.com/blairham/kind-aws/releases):
its archives, the image `ghcr.io/blairham/kind-aws:<version>` and the `kind-compose/provider/kind-aws` plugin, all
signed (see [SECURITY.md](SECURITY.md)). Earlier releases and images stay where they are. The docs in [docs/](docs/)
describe kind-aws as it was; localcloud-aws's are the current ones.

## License

[Apache License 2.0](LICENSE). See [NOTICE](NOTICE).
