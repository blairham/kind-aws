# The RDS stand-in

Each `rds:` entry of [kind-aws.yml](config.md) is a MySQL (the default) or Postgres instance with RDS's master user,
and CoreDNS answers its **real endpoint name** with it, so `DB_HOST` is unchanged. The `parameters` are its DB
parameter group, as mysqld options or Postgres settings. This page covers IAM database authentication and Postgres.

## RDS IAM database authentication

An `rds:` instance with `iamDatabaseAuthenticationEnabled: true` (`aws_db_instance`'s
`iam_database_authentication_enabled`) takes RDS IAM auth tokens, as AWS does; without it nothing changes and no
localiam runs. [localiam](https://github.com/blairham/localiam)'s proxy (`ghcr.io/blairham/localiam`, pinned) then
holds the instance's port, and mysqld listens on loopback inside the pod behind it, so the proxy is the only way in:

- **IAM users** are created as on RDS, by the master user, with AWS's own statements:
  `CREATE USER jane IDENTIFIED WITH AWSAuthenticationPlugin AS 'RDS'` (and `ALTER USER 'jane'@'%' REQUIRE SSL` if you
  like), then `GRANT`s. A session runs as that user with its grants only (`CURRENT_USER()` is `jane@%`), and a user
  that was never created is refused, as on RDS. They log in with a token from the unchanged SDK signer (`aws rds generate-db-auth-token`, aws-sdk-go-v2's
  `feature/rds/auth`, ...) signed for the endpoint name and port, through `mysql_clear_password` over TLS, which they
  must ask for as they do on AWS (`--ssl-mode=REQUIRED --enable-cleartext-plugin`, or go-sql-driver's `tls=true`
  with `allowCleartextPasswords=true`). Without TLS, with an expired token (15 minutes), a token for another user or
  endpoint, or a role that is not granted the user, the login fails with 1045, the error RDS sends.
- **TLS** is served from the cluster's CA, `kind-aws <name> CA` (a services instance's own CA), for the endpoint name,
  so a client that verifies the server (`--ssl-mode=VERIFY_IDENTITY`, go-sql-driver's `tls=<config with RootCAs>`)
  changes only its CA bundle: its `ca.crt` is in the `<namespace>/rds-<id>-tls` Secret, and `kind-aws trust` makes
  this machine trust it. AWS's certificates chain to the RDS CA bundle instead. cert-manager renews the certificate
  in place and the proxy serves the renewal at the next connection, with no restart.
- **The master user**, and any other user with a password, logs in with it on the same endpoint and port, TLS or not,
  as on AWS.
- **Grants** come from `podIdentity:`: an association's `rds.connect` lists `rds-db:connect` resources as an IAM
  policy writes them, `arn:aws:rds-db:<region>:<account>:dbuser:<resource-id>/<db-user>`. The resource id is the
  instance's `resourceId` (`aws_db_instance.resource_id`, which AWS assigns), or `*` for every instance; the user is a
  name or `*`. A role may be granted several users on one instance. `region` must be the cluster's, or `*`.
- **One credential source:** the Pod Identity agent stays the only issuer. The instance's localiam server (beside
  the proxy, on loopback) holds the cluster's session key and every association's service, so it verifies each
  pod's own credentials ([Per-pod credentials](pod-identity.md#per-pod-credentials)) and applies the association's grant. Changing
  the associations restarts nothing: localiam re-reads its files (`-reload-interval`), and `pod-identity create`
  and `delete` return once it reports holding them.
- **How:** a stock MySQL has no `AWSAuthenticationPlugin`, so the proxy rewrites that clause of `CREATE USER` and
  `ALTER USER` to MySQL's own `auth_socket` plugin, `IDENTIFIED WITH auth_socket AS 'mysql'`: no password, and only
  a process running as mysqld's `mysql` user on its Unix socket may log in as the account. The proxy is that process
  (it runs as uid 999 and shares the socket's directory), and it logs in as the user only after the token verifies.
  Password logins are relayed to MySQL, so the proxy holds no password. See kind-aws#53 for the measurements.
- **What differs from RDS:** `SHOW CREATE USER` and `mysql.user.plugin` say `auth_socket`, not
  `AWSAuthenticationPlugin` (so a Terraform `mysql_user` with `auth_plugin = "AWSAuthenticationPlugin"` shows a
  diff); the clause is not rewritten inside `PREPARE ... FROM` or a stored routine; `USER()` and access-denied
  messages name `localhost` rather than the client's address; and `COM_CHANGE_USER` over TLS is refused and closes
  the connection (`COM_RESET_CONNECTION`, which pools use, works).

## RDS for PostgreSQL

`engine: postgres` runs the official `postgres` image pinned for the instance's major version (14, 15, 16, 17 or
18: the majors RDS offers in standard support; 13 is past its end of life), with the master user as RDS creates it,
`dbName` created, the parameter group's settings (`-c`), the endpoint name answered by CoreDNS, and the data on a
volume that survives the pod. Port 5432 by default. The `rds_iam` role exists on every instance, as on RDS.

With `iamDatabaseAuthenticationEnabled: true`, everything above holds for Postgres too (TLS from the cluster's CA,
`rds.connect` grants, Pod Identity's per-pod sessions or a services instance's keys), with RDS for PostgreSQL's own
model:

- **IAM users** are created as on RDS: `CREATE USER app; GRANT rds_iam TO app;`, then `GRANT`s. `app` logs in with a
  token (`aws rds generate-db-auth-token`, aws-sdk-go-v2's `feature/rds/auth`, ...) as its password, over TLS
  (`sslmode=require`, or `verify-full` with `sslrootcert` the `ca.crt` above), and the session is `app`'s
  (`current_user`) with its grants only. Without TLS, with an expired or tampered token, a token for another user or
  endpoint, a role that is not granted the user, a user outside `rds_iam` or never created, or a password, the login
  fails with `FATAL: PAM authentication failed for user "app"`, RDS's error. `GRANT rds_iam TO` the master user makes
  it IAM-only, as on RDS.
- **The master user**, and every user not in `rds_iam`, logs in with its password. `rds.force_ssl` follows RDS: on by
  default from Postgres 15, so a client without TLS gets `no pg_hba.conf entry ... no encryption`; set it to `"0"`
  in `parameters` to allow one.
- **How:** Postgres listens on no TCP address, only on its Unix socket, which it shares with localiam's proxy. Its
  `pg_hba.conf` lets a member of `rds_iam` in there without a password only as the proxy's OS user
  (`peer map=rds_iam`; on 14 and 15, whose `pg_ident.conf` cannot name a role, `trust` behind the socket's `0770`
  mode), and every other role with its password (`scram-sha-256`). The proxy asks each TLS client for cleartext, as
  RDS asks an IAM user: a token is verified, then logs the proxy in as its user, which Postgres allows only for a
  member of `rds_iam`, so a token for anyone else is refused at the IAM layer and never reaches Postgres; anything
  else is a password, which the proxy logs in with. See kind-aws#52 for the measurements.
- **What differs from RDS:** the master user is a superuser (RDS's is a member of `rds_superuser`, which does not exist
  here, nor do the other `rds_*` roles but `rds_iam`); a password login over TLS is answered with cleartext and then
  SCRAM by the proxy rather than SCRAM end to end, so a client with `require_auth=scram-sha-256` or
  `channel_binding=require` is refused (without TLS the SCRAM exchange is end to end), and a role with an md5
  password cannot log in; sessions arrive over the socket, so `inet_client_addr()` is NULL and `pg_stat_ssl` says
  `f`; one image per major, so `16.4` runs the pinned 16; libpq 17's `sslnegotiation=direct` is not supported.
- **Without `iamDatabaseAuthenticationEnabled`** Postgres serves TLS itself on the instance's port, from the
  instance's CA for the endpoint name, so `sslmode=verify-full` with `sslrootcert` the `ca.crt` above connects by
  that name, and `rds.force_ssl` is the same as with IAM: a client without TLS gets `pg_hba.conf rejects connection
  ... no encryption`. Inside the pod, its socket and loopback are trusted, as in the official image. The certificate
  lasts as long as the CA and is not renewed under the server (kind-aws#84).
