# From scripts: JSON and exit codes

## JSON

`status`, `services status`, `version` and the `pod-identity` commands take `-json` and print their result as JSON
on stdout. With `-json` a failure is printed there too, as `{"error": {"kind", "message", "exitCode"}}`, while the
message still goes to stderr. Fields are only ever added.

## Exit codes

Every command exits with one of these codes, which never change meaning:

| Code | Kind | Means |
| --- | --- | --- |
| 0 | | done |
| 1 | `error` | failed, for a reason below that has no code of its own |
| 2 | `usage` | the command line is wrong (unknown command or option, missing argument, options that do not go together); nothing was done |
| 3 | `config` | `kind-aws.yml` is missing or invalid; nothing was done |
| 4 | `not_found` | the cluster does not exist |
| 5 | `unhealthy` | a check found a problem: `status` (a port does not reach the cluster) or `services status` (a stand-in is not ready, or a rewrite is missing) |
