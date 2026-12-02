#!/bin/bash
# The weather of the demo lab: every twelve minutes the uplink has four minutes of congestion,
# with the latency climbing, loss, and a calmer tail, so that alerts fire and clear for real.
while true; do
  s=$(( $(date +%s) % 720 ))
  if   [ $s -ge 360 ] && [ $s -lt 420 ]; then q="delay 22ms 7ms distribution normal loss 2%"
  elif [ $s -ge 420 ] && [ $s -lt 540 ]; then q="delay 38ms 12ms distribution normal loss 8%"
  elif [ $s -ge 540 ] && [ $s -lt 600 ]; then q="delay 24ms 8ms distribution normal loss 3%"
  else q="delay 9ms 1.5ms distribution normal"
  fi
  tc -n shot-uplink qdisc change dev eth0 root netem $q
  sleep 10
done
