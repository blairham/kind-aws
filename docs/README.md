# kind-aws docs

> kind-aws has moved to [localcloud-io/localcloud-aws](https://github.com/localcloud-io/localcloud-aws). These docs
> describe kind-aws's last release; the current ones are
> [localcloud-aws's eks docs](https://github.com/localcloud-io/localcloud-aws/tree/main/docs/eks), and
> [the README](../README.md#migration) says how to move.

## Using it

| Doc | What it covers |
|---|---|
| [getting-started.md](getting-started.md) | **Start here.** An EKS-shaped cluster with an S3 bucket and an ECR image, used and torn down |
| [reference/services.md](reference/services.md) | The data services installed into any cluster, as a namespaced instance |
| [reference/integrations.md](reference/integrations.md) | kind-aws under kind-compose, and as a cluster-providers provider |

## Reference

| Doc | What it covers |
|---|---|
| [reference/config.md](reference/config.md) | `kind-aws.yml`: every section, with its defaults |
| [reference/stand-ins.md](reference/stand-ins.md) | What each AWS service becomes, the ALB and ACM stand-ins, and what is not emulated |
| [reference/pod-identity.md](reference/pod-identity.md) | Pod Identity associations at run time, per-pod credentials, and the STS stand-in |
| [reference/rds.md](reference/rds.md) | RDS: IAM database authentication, and RDS for PostgreSQL |
| [reference/elasticache.md](reference/elasticache.md) | ElastiCache: replication groups, cluster mode, IAM users, and the Terraform mapping |
| [reference/msk.md](reference/msk.md) | MSK: brokers and listeners, IAM, mutual TLS, ACLs, Serverless, and the Terraform mapping |
| [reference/scripting.md](reference/scripting.md) | `-json` output and the exit codes, which never change meaning |
| [cli.md](cli.md) | Every command and option, generated from the commands' help by `make docs` |
| [rbac.yaml](rbac.yaml) | The least a services install needs |

## Design

| Doc | What it covers |
|---|---|
| [architecture/components.md](architecture/components.md) | What runs where, how your kubeconfig is kept, and the code layout |

`architecture/` is cross-cutting "how it all fits"; per-subsystem design notes and decision records
go in `design/` and `rfcs/` as they are written.
