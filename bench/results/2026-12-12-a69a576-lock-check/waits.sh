#!/usr/bin/env bash
# waits.sh SAMPLES FROM TO LABEL: summarise pg-sampler rows between two UTC times.
set -euo pipefail
awk -F'|' -v a="$2" -v b="$3" -v label="$4" '
  $1 >= a && $1 <= b {
    n++; active += $5
    k = split($6, w, ",")
    for (i = 1; i <= k; i++) waits[w[i]]++
  }
  END {
    printf "== %s (%s to %s UTC): %d samples, mean active sessions %.1f\n", label, a, b, n, (n ? active / n : 0)
    for (e in waits) printf "  %-14s in %d of %d samples\n", e, waits[e], n
  }' "$1"
