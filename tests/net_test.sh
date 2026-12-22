#!/bin/bash
# Checks and stubs are single-quoted on purpose: they are eval-ed/run later.
# shellcheck disable=SC2016,SC2034
# Focused tests for entrypoint.sh, routing.sh and tailscale-up.sh.
# Real networking tools are replaced by stubs that log their arguments, so this
# runs anywhere with bash and awk (no root, no kernel).
set -uo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT
BIN="$TMP/bin"
LOG="$TMP/calls.log"
mkdir -p "$BIN"
failures=0

pass() { echo "ok   - $1"; }
fail() { echo "FAIL - $1"; failures=$((failures + 1)); }
check() { if eval "$2"; then pass "$1"; else fail "$1"; fi; }
has() { grep -qF -- "$1" "$LOG"; }
line_of() { grep -nF -- "$1" "$LOG" | head -n1 | cut -d: -f1; }

stub() { printf '#!/bin/bash\n%s\n' "$2" >"$BIN/$1"; chmod +x "$BIN/$1"; }

# -C fails (hook missing), restore dumps stdin, everything else logs.
stub iptables 'echo "iptables $*" >>"$LOG"; [ "$3" = "-C" ] && exit 1; exit 0'
stub ip6tables 'echo "ip6tables $*" >>"$LOG"; [ "$3" = "-C" ] && exit 1; [ "$3" = "-S" ] && [ "${STUB_IP6T:-0}" = 0 ] && exit 1; exit 0'
stub iptables-restore 'echo "iptables-restore $*" >>"$LOG"; sed "s/^/  v4| /" >>"$LOG"'
stub ip6tables-restore 'echo "ip6tables-restore $*" >>"$LOG"; sed "s/^/  v6| /" >>"$LOG"'
stub ip 'echo "ip $*" >>"$LOG"
case "$*" in
  "rule del"*|"-6 rule del"*) exit 1 ;;
  "link show wg0") [ "${STUB_WG_UP:-1}" = 1 ]; exit ;;
  "-6 addr show dev wg0 scope global") [ "${STUB_V6_ADDR:-0}" = 1 ] && echo "    inet6 fc00:bbbb:bbbb:bb01::1/128 scope global" ;;
esac; exit 0'
stub wg 'echo "wg $*" >>"$LOG"'
stub wg-quick 'echo "wg-quick $*" >>"$LOG"; [ "$1" = down ] && exit 1; exit 0'
stub supervisord 'echo "supervisord $*" >>"$LOG"'
stub tailscale 'if [ "$1 $2" = "debug prefs" ]; then printf "{\n\t\"WantRunning\": true,\n\t\"NetfilterMode\": %s,\n\t\"CorpDNS\": false\n}\n" "${STUB_NF:-0}"; exit 0; fi
echo "tailscale $*" >>"$LOG"
for a in "$@"; do case "$a" in --auth-key=file:*) echo "keyfile-content $(cat "${a#--auth-key=file:}")" >>"$LOG" ;; esac; done'
# Wrapper records each routing.sh invocation in order, then runs the real script.
stub routing-wrap "echo \"routing.sh \$*\" >>\"\$LOG\"; exec \"$ROOT/docker/routing.sh\" \"\$@\""

export PATH="$BIN:$PATH" LOG
export RESOLV_CONF="$TMP/resolv.conf" PROC_SYS="$TMP/proc"
export WG_CONF="$TMP/etc/wg0.conf" WG_SECRET="$TMP/secret/wg0.conf" MULLGATE_RUN_DIR="$TMP/run"
mkdir -p "$PROC_SYS/net/ipv6/conf/all" "$TMP/secret"
cat >"$WG_SECRET" <<'EOF'
[Interface]
PrivateKey = cHJpdmF0ZQ==
Address = 10.66.1.2/32,fc00:bbbb:bbbb:bb01::1/128
DNS = 10.64.0.7, fc00:bbbb:bbbb:bb01::7
Table = auto

[Peer]
PublicKey = cHVibGlj
AllowedIPs = 0.0.0.0/0,::0/0
Endpoint = 185.65.134.1:51820
EOF

reset() { : >"$LOG"; rm -rf "${TMP:?}/etc" "${TMP:?}/run" "$RESOLV_CONF"; }
v6_disabled() { echo "$1" >"$PROC_SYS/net/ipv6/conf/all/disable_ipv6"; }

echo "# guard-only, before wg0 exists"
reset; v6_disabled 1; mkdir -p "$TMP/etc"; cp "$WG_SECRET" "$WG_CONF"
STUB_WG_UP=0 "$ROOT/docker/routing.sh" --guard-only >/dev/null 2>&1; rc=$?
check "guard-only exits 0 with wg0 absent" '[ $rc = 0 ]'
check "FORWARD policy DROP" 'has "  v4| :FORWARD DROP [0:0]"'
check "no tailscale0->wg0 accept in guard" '! grep -q "v4| -A MULLGATE-FWD -i tailscale0 -o wg0 -j ACCEPT" "$LOG"'
check "no NAT in guard" '! grep -q "MASQUERADE" "$LOG"'
check "mangle FORWARD drop tailscale0 !wg0" 'has "  v4| -A MULLGATE-MFWD -i tailscale0 ! -o wg0 -j DROP"'
check "mangle FORWARD hooked" 'has "iptables -t mangle -I FORWARD 1 -j MULLGATE-MFWD"'
check "filter FORWARD hooked" 'has "iptables -t filter -I FORWARD 1 -j MULLGATE-FWD"'
check "UI port blocked on tailscale0" 'has "  v4| -A MULLGATE-IN -i tailscale0 -p tcp --dport 8080 -j DROP"'
check "Docker DNS rejected" 'has "  v4| -A MULLGATE-OUT -d 127.0.0.11/32 -j REJECT"'
check "DNS outside wg0 rejected" 'has "  v4| -A MULLGATE-OUT -p udp --dport 53 ! -o wg0 -j REJECT"'
check "unreachable fallback in table 100" 'has "ip route replace unreachable default table 100 metric 4096"'
check "fwmark rule after tailscale rules" 'has "ip rule add fwmark 0x1 lookup 100 priority 5300"'
check "oif wg0 rule added without wg0 (detached)" 'has "ip rule add oif wg0 lookup 100 priority 5301"'
check "no wg0 default route in guard" '! has "ip route replace default dev wg0 table 100"'
check "resolver set to config DNS" 'grep -qx "nameserver 10.64.0.7" "$RESOLV_CONF"'

echo "# full routing, IPv6 disabled in namespace"
reset; v6_disabled 1; mkdir -p "$TMP/etc"; cp "$WG_SECRET" "$WG_CONF"
"$ROOT/docker/routing.sh" >/dev/null 2>&1; rc=$?
check "full exits 0" '[ $rc = 0 ]'
check "IPv4 forward tailscale0->wg0" 'has "  v4| -A MULLGATE-FWD -i tailscale0 -o wg0 -j ACCEPT"'
check "IPv4 NAT on wg0" 'has "  v4| -A MULLGATE-NAT -o wg0 -j MASQUERADE"'
check "accept before reject" '[ "$(line_of "v4| -A MULLGATE-FWD -i tailscale0 -o wg0 -j ACCEPT")" -lt "$(line_of "v4| -A MULLGATE-FWD -i tailscale0 -j REJECT")" ]'
check "wg0 default in table 100" 'has "ip route replace default dev wg0 table 100"'
check "DNS host route via wg0" 'has "ip route replace 10.64.0.7/32 dev wg0"'
check "wg fwmark exempts tunnel UDP" 'has "wg set wg0 fwmark 0x2" && has "  v4| -A MULLGATE-OUT -m mark --mark 0x2 -j RETURN"'
check "no ip6tables used when unusable+disabled" '! has "ip6tables-restore"'

echo "# full routing, IPv6 enabled but ip6tables unusable -> fatal"
reset; v6_disabled 0; mkdir -p "$TMP/etc"; cp "$WG_SECRET" "$WG_CONF"
"$ROOT/docker/routing.sh" >/dev/null 2>&1; rc=$?
check "fails closed" '[ $rc != 0 ]'

echo "# full routing, IPv6 enabled, ip6tables ok, no v6 on wg0 -> denied"
reset; v6_disabled 0; mkdir -p "$TMP/etc"; cp "$WG_SECRET" "$WG_CONF"
STUB_IP6T=1 "$ROOT/docker/routing.sh" >/dev/null 2>&1; rc=$?
check "exits 0" '[ $rc = 0 ]'
check "v6 FORWARD DROP" 'has "  v6| :FORWARD DROP [0:0]"'
check "v6 forward rejected" 'has "  v6| -A MULLGATE-FWD -i tailscale0 -j REJECT --reject-with icmp6-adm-prohibited"'
check "v6 mangle drops all tailscale0" 'has "  v6| -A MULLGATE-MFWD -i tailscale0 -j DROP"'
check "no v6 accept/NAT" '! grep -q "v6| -A MULLGATE-FWD -i tailscale0 -o wg0 -j ACCEPT" "$LOG" && ! grep -q "v6| .*MASQUERADE" "$LOG"'

echo "# full routing, IPv6 supported"
reset; v6_disabled 0; mkdir -p "$TMP/etc"; cp "$WG_SECRET" "$WG_CONF"
STUB_IP6T=1 STUB_V6_ADDR=1 "$ROOT/docker/routing.sh" >/dev/null 2>&1; rc=$?
check "exits 0" '[ $rc = 0 ]'
check "v6 forward + NAT" 'has "  v6| -A MULLGATE-FWD -i tailscale0 -o wg0 -j ACCEPT" && has "  v6| -A MULLGATE-NAT -o wg0 -j MASQUERADE"'
check "v6 route + rule" 'has "ip -6 route replace default dev wg0 table 100" && has "ip -6 rule add fwmark 0x1 lookup 100 priority 5300"'
STUB_IP6T=1 STUB_V6_ADDR=1 MULLGATE_IPV6=off "$ROOT/docker/routing.sh" >/dev/null 2>&1
check "MULLGATE_IPV6=off forces deny" 'tail -n 60 "$LOG" | grep -q "v6| -A MULLGATE-MFWD -i tailscale0 -j DROP"'

echo "# full routing without wg0 -> fatal after guard"
reset; v6_disabled 1; mkdir -p "$TMP/etc"; cp "$WG_SECRET" "$WG_CONF"
STUB_WG_UP=0 "$ROOT/docker/routing.sh" >/dev/null 2>&1; rc=$?
check "fails" '[ $rc != 0 ] && has ":FORWARD DROP"'

echo "# entrypoint ordering and config seeding"
reset; v6_disabled 1
ROUTING_SCRIPT="$BIN/routing-wrap" "$ROOT/docker/entrypoint.sh" >/dev/null 2>&1; rc=$?
check "entrypoint exits 0" '[ $rc = 0 ]'
check "config seeded from secret" 'cmp -s "$WG_SECRET" "$WG_CONF"'
check "config mode 600" '[ "$(stat -c %a "$WG_CONF" 2>/dev/null || stat -f %Lp "$WG_CONF")" = 600 ]'
g=$(line_of "routing.sh --guard-only"); w=$(line_of "wg-quick up"); r=$(grep -nx "routing.sh " "$LOG" | cut -d: -f1); s=$(line_of "supervisord")
check "guard < wg-quick up < routing < supervisord" '[ -n "$g" ] && [ -n "$r" ] && [ "$g" -lt "$w" ] && [ "$w" -lt "$r" ] && [ "$r" -lt "$s" ]'
SAN="$MULLGATE_RUN_DIR/wg0.conf"
check "sanitised: no DNS, Table=off only" '! grep -q "^DNS" "$SAN" && [ "$(grep -c "^Table" "$SAN")" = 1 ] && grep -qx "Table = off" "$SAN"'
check "sanitised: v6 address dropped when disabled" 'grep -qx "Address = 10.66.1.2/32" "$SAN"'
check "persistent config untouched" 'grep -q "^DNS = 10.64.0.7" "$WG_CONF"'
reset; v6_disabled 0
ROUTING_SCRIPT="$BIN/routing-wrap" STUB_IP6T=1 "$ROOT/docker/entrypoint.sh" >/dev/null 2>&1
check "sanitised: v6 address kept when enabled" 'grep -q "^Address = 10.66.1.2/32,fc00:bbbb:bbbb:bb01::1/128" "$SAN"'
reset; rm -f "$WG_CONF"; mv "$WG_SECRET" "$WG_SECRET.bak"
ROUTING_SCRIPT="$BIN/routing-wrap" "$ROOT/docker/entrypoint.sh" >/dev/null 2>&1; rc=$?
mv "$WG_SECRET.bak" "$WG_SECRET"
check "missing config fails before guard/supervisord" '[ $rc != 0 ] && ! has "supervisord"'

echo "# tailscale-up"
SOCK="$TMP/ts.sock"
python3 -c 'import socket,sys; socket.socket(socket.AF_UNIX).bind(sys.argv[1])' "$SOCK"
export TS_SOCKET="$SOCK"
echo "tskey-file-123" >"$TMP/authkey"
reset
TS_AUTHKEY_FILE="$TMP/authkey" TS_AUTHKEY=ignored TS_HOSTNAME=mg "$ROOT/docker/tailscale-up.sh" >/dev/null 2>&1; rc=$?
check "exits 0" '[ $rc = 0 ]'
check "netfilter off, accept-dns off, reset, exit node" 'has "--reset --advertise-exit-node --netfilter-mode=off --accept-dns=false"'
check "TS_AUTHKEY_FILE passed as file:" 'has "--auth-key=file:$TMP/authkey" && has "keyfile-content tskey-file-123"'
check "key not on argv" '! grep "^tailscale " "$LOG" | grep -q "tskey-"'
reset
TS_AUTHKEY="tskey-env-456" "$ROOT/docker/tailscale-up.sh" >/dev/null 2>&1
check "TS_AUTHKEY via temp file, not argv" 'has "keyfile-content tskey-env-456" && ! grep "^tailscale " "$LOG" | grep -q "tskey-"'
check "temp key file removed" '[ ! -e "$MULLGATE_RUN_DIR/ts-authkey" ]'
reset
"$ROOT/docker/tailscale-up.sh" >/dev/null 2>&1; rc=$?
check "no auth key is optional" '[ $rc = 0 ] && ! has "--auth-key"'
reset
STUB_NF=2 "$ROOT/docker/tailscale-up.sh" >/dev/null 2>&1; rc=$?
check "persisted NetfilterMode on -> fails" '[ $rc != 0 ]'
TS_AUTHKEY_FILE="$TMP/missing" "$ROOT/docker/tailscale-up.sh" >/dev/null 2>&1; rc=$?
check "unreadable TS_AUTHKEY_FILE fails" '[ $rc != 0 ]'

echo
if [ "$failures" = 0 ]; then echo "all net tests passed"; else echo "$failures net test(s) failed"; exit 1; fi
