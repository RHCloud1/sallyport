#!/bin/sh
# Refreshes the bundled China lists used by rule mode: domains from
# Loyalsoldier/v2ray-rules-dat (direct-list), addresses from
# gaoyifan/china-operator-ip. Run before a release; CI runs it too.
set -eu
cd "$(dirname "$0")/../internal/rules/data"
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
get() { curl -fsSL --retry 3 --max-time 60 "$1" -o "$2"; }
get https://github.com/Loyalsoldier/v2ray-rules-dat/releases/latest/download/direct-list.txt "$tmp/domains"
get https://raw.githubusercontent.com/gaoyifan/china-operator-ip/ip-lists/china.txt "$tmp/ip4"
get https://raw.githubusercontent.com/gaoyifan/china-operator-ip/ip-lists/china6.txt "$tmp/ip6"
# Keep plain suffixes and full: entries; regexp: and keyword: are dropped.
grep -Ev '^(regexp:|keyword:|#|$)' "$tmp/domains" | sort -u | gzip -9n > cn_domains.gz
cat "$tmp/ip4" "$tmp/ip6" | grep -Ev '^(#|$)' | gzip -9n > cn_ip.gz
echo "domains: $(zcat cn_domains.gz | wc -l), addresses: $(zcat cn_ip.gz | wc -l)"
