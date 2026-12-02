#!/bin/bash
# lab.sh up|down|status : the demo lab the documentation screenshots are taken from.
# Runs as root on a throwaway Linux host with systemd, iproute2 (tc, netem) and nftables. Next to
# this script in /var/lib/smokeng-shot it wants: `smokeng` (the build to picture), `irtt` (built
# from github.com/heistp/irtt/cmd/irtt), weather.sh and targets.toml. Everything it makes is named
# shot-* / smokeng-shot-* and sits on 10.210.0.0/24 behind its own bridge; it touches nothing else
# on the host and needs no route to the internet except for the two public resolvers.
# The master listens on 10.210.0.1:8300 without authentication: never run this on a host that
# anything else can reach on that address.
set -euo pipefail
D=/var/lib/smokeng-shot
BR=shotbr
NET=10.210.0
BIN=$D/smokeng
PORT=8300

mkns() { # name last-octet
  ip netns add shot-$1
  ip link add v-$1 type veth peer name eth0 netns shot-$1
  ip link set v-$1 master $BR up
  ip -n shot-$1 link set lo up
  ip -n shot-$1 addr add $NET.$2/24 dev eth0
  ip -n shot-$1 link set eth0 up
}

up() {
  ip link add $BR type bridge
  ip addr add $NET.1/24 dev $BR
  ip link set $BR up
  mkns uplink 11; mkns wifi 12; mkns voip 13; mkns core 14; mkns edge 15; mkns branch 20

  # Delay sits on the reply side (the target's own egress): kernel transmit stamps are taken
  # after the qdisc, so a delay on the sending host would, correctly, not be measured.
  tc -n shot-uplink qdisc add dev eth0 root netem delay 9ms 1.5ms distribution normal
  tc -n shot-core qdisc add dev eth0 root netem delay 1ms 0.2ms distribution normal
  tc -n shot-edge qdisc add dev eth0 root netem delay 2.5ms 0.4ms distribution normal
  tc -n shot-voip qdisc add dev eth0 root netem delay 14ms 2ms distribution normal
  # The wifi target answers through one of two bands, picked at random per reply.
  tc -n shot-wifi qdisc add dev eth0 root handle 1: prio bands 2 priomap 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0
  tc -n shot-wifi qdisc add dev eth0 parent 1:1 handle 10: netem delay 3ms 0.8ms distribution normal
  tc -n shot-wifi qdisc add dev eth0 parent 1:2 handle 20: netem delay 19ms 2.5ms distribution normal
  tc -n shot-wifi filter add dev eth0 parent 1: protocol ip handle 2 fw flowid 1:2
  ip netns exec shot-wifi nft -f - <<'EOF'
table ip shot {
  chain out {
    type route hook output priority mangle;
    numgen random mod 100 < 45 meta mark set 2
  }
}
EOF
  # The branch office: 20 ms of WAN between it and everything else, on what travels towards it.
  tc qdisc add dev v-branch root netem delay 20ms 1.2ms distribution normal
  ip netns exec shot-branch sysctl -qw net.ipv4.ping_group_range="0 2147483647"

  chcon -t bin_t $BIN $D/irtt 2>/dev/null || true
  systemd-run -q --unit smokeng-shot-irtt -p NetworkNamespacePath=/run/netns/shot-voip $D/irtt server -b $NET.13:2112
  systemd-run -q --unit smokeng-shot-weather $D/weather.sh

  pub=$($BIN agent key --key $D/branch.key | tail -1)
  id=$($BIN agent add --db $D/master.db --name branch-office --pubkey "$pub" | grep -o '[0-9]\+' | tail -1)
  echo "$id" > $D/agent.id
  $BIN config import --db $D/master.db $D/targets.toml
  systemd-run -q --unit smokeng-shot-master -p WorkingDirectory=$D $BIN serve --db $D/master.db --listen $NET.1:$PORT --i-know-this-is-unauthenticated
  sleep 2
  systemd-run -q --unit smokeng-shot-agent -p WorkingDirectory=$D -p NetworkNamespacePath=/run/netns/shot-branch \
    $BIN agent run --master http://$NET.1:$PORT --agent-id "$id" --key $D/branch.key --db $D/agent.db --insecure-allow-http
  echo "lab up; agent id $id"
}

down() {
  for u in master agent irtt weather; do systemctl stop smokeng-shot-$u 2>/dev/null || true; done
  systemctl reset-failed 'smokeng-shot-*' 2>/dev/null || true
  for n in uplink wifi voip core edge branch; do ip netns del shot-$n 2>/dev/null || true; done
  ip link del $BR 2>/dev/null || true
  echo "lab down (the directory $D is left for the caller to remove)"
}

status() {
  systemctl is-active smokeng-shot-master smokeng-shot-agent smokeng-shot-irtt smokeng-shot-weather | tr '\n' ' '; echo
  ip netns list | grep shot- | tr '\n' ' '; echo
  for h in 11 12 13 14 15 20; do ping -c1 -W1 $NET.$h >/dev/null 2>&1 && echo -n "$h ok " || echo -n "$h FAIL "; done; echo
  curl -m5 -s -o /dev/null -w "master %{http_code}\n" http://$NET.1:$PORT/
}

"$1"
