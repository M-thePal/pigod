#!/bin/sh
# Scans every generic Surfshark location with the isolated IKEv2 test (QUICK mode).
# Usage: ike_scan.sh <hosts-file> <output.tsv>
set -u
hosts=$1; out=$2
: >"$out"
while read -r host; do
    ip=$(/usr/local/libexec/rpi-vpn/resolve-doh-a "$host" 2>/dev/null | head -n1)
    if [ -z "$ip" ]; then printf 'NO_DNS\t%s\t-\t-\n' "$host" >>"$out"; continue; fi
    QUICK=1 sh /usr/local/lib/pigod/ike_netns_test.sh "$ip" "$host" 2>/dev/null | grep -E '^(WORKS|BLOCKED_DATA|IKE_FAILED)' >>"$out" \
        || printf 'ERROR\t%s\t%s\t-\n' "$host" "$ip" >>"$out"
done <"$hosts"
echo DONE >>"$out"
