#!/bin/bash
# bench.sh <binary> <runs> <args...>: median wall time in ms over <runs> runs
# (after 3 warm-up runs), plus the summed package-init time from inittrace.
bin=$1; n=$2; shift 2
for _ in 1 2 3; do "$bin" "$@" >/dev/null 2>&1; done
ts=()
for _ in $(seq "$n"); do
	s=$(date +%s%N); "$bin" "$@" >/dev/null 2>&1; e=$(date +%s%N)
	ts+=($(( (e - s) / 1000 )))
done
med=$(printf '%s\n' "${ts[@]}" | sort -n | awk '{a[NR]=$1} END {print (a[int((NR+1)/2)] + a[int(NR/2)+1]) / 2}')
init=$(GODEBUG=inittrace=1 "$bin" "$@" 2>&1 >/dev/null | awk '/^init /{t+=$5} END {printf "%.2f", t}')
printf '%s %s: median %.1f ms over %d runs, package init %s ms, size %s bytes\n' "$(basename "$bin")" "$*" "$(echo "$med/1000" | bc -l)" "$n" "$init" "$(stat -c %s "$bin")"
