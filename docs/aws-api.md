# The AWS API gateway

kind-aws's aim is a local AWS: a kind cluster that answers the AWS APIs, not only the data planes, so that what
runs against AWS (the CLI, the SDKs, Terraform, the console) runs against the cluster. `api:` in `kind-aws.yml` is
where that starts: one endpoint, `http://127.0.0.1:4566`, LocalStack's port, so an `AWS_ENDPOINT_URL` written for
LocalStack keeps working. README.md's "The AWS API gateway" describes what it answers today.

## How it is built

- **One endpoint, routed by signature.** A SigV4 request names its service in its credential scope; the gateway
  routes on that, as AWS routes on host name. An unsigned request is S3's (anonymous reads), except STS's unsigned
  calls, which name their action in the form.
- **A service with a server of its own is relayed unchanged** (S3 → SeaweedFS, STS → localiam): that server
  verifies the signature, as AWS would, so the gateway holds no keys for them.
- **The control planes are the gateway's own**, answered from what is installed. Today that is the `kind-aws-config`
  Secret, the file the last install applied, so the API and `kind-aws.yml` can never disagree.
- **No AWS SDK in the addons module.** The protocols are written out in `addons/awsapi`; the SDK's own clients test
  them from the root module (`internal/awsapitest`).
- **Never a made-up answer.** An operation the stand-in does not implement is an error the SDK reports.

## Next

1. **Writes for the existing stand-ins.** `CreateDBInstance`/`DeleteDBInstance`, `CreateReplicationGroup`/
   `DeleteReplicationGroup`, `CreateClusterV2`/`DeleteCluster`, S3 `CreateBucket` (already SeaweedFS's): the gateway
   changes the installed file and applies it with `stack`'s install, under the associations' lease, in the cluster.
   Resources then report `creating` until their workload is ready, read from the cluster rather than assumed.
   Endpoint names are AWS-shaped and generated (`<id>.<hash>.<region>.rds.amazonaws.com`), and CoreDNS answers them
   as today.
2. **Credentials for this machine.** An identity in localiam that the gateway's callers sign with (as `kind-aws s3
   env` gives S3's admin), so `aws sts get-caller-identity` answers from the host, and the gateway verifies
   signatures for the services it answers through localiam's verification API.
3. **More services, data plane first where it runs in the cluster**: SQS, SNS, DynamoDB, Secrets Manager, SSM
   Parameter Store, KMS, IAM, CloudWatch Logs, EventBridge, Lambda. Each either relays to an open-source server that
   speaks the API or is the gateway's own, backed by Kubernetes objects so its state survives the gateway's restart.
4. **The console.** A web UI served by the gateway over the same API: the resources each service has, their
   endpoints and status.
5. **Pods.** The webhook gives associated pods `AWS_ENDPOINT_URL_<SERVICE>` for each service the gateway answers,
   as it gives S3's and STS's today.
