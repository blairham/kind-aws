#!/bin/sh
# SPDX-FileCopyrightText: 2026 Blair Hamilton
# SPDX-License-Identifier: Apache-2.0
#
# elasticache-cluster.sh is each node's entrypoint in a replication group
# with cluster mode enabled (elasticachecluster.go). "start <server args>"
# runs the server under its AWS node name and puts it in the cluster;
# "ready" is its readiness probe.
#
# A node always starts empty: its nodes.conf, like its data, does not
# survive a restart. So it either forms the cluster with the others (the
# first node, when there is no cluster yet) or rejoins the one there is, in
# its own shard: as a replica of the shard's primary, after promoting a
# surviving replica if the primary was this node, or as the primary again
# when nothing in its shard survived.
#
# The environment: POD_NAME, GROUP, NODE_DOMAIN, SHARDS, REPLICAS, PORT,
# BUS, TLS (yes or no), CLI, SERVER and AUTH_TOKEN (may be empty).
set -eu

ord=${POD_NAME##*-}
per=$((REPLICAS + 1))
nodes=$((SHARDS * per))

# node is node i's AWS name; CoreDNS answers it with the pod's address.
node() { printf '%s-%04d-%03d.%s' "$GROUP" $(($1 / per + 1)) $(($1 % per + 1)) "$NODE_DOMAIN"; }

# shard_prefix is the start of the names of shard s's (0-based) nodes.
shard_prefix() { printf '%s-%04d-' "$GROUP" $(($1 + 1)); }

shard=$((ord / per))
name=$(node "$ord")

cli() {
	h=$1
	shift
	if [ "$TLS" = yes ]; then
		set -- --tls --cacert /tls/ca.crt "$@"
	fi
	if [ -n "${AUTH_TOKEN:-}" ]; then
		set -- --no-auth-warning -a "$AUTH_TOKEN" "$@"
	fi
	timeout 5 "$CLI" -h "$h" -p "$PORT" "$@" 2>/dev/null | tr -d '\r'
}

addr() { getent hosts "$1" | awk '{print $1; exit}'; }

known() { cli "$1" cluster info | sed -n 's/^cluster_known_nodes://p'; }

slots() {
	lo=$(($1 * 16384 / SHARDS))
	echo "$lo $(((($1 + 1) * 16384 / SHARDS) - 1))"
}

# create forms the cluster: every node met, each shard's first node given
# the shard's slots, the others its replicas.
create() {
	echo "kind-aws: forming the cluster: $SHARDS shards of $per nodes" >&2
	i=1
	while [ "$i" -lt "$nodes" ]; do
		cli 127.0.0.1 cluster meet "$(addr "$(node "$i")")" "$PORT" "$BUS" >/dev/null
		i=$((i + 1))
	done
	i=0
	while [ "$i" -lt "$nodes" ]; do
		until [ "$(known "$(node "$i")")" = "$nodes" ]; do sleep 1; done
		i=$((i + 1))
	done
	s=0
	while [ "$s" -lt "$SHARDS" ]; do
		# shellcheck disable=SC2046 # two numbers
		cli "$(node $((s * per)))" cluster addslotsrange $(slots "$s") >/dev/null
		s=$((s + 1))
	done
	i=0
	while [ "$i" -lt "$nodes" ]; do
		if [ $((i % per)) -ne 0 ]; then
			primary=$(cli "$(node $((i - i % per)))" cluster myid)
			until cli "$(node "$i")" cluster replicate "$primary" | grep -q OK; do sleep 1; done
		fi
		i=$((i + 1))
	done
	echo "kind-aws: the cluster is formed" >&2
}

# live are the CLUSTER NODES lines seen through peer of the nodes other than
# this one and the one it replaces (its name), and not failed: fields id,
# name, flags and field count (over 8 with slots).
live() {
	cli "$1" cluster nodes | awk -v me="$2" -v n="$name" '
		{ split($2, a, ",") }
		$1 != me && a[2] != n && $3 !~ /fail/ { print $1, a[2], $3, NF }'
}

# stale are the nodes peer knows that are gone: the one this node replaces
# (its name, while that is still known) and any failed one, whose name the
# cluster no longer shows.
stale() {
	cli "$1" cluster nodes | awk -v me="$2" -v n="$name" '
		{ split($2, a, ",") }
		$1 != me && (a[2] == n || $3 ~ /fail/) { print $1 }'
}

# forget makes every live node, and this one, forget the stale ones.
forget() {
	for id in $(stale "$1" "$2"); do
		for h in $(live "$1" "$2" | awk '{print $2}') 127.0.0.1; do
			cli "$h" cluster forget "$id" >/dev/null
		done
	done
}

# owns is whether this node serves its shard: as a primary with slots, or a
# replica whose link is up.
owns() {
	line=$(cli 127.0.0.1 cluster nodes | grep myself)
	case $line in
	*master*) [ "$(echo "$line" | awk '{print NF}')" -gt 8 ] ;;
	*) cli 127.0.0.1 info replication | grep -q '^master_link_status:up$' ;;
	esac
}

# rejoin puts this empty node back in its shard, through peer.
rejoin() {
	peer=$1
	echo "kind-aws: rejoining the cluster through $peer" >&2
	cli 127.0.0.1 cluster meet "$(addr "$peer")" "$PORT" "$BUS" >/dev/null
	me=$(cli 127.0.0.1 cluster myid)
	prefix=$(shard_prefix "$shard")
	tries=0
	while :; do
		primary=$(live "$peer" "$me" | awk -v p="$prefix" 'index($2, p) == 1 && $3 ~ /master/ && $4 > 8 { print $1; exit }')
		if [ -n "$primary" ]; then
			break
		fi
		replica=$(live "$peer" "$me" | awk -v p="$prefix" 'index($2, p) == 1 && $3 ~ /slave/ { print $2; exit }')
		if [ -z "$replica" ] || [ "$tries" -ge 30 ]; then
			break
		fi
		# The primary was this node: a replica of its shard takes over
		# (no vote, which a cluster of one shard could not hold).
		echo "kind-aws: $replica takes over shard $((shard + 1))" >&2
		cli "$replica" cluster failover takeover >/dev/null
		tries=$((tries + 1))
		sleep 1
	done
	until owns; do
		forget "$peer" "$me"
		if [ -n "$primary" ]; then
			r=$(cli 127.0.0.1 cluster replicate "$primary")
		else
			# shellcheck disable=SC2046 # two numbers
			r=$(cli 127.0.0.1 cluster addslotsrange $(slots "$shard"))
		fi
		[ "$r" = OK ] || echo "kind-aws: retrying: ${r:-no answer}" >&2
		sleep 1
	done
	forget "$peer" "$me"
	if [ -n "$primary" ]; then
		echo "kind-aws: a replica in shard $((shard + 1)) again" >&2
	else
		echo "kind-aws: shard $((shard + 1)) had no node left: its primary again, empty" >&2
	fi
}

join() {
	# A failed command is retried here, never fatal.
	set +e
	until cli 127.0.0.1 ping | grep -q PONG; do sleep 1; done
	while :; do
		# Met by the first node, which is forming the cluster.
		if [ "$(known 127.0.0.1)" != 1 ]; then
			return
		fi
		i=0
		up=yes
		while [ "$i" -lt "$nodes" ]; do
			if [ "$i" != "$ord" ]; then
				info=$(cli "$(node "$i")" cluster info)
				case $info in
				*cluster_slots_assigned:16384*)
					rejoin "$(node "$i")"
					return
					;;
				*cluster_state*) ;;
				*) up=no ;;
				esac
			fi
			i=$((i + 1))
		done
		if [ "$ord" = 0 ] && [ "$up" = yes ]; then
			create
			return
		fi
		sleep 1
	done
}

ready() {
	cli 127.0.0.1 cluster info | grep -q '^cluster_state:ok$' && owns
}

case $1 in
start)
	shift
	join &
	exec "$SERVER" "$@" --cluster-announce-hostname "$name"
	;;
ready) ready ;;
esac
