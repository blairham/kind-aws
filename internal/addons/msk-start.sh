#!/usr/bin/env bash
# SPDX-FileCopyrightText: 2026 Blair Hamilton
# SPDX-License-Identifier: Apache-2.0
#
# The MSK stand-in's broker entrypoint (kind-aws, internal/addons/msk.go).
# Pod <name>-<n> is broker b-<n+1>, advertising the AWS name MSK_BROKERS
# lists for it on every client listener, in the zone MSK_RACKS names for it.
set -euo pipefail

ord=${HOSTNAME##*-}
id=$((ord + 1))
IFS=, read -ra brokers <<<"$MSK_BROKERS"
host=${brokers[$ord]}
IFS=, read -ra racks <<<"$MSK_RACKS"
rack=${racks[$((ord % ${#racks[@]}))]}
tmpl=/etc/kind-aws/broker.properties
if ((ord < MSK_VOTERS)); then
  tmpl=/etc/kind-aws/voter.properties
fi
props=/tmp/server.properties
# The brokers' and localiam's super users (mskacl.go): hex passwords, so
# safe in a sed replacement.
broker_pw=$(cat /etc/kind-aws-users/broker)
iam_pw=$(cat /etc/kind-aws-users/iam)
sed -e "s/@ID@/$id/g" -e "s/@HOST@/$host/g" -e "s/@POD@/$HOSTNAME/g" -e "s/@RACK@/$rack/g" \
  -e "s/@BROKER_PASSWORD@/$broker_pw/g" -e "s/@IAM_PASSWORD@/$iam_pw/g" "$tmpl" >"$props"
# A client config for the internal listener as the brokers' user, for the
# tools here and anyone exec'ing into a broker.
cat >"$MSK_ADMIN_CONFIG" <<EOF
security.protocol=SASL_PLAINTEXT
sasl.mechanism=PLAIN
sasl.jaas.config=org.apache.kafka.common.security.plain.PlainLoginModule required username="kind-aws-broker" password="$broker_pw";
EOF
mkdir -p /var/lib/kafka/data/logs
rm -f /tmp/kind-aws-ready

KAFKA_HEAP_OPTS=$MSK_TOOL_HEAP /opt/kafka/bin/kafka-storage.sh format \
  -t "$MSK_CLUSTER_ID" -c "$props" --ignore-formatted

# users sets each configured SCRAM user's password and removes users the
# config no longer names, then marks the broker ready.
users() {
  set +e
  export KAFKA_HEAP_OPTS=$MSK_TOOL_HEAP
  local cfg=(/opt/kafka/bin/kafka-configs.sh --bootstrap-server "localhost:$MSK_INTERNAL_PORT"
    --command-config "$MSK_ADMIN_CONFIG")
  local u p want=" "
  until "${cfg[@]}" --describe --entity-type brokers --entity-name "$id" >/dev/null 2>&1; do
    sleep 2
  done
  while read -r u p; do
    [ -n "$u" ] || continue
    want+="$u "
    until "${cfg[@]}" --alter --entity-type users --entity-name "$u" \
      --add-config "SCRAM-SHA-512=[iterations=4096,password=$p]" >/dev/null; do
      sleep 2
    done
  done </etc/kind-aws-users/users
  "${cfg[@]}" --describe --entity-type users |
    sed -n "s/^SCRAM credential configs for user-principal '\(.*\)' are .*/\1/p" |
    while read -r u; do
      case "$want" in
      *" $u "*) ;;
      *) "${cfg[@]}" --alter --entity-type users --entity-name "$u" --delete-config SCRAM-SHA-512 >/dev/null ;;
      esac
    done
  touch /tmp/kind-aws-ready
}
users &

export KAFKA_HEAP_OPTS=$MSK_HEAP
exec /opt/kafka/bin/kafka-server-start.sh "$props"
