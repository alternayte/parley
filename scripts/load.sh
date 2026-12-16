#!/usr/bin/env bash
# Layer L (SDD reference hosts): runs the load scenarios of tests/load on Hetzner Cloud and deletes every host at the
# end, also after a failure. Hosts: one CCX23 Parley node, one CCX23 load generator, one CCX33 PostgreSQL 17 with
# QueueBox, on one private network; two more CCX23 nodes exist only during the 2-node and 3-node scenarios. A cloud
# firewall allows only SSH from outside; the private network carries the load.
#
#   PARLEY_HCLOUD_TOKEN=... scripts/load.sh [scenario ...]     default: every scenario
#
# Scenarios: idle sockets records oracle dataset sends failover, and on request capacity (sends at the rates in
# PARLEY_LOAD_RATES, default 1000 1250 1500 1750). PARLEY_LOAD_SEND_RATE (default 2000, NFR-004) sets the rate of
# sends, and of failover when PARLEY_LOAD_FAILOVER_RATE is not set.
# One JSON line per check goes to
# $PARLEY_REPORTS/load.jsonl. PARLEY_HCLOUD_LOCATION (default fsn1) and PARLEY_LOAD_KEEP=1 (keep the hosts, to
# look at a failure; delete them with scripts/load.sh --down) change the run.
set -euo pipefail
cd "$(git rev-parse --show-toplevel)"
root="$PWD"
api=https://api.hetzner.cloud/v1
token="${PARLEY_HCLOUD_TOKEN:?set PARLEY_HCLOUD_TOKEN to a Hetzner Cloud API token with read and write access}"
location="${PARLEY_HCLOUD_LOCATION:-fsn1}"
reports="$root/${PARLEY_REPORTS:-tmp/reports}"
work="$root/tmp/load"
mkdir -p "$reports" "$work"
report="$reports/load.jsonl"
label="parley-load=run"
profile="hetzner-$location node:ccx23 db:ccx33 gen:ccx23"

hc() { # method path [json]: prints the answer; on an HTTP error prints Hetzner's error to stderr and fails
  local out code
  out=$(curl -sS -w '\n%{http_code}' -X "$1" "$api$2" -H "Authorization: Bearer $token" -H "Content-Type: application/json" ${3:+-d "$3"})
  code=${out##*$'\n'}
  out=${out%$'\n'*}
  if [[ "$code" -ge 300 ]]; then
    echo "load: $1 $2: $code $(jq -c '.error // .' <<<"$out" 2>/dev/null || echo "$out")" >&2
    return 1
  fi
  printf '%s' "$out"
}

down() {
  echo "load: deleting the hosts" >&2
  for id in $(hc GET "/servers?label_selector=$label" | jq -r '.servers[].id'); do hc DELETE "/servers/$id" >/dev/null || true; done
  # The network and the firewall can be deleted only after their servers are gone.
  for _ in $(seq 60); do
    [[ "$(hc GET "/servers?label_selector=$label" | jq '.servers | length')" == 0 ]] && break
    sleep 5
  done
  # Hetzner detaches them from deleted servers a little later; until then a delete answers 422.
  for _ in $(seq 24); do
    for id in $(hc GET "/networks?label_selector=$label" | jq -r '.networks[].id'); do hc DELETE "/networks/$id" >/dev/null 2>&1 || true; done
    for id in $(hc GET "/firewalls?label_selector=$label" | jq -r '.firewalls[].id'); do hc DELETE "/firewalls/$id" >/dev/null 2>&1 || true; done
    [[ "$(hc GET "/networks?label_selector=$label" | jq '.networks | length')" == 0 &&
      "$(hc GET "/firewalls?label_selector=$label" | jq '.firewalls | length')" == 0 ]] && break
    sleep 5
  done
  for id in $(hc GET "/ssh_keys?label_selector=$label" | jq -r '.ssh_keys[].id'); do hc DELETE "/ssh_keys/$id" >/dev/null || true; done
  left="$(hc GET "/servers?label_selector=$label" | jq '.servers | length')"
  [[ "$left" == 0 ]] || echo "load: $left servers are still there: delete them in the Hetzner console" >&2
}
if [[ "${1:-}" == --down ]]; then down; exit 0; fi

scenarios=("$@")
[[ ${#scenarios[@]} -gt 0 ]] || scenarios=(idle sockets records oracle dataset sends failover)
: > "$report"
: > "$reports/hosts.jsonl"
# SSH keeps one connection per host open and runs each command in it (ControlMaster). A host under load can answer a
# new connection too late (the failover kill timed out in its banner exchange); a command in an open connection does
# not wait for that. The sockets live in a short path: a socket path has a limit of about 100 bytes.
ctl=$(mktemp -d /tmp/parley-ssh.XXXXXX)
trap 'rm -rf "$ctl"; [[ -n "${PARLEY_LOAD_KEEP:-}" ]] || down' EXIT

# Build: the image and the load generator for linux/amd64. The build pulls only public images: an empty Docker
# configuration and a credential helper that answers "not found" keep a desktop keychain out of it (as in release.sh).
echo "load: building" >&2
if [[ -z "${DOCKER_HOST:-}" && -S "$HOME/.docker/run/docker.sock" ]]; then export DOCKER_HOST="unix://$HOME/.docker/run/docker.sock"; fi
export DOCKER_CONFIG="$work/docker"
mkdir -p "$DOCKER_CONFIG" "$work/bin"
echo '{}' > "$DOCKER_CONFIG/config.json"
printf '#!/bin/sh\ncase "$1" in get) echo "credentials not found in native keychain"; exit 1;; list) echo "{}";; esac\n' > "$work/bin/docker-credential-osxkeychain"
chmod +x "$work/bin/docker-credential-osxkeychain"
export PATH="$work/bin:$PATH"
docker buildx build --platform linux/amd64 --build-arg VERSION="$(git describe --tags --always --dirty)" -t parley:load --load . >/dev/null
docker save parley:load | gzip > "$work/parley.tar.gz"
GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -o "$work/load" ./tests/load

# Secrets of this run, kept in tmp/load (git ignores tmp/).
rnd() { head -c 24 /dev/urandom | od -An -tx1 | tr -d ' \n'; }
pg_pw=$(rnd) owner_pw=$(rnd) app_pw=$(rnd) qb_pw=$(rnd) deliver=$(rnd) qb_admin=$(rnd) ingest=$(rnd)
master=$(head -c 32 /dev/urandom | base64) anchor=$(head -c 32 /dev/urandom | base64)
rm -f "$work/id" "$work/id.pub"
ssh-keygen -q -t ed25519 -N "" -C parley-load -f "$work/id"
sshx() { ssh -i "$work/id" -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null -o LogLevel=ERROR -o ServerAliveInterval=30 \
  -o ConnectTimeout=15 -o ConnectionAttempts=5 -o ControlMaster=auto -o "ControlPath=$ctl/%C" -o ControlPersist=15m \
  "root@$1" "${@:2}"; }

echo "load: creating the network, the firewall and the hosts in $location" >&2
key_id=$(hc POST /ssh_keys "$(jq -nc --arg k "$(cat "$work/id.pub")" '{name:"parley-load",public_key:$k,labels:{"parley-load":"run"}}')" | jq -r .ssh_key.id)
net_id=$(hc POST /networks '{"name":"parley-load","ip_range":"10.0.0.0/16","labels":{"parley-load":"run"},"subnets":[{"type":"cloud","network_zone":"eu-central","ip_range":"10.0.1.0/24"}]}' | jq -r .network.id)
fw_id=$(hc POST /firewalls '{"name":"parley-load","labels":{"parley-load":"run"},"rules":[{"direction":"in","protocol":"tcp","port":"22","source_ips":["0.0.0.0/0","::/0"]}]}' | jq -r .firewall.id)
cloud_init='#cloud-config
package_update: true
packages: [docker.io, sysstat]
write_files:
  - path: /etc/sysctl.d/90-load.conf
    content: |
      net.ipv4.ip_local_port_range = 1024 65535
      net.core.somaxconn = 65535
      net.ipv4.tcp_max_syn_backlog = 65535
      net.ipv4.tcp_tw_reuse = 1
      fs.file-max = 4194304
      fs.nr_open = 4194304
runcmd:
  - sysctl --system
  - systemctl enable --now docker
'

declare -A pub priv ids
create() { # role server_type
  local body id
  body=$(jq -nc --arg n "parley-load-$1" --arg t "$2" --arg l "$location" --arg u "$cloud_init" \
    --argjson k "$key_id" --argjson net "$net_id" --argjson fw "$fw_id" \
    '{name:$n,server_type:$t,image:"ubuntu-24.04",location:$l,ssh_keys:[$k],networks:[$net],firewalls:[{firewall:$fw}],
      user_data:$u,labels:{"parley-load":"run"},public_net:{enable_ipv4:true,enable_ipv6:false}}')
  id=$(hc POST /servers "$body" | jq -r .server.id)
  ids[$1]=$id
}
ready() { # role: waits for the host, its private address and cloud-init
  local s
  for _ in $(seq 120); do
    s=$(hc GET "/servers/${ids[$1]}")
    if [[ "$(jq -r .server.status <<<"$s")" == running && "$(jq -r '.server.private_net[0].ip // empty' <<<"$s")" != "" ]]; then break; fi
    sleep 5
  done
  pub[$1]=$(jq -r .server.public_net.ipv4.ip <<<"$s")
  priv[$1]=$(jq -r '.server.private_net[0].ip' <<<"$s")
  for _ in $(seq 60); do sshx "${pub[$1]}" true 2>/dev/null && break; sleep 5; done
  sshx "${pub[$1]}" 'cloud-init status --wait >/dev/null; docker info >/dev/null'
  echo "load: $1 is ready (${priv[$1]})" >&2
}
remove() { hc DELETE "/servers/${ids[$1]}" >/dev/null; echo "load: deleted $1" >&2; }

create db ccx33
create node ccx23
create gen ccx23
for r in db node gen; do ready "$r"; done

# PostgreSQL 17 and QueueBox on the database host. PostgreSQL listens on every address; the firewall keeps the public
# one closed.
echo "load: starting PostgreSQL and QueueBox" >&2
# Loads the Parley image on a host; a load is safe to repeat: up to 3 attempts.
load_image() { # public address
  local i
  for i in 1 2 3; do
    sshx "$1" 'gunzip | docker load >/dev/null' < "$work/parley.tar.gz" && return 0
    echo "load: image upload failed (attempt $i)" >&2
    sleep 5
  done
  return 1
}
# A copy is safe to repeat: up to 3 attempts, for a connection that drops.
scp_() {
  local i
  for i in 1 2 3; do
    scp -q -i "$work/id" -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null -o LogLevel=ERROR \
      -o ConnectTimeout=15 -o ConnectionAttempts=5 "$@" && return 0
    echo "load: copy failed (attempt $i)" >&2
    sleep 5
  done
  return 1
}
scp_ deploy/sql/roles.sql "root@${pub[db]}:/root/roles.sql"
sed "s#baseUrl: http://parley:8081#baseUrl: http://${priv[node]}:8081#" deploy/queuebox.yml > "$work/queuebox.yml"
scp_ "$work/queuebox.yml" "root@${pub[db]}:/root/queuebox.yml"
sshx "${pub[db]}" "set -e; docker run -d --name postgres --network host --shm-size 2g -e POSTGRES_DB=parley -e POSTGRES_PASSWORD=$pg_pw \
  -v pgdata:/var/lib/postgresql/data postgres:17-bookworm -c max_connections=600 -c shared_buffers=8GB \
  -c effective_cache_size=24GB -c work_mem=16MB -c maintenance_work_mem=1GB -c max_wal_size=8GB -c random_page_cost=1.1 \
  -c effective_io_concurrency=200 -c shared_preload_libraries=pg_stat_statements,auto_explain -c pg_stat_statements.max=2000 \
  -c auto_explain.log_min_duration=20 -c auto_explain.sample_rate=0.02 -c auto_explain.log_analyze=on \
  -c auto_explain.log_timing=off -c auto_explain.log_buffers=on >/dev/null
  # On a new volume the image starts a temporary server for its setup, stops it and starts the real one: wait for the
  # second ready line, so roles.sql does not meet the restart.
  until [ \"\$(docker logs postgres 2>&1 | grep -c 'ready to accept connections')\" -ge 2 ] &&
    docker exec postgres pg_isready -U postgres -d parley >/dev/null 2>&1; do sleep 1; done
  docker exec postgres psql -U postgres -d parley -qc 'CREATE EXTENSION IF NOT EXISTS pg_stat_statements'
  docker exec -i postgres psql -U postgres -d parley -q -v ON_ERROR_STOP=1 -v owner_password=$owner_pw \
    -v app_password=$app_pw -v queuebox_password=$qb_pw < /root/roles.sql
  docker run -d --name queuebox --network host -v /root/queuebox.yml:/etc/queuebox/queuebox.yml:ro \
    -e QUEUEBOX_CONFIG_FILE=/etc/queuebox/queuebox.yml \
    -e QUEUEBOX_DATABASE_URL='jdbc:postgresql://127.0.0.1:5432/parley?currentSchema=queuebox' \
    -e QUEUEBOX_DATABASE_USERNAME=queuebox -e QUEUEBOX_DATABASE_PASSWORD=$qb_pw -e QB_ADMIN_TOKEN=$qb_admin \
    -e PARLEY_DELIVER_TOKEN=$deliver -e PARLEY_INGEST_TOKEN=$ingest ghcr.io/alternayte/queuebox:0.9.2 >/dev/null
  until curl -fsS http://127.0.0.1:9090/health/ready >/dev/null 2>&1; do sleep 2; done"

db_url() { echo "postgres://$1:$2@${priv[db]}:5432/parley?sslmode=disable"; }
start_node() { # role: loads the image and starts a node on the host of role
  local h=${pub[$1]}
  load_image "$h"
  sshx "$h" "mkdir -p /data && chown 10001 /data && docker run -d --name parley --network host --ulimit nofile=1048576:1048576 \
    -e PARLEY_DATABASE_URL='$(db_url parley_app "$app_pw")' -e PARLEY_OWNER_DATABASE_URL='$(db_url parley_owner "$owner_pw")' \
    -e PARLEY_MASTER_KEY='$master' -e PARLEY_ANCHOR_KEY='$anchor' -e PARLEY_DELIVER_TOKEN=$deliver \
    -e PARLEY_QUEUEBOX_URL=http://${priv[db]}:9090 -e PARLEY_QUEUEBOX_ADMIN_TOKEN=$qb_admin \
    -e PARLEY_PUBLIC_URL=http://${priv[$1]}:8080 -e PARLEY_STORAGE=disk:/data -v /data:/data parley:load serve >/dev/null
    until curl -fsS http://127.0.0.1:8080/readyz >/dev/null 2>&1; do sleep 1; done"
  echo "load: node $1 is serving" >&2
}
p() { sshx "${pub[node]}" "docker exec -i parley parley $*"; }

echo "load: migrating" >&2
load_image "${pub[node]}"
sshx "${pub[node]}" "docker run --rm --network host -e PARLEY_OWNER_DATABASE_URL='$(db_url parley_owner "$owner_pw")' parley:load migrate"
start_node node
scp_ "$work/load" "root@${pub[gen]}:/root/load"

# A fresh app for each scenario, with an app access token for its limits.
new_app() { # name
  local a
  a=$(p app create "$1")
  app_id=$(jq -r .id <<<"$a") app_key=$(jq -r .api_key <<<"$a") app_secret=$(jq -r .secret <<<"$a")
  app_token=$(p token access --name load --scopes read,write,admin --app "$app_id" --days 1)
}
nodes_of() { local out="" r; for r in "$@"; do out+="${out:+,}http://${priv[$r]}:8080"; done; echo "$out"; }
gen() { # scenario nodes... -- args
  local scn=$1; shift
  local roles=()
  while [[ $# -gt 0 && "$1" != -- ]]; do roles+=("$1"); shift; done
  shift
  new_app "load-$scn"
  local r watched=("${roles[@]}" db gen)
  for r in "${watched[@]}"; do cpu_start "$r"; done
  local rc=0 since
  since=$(sshx "${pub[db]}" "date -u +%Y-%m-%dT%H:%M:%SZ")
  sshx "${pub[gen]}" "ulimit -n 1048576; /root/load $scn -nodes $(nodes_of "${roles[@]}") -api-key $app_key -secret $app_secret \
    -app $app_id -admin-token $app_token -profile '$profile' $*" || rc=$?
  for r in "${watched[@]}"; do cpu_stop "$r" "$scn"; done
  pg_top "$scn" "$since"
  return $rc
}
# The statements that took the most database time in a scenario, to pg-<scenario>.txt beside the report; then reset.
# The plans of a sample of statements slower than 20 ms (auto_explain) go to plans-<scenario>.txt. Then ANALYZE: the
# next scenario runs on tables with statistics, as a running instance does. A table that a scenario fills from empty
# has none, and the planner then scans every row of the app for a lookup by ID.
pg_top() { # scenario since
  sshx "${pub[db]}" "docker logs --since $2 postgres 2>&1 | grep -A30 'LOG:  duration:' | head -3000" > "$reports/plans-$1.txt" 2>&1 || true
  sshx "${pub[db]}" "docker exec postgres psql -U postgres -d parley -P pager=off -c \"SELECT round(total_exec_time) AS ms,
    calls, round((total_exec_time / calls)::numeric, 3) AS ms_per_call, rows, left(regexp_replace(query, '\\s+', ' ', 'g'), 160) AS query
    FROM pg_stat_statements ORDER BY total_exec_time DESC LIMIT 25\" -c 'SELECT pg_stat_statements_reset()' -c 'ANALYZE'" > "$reports/pg-$1.txt" 2>&1 || true
}
# Host CPU while a scenario runs, every 5 s from /proc/stat, so a report shows which host was the limit. The lines go
# to hosts.jsonl beside the report.
cpu_start() { # role
  sshx "${pub[$1]}" 'cat > /root/cpu.sh && rm -f /root/cpu.txt && (nohup sh /root/cpu.sh >/dev/null 2>&1 & echo $! > /root/cpu.pid)' <<'SH'
# Busy % of the whole host over each 5 s: 100 - (idle + iowait) / total, from the first line of /proc/stat.
read -r _ u n s i w q sq st _ < /proc/stat
while sleep 5; do
  read -r _ u2 n2 s2 i2 w2 q2 sq2 st2 _ < /proc/stat
  total=$(( (u2+n2+s2+i2+w2+q2+sq2+st2) - (u+n+s+i+w+q+sq+st) ))
  idle=$(( (i2+w2) - (i+w) ))
  # On a node host the second column is the fan-out lag in ms (parley_fanout_lag_seconds).
  lag=$(curl -fsS -m 2 http://127.0.0.1:8080/metrics 2>/dev/null | awk '/^parley_fanout_lag_seconds /{printf "%d", $2*1000}')
  [ "$total" -gt 0 ] && echo "$(( 100 - 100 * idle / total )) ${lag:--1}" >> /root/cpu.txt
  u=$u2 n=$n2 s=$s2 i=$i2 w=$w2 q=$q2 sq=$sq2 st=$st2
done
SH
}
cpu_stop() { # role scenario
  local out avg p95 mx lag
  out=$(sshx "${pub[$1]}" 'kill "$(cat /root/cpu.pid)" 2>/dev/null; sort -n /root/cpu.txt 2>/dev/null |
    awk '"'"'{a[NR]=$1; s+=$1; if ($2>l) l=$2} END {if (NR) {k=int(NR*0.95); if (k<1) k=1; printf "%.0f %d %d %d", s/NR, a[k], a[NR], l}}'"'"'')
  read -r avg p95 mx lag <<<"$out"
  echo "{\"scn\":\"$2\",\"role\":\"$1\",\"cpu_avg_pct\":${avg:-0},\"cpu_p95_pct\":${p95:-0},\"cpu_max_pct\":${mx:-0},\"fanout_lag_max_ms\":${lag:-0}}" | tee -a "$reports/hosts.jsonl" >&2
}
# Process sampling on a node host: the largest RSS (MB) and the average CPU of the parley process in % of the host.
sample() { # role seconds
  sshx "${pub[$1]}" "pid=\$(pgrep -xo parley); hz=\$(getconf CLK_TCK); n=\$(nproc); t0=\$(awk '{print \$14+\$15}' /proc/\$pid/stat)
    max=0; for i in \$(seq \$(( $2 / 5 ))); do r=\$(awk '/VmRSS/{print \$2}' /proc/\$pid/status); [ \$r -gt \$max ] && max=\$r; sleep 5; done
    t1=\$(awk '{print \$14+\$15}' /proc/\$pid/stat); echo \$(( max / 1024 )) \$(( (t1 - t0) * 100 / hz / $2 / n ))"
}
line() { echo "$1" | tee -a "$report"; }

for scn in "${scenarios[@]}"; do
  echo "load: scenario $scn" >&2
  case "$scn" in
    idle)
      new_app load-idle
      sleep 30
      read -r rss _ < <(sample node 10)
      line "{\"scn\":\"SCN-LOAD-002-idle\",\"pass\":$( ((rss <= 80)) && echo true || echo false),\"host\":\"$profile\",\"nfr\":\"NFR-002\",\"rss_mb\":$rss}"
      ;;
    sockets)
      # The generator opens and then holds the sockets; the sampler runs while it holds them.
      gen sockets node -- -n 50000 -hold 150s > "$work/sockets.json" 2> "$work/sockets.err" &
      g=$!
      until grep -q holding "$work/sockets.err" 2>/dev/null || ! kill -0 $g 2>/dev/null; do sleep 2; done
      read -r rss cpu < <(sample node 120)
      # Where the memory is while the sockets are still held: live heap, heap that Go holds but does not use, heap
      # returned to the system, and goroutines.
      mem=$(sshx "${pub[node]}" "curl -fsS -m 5 http://127.0.0.1:8080/metrics" | awk '
        /^go_memstats_heap_inuse_bytes /{i=$2} /^go_memstats_heap_idle_bytes /{d=$2}
        /^go_memstats_heap_released_bytes /{r=$2} /^go_goroutines /{g=$2}
        END {printf "\"heap_inuse_mb\":%d,\"heap_idle_mb\":%d,\"heap_released_mb\":%d,\"goroutines\":%d", i/1048576, d/1048576, r/1048576, g}') || mem='"heap":"unread"'
      wait $g
      opened=$(jq -r .opened "$work/sockets.json")
      alive=$(jq -r .alive_after_hold "$work/sockets.json")
      pass=$( ((alive == 50000 && rss <= 2048 && cpu < 50)) && echo true || echo false)
      line "{\"scn\":\"SCN-LOAD-002\",\"pass\":$pass,\"host\":\"$profile\",\"nfr\":\"NFR-003\",\"sockets\":50000,\"opened\":$opened,\"alive\":$alive,\"rss_mb\":$rss,\"cpu_pct\":$cpu,$mem}"
      ;;
    records) gen records node -- -rate 1000 -duration 2m | tee -a "$report" ;;
    oracle) gen oracle node -- -n 200 | tee -a "$report" ;;
    dataset) gen dataset node -- -channels 50000 -samples 2000 | tee -a "$report" ;;
    sends)
      create node2 ccx23
      ready node2
      start_node node2
      gen sends node node2 -- -rate "${PARLEY_LOAD_SEND_RATE:-2000}" -duration 2m | tee -a "$report"
      ;;
    capacity)
      # SCN-LOAD-003 at lower rates, on the same two nodes: the highest rate that passes is the measured capacity.
      [[ -n "${ids[node2]:-}" ]] || { create node2 ccx23; ready node2; start_node node2; }
      for r in ${PARLEY_LOAD_RATES:-1000 1250 1500 1750}; do
        gen sends node node2 -- -rate "$r" -duration 2m | tee -a "$report"
      done
      ;;
    failover)
      [[ -n "${ids[node2]:-}" ]] || { create node2 ccx23; ready node2; start_node node2; }
      create node3 ccx23
      ready node3
      start_node node3
      # The generator asks for the kill on stderr; the last node of the list dies. A failed kill must not end the loop:
      # the generator would then die of SIGPIPE on its next line of stderr. ssh reads /dev/null, not the generator's lines.
      gen failover node node2 node3 -- -rate "${PARLEY_LOAD_FAILOVER_RATE:-${PARLEY_LOAD_SEND_RATE:-2000}}" -duration 90s -kill-after 30s \
        2> >(while read -r l; do
          echo "$l" >&2
          if [[ "$l" == "kill now" ]]; then
            sshx "${pub[node3]}" 'docker kill parley >/dev/null' </dev/null || echo "load: the kill of node3 failed" >&2
          fi
        done) |
        tee -a "$report"
      remove node3
      remove node2
      unset 'ids[node2]' 'ids[node3]'
      ;;
    *) echo "load: unknown scenario $scn" >&2; exit 2 ;;
  esac
done
[[ -z "${ids[node2]:-}" ]] || remove node2
echo "load: report in $report" >&2
