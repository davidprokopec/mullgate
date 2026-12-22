#!/bin/bash
# Fail-closed routing for the exit node: tailscale0 may only forward into wg0.
#
#   routing.sh --guard-only   deny-by-default firewall and DNS guard (no wg0 needed)
#   routing.sh                guard plus wg0 routes, NAT and resolver (idempotent)
#
# Rules live in MULLGATE-* chains loaded atomically with *-restore --noflush, so
# re-running never opens a window. The mangle FORWARD drop sits outside the
# filter table, so even tailscaled netfilter rules cannot bypass it. If wg0 disappears, table 100 falls through to
# an unreachable route and the DNS route falls back to eth0, where it is rejected.
set -euo pipefail

WG_IF=wg0
TS_IF=tailscale0
MARK=0x1
WG_FWMARK=0x2 # wg0's own UDP, so an endpoint on port 53 is not caught by the DNS guard
TABLE=100
RULE_PRIO=5300 # after tailscaled's own rules (5210-5270) so tailnet routes win
WG_CONF="${WG_CONF:-/etc/wireguard/wg0.conf}"
RESOLV_CONF="${RESOLV_CONF:-/etc/resolv.conf}"
PROC_SYS="${PROC_SYS:-/proc/sys}"
UI_PORT="${UI_PORT:-8080}"
MULLGATE_IPV6="${MULLGATE_IPV6:-auto}" # auto | off
DEFAULT_DNS=10.64.0.1 # Mullvad in-tunnel resolver

guard_only=0
[ "${1:-}" = "--guard-only" ] && guard_only=1

# First IPv4 from the config's DNS= line, else Mullvad's default resolver.
dns_v4() {
    local dns
    dns=$(awk -F= '/^[ \t]*DNS[ \t]*=/ { gsub(/[ \t]/, "", $2); print $2; exit }' "$WG_CONF" 2>/dev/null |
        tr ',' '\n' | grep -E '^[0-9]+(\.[0-9]+){3}$' | head -n1 || true)
    echo "${dns:-$DEFAULT_DNS}"
}

hook() { # cmd table parent chain: ensure parent jumps to chain first
    "$1" -t "$2" -C "$3" -j "$4" 2>/dev/null || "$1" -t "$2" -I "$3" 1 -j "$4"
}

ipv6_disabled() {
    [ "$(cat "$PROC_SYS/net/ipv6/conf/all/disable_ipv6" 2>/dev/null || echo 1)" != "0" ]
}

ip6tables_usable() {
    ip6tables -t filter -S INPUT >/dev/null 2>&1 &&
        ip6tables -t nat -S POSTROUTING >/dev/null 2>&1 &&
        ip6tables -t mangle -S PREROUTING >/dev/null 2>&1
}

# IPv6 is forwarded only with a routable address on wg0 and working ip6tables NAT.
ipv6_supported() {
    [ "$guard_only" = 0 ] && [ "$MULLGATE_IPV6" != "off" ] && ! ipv6_disabled && ip6tables_usable &&
        ip -6 addr show dev "$WG_IF" scope global 2>/dev/null | grep -q 'inet6'
}

DNS=$(dns_v4)

# --- IPv4 -------------------------------------------------------------------
fwd_accept=""
nat_rules=""
mark_rules=""
if [ "$guard_only" = 0 ]; then
    fwd_accept="-A MULLGATE-FWD -i $TS_IF -o $WG_IF -j ACCEPT
-A MULLGATE-FWD -i $WG_IF -o $TS_IF -m conntrack --ctstate RELATED,ESTABLISHED -j ACCEPT"
    mark_rules="-A MULLGATE-MARK -i $TS_IF -j MARK --set-mark $MARK"
    nat_rules="-A MULLGATE-NAT -o $WG_IF -j MASQUERADE"
fi

iptables-restore --noflush <<EOF
*filter
:FORWARD DROP [0:0]
:MULLGATE-FWD - [0:0]
:MULLGATE-IN - [0:0]
:MULLGATE-OUT - [0:0]
${fwd_accept}
-A MULLGATE-FWD -i $TS_IF -j REJECT --reject-with icmp-net-unreachable
-A MULLGATE-FWD -j DROP
-A MULLGATE-IN -i $TS_IF -p tcp --dport $UI_PORT -j DROP
-A MULLGATE-IN -i $WG_IF -m conntrack --ctstate RELATED,ESTABLISHED -j ACCEPT
-A MULLGATE-IN -i $WG_IF -j DROP
-A MULLGATE-OUT -m mark --mark $WG_FWMARK -j RETURN
-A MULLGATE-OUT -d 127.0.0.11/32 -j REJECT
-A MULLGATE-OUT -p udp --dport 53 ! -o $WG_IF -j REJECT
-A MULLGATE-OUT -p tcp --dport 53 ! -o $WG_IF -j REJECT
-A MULLGATE-OUT -p tcp --dport 853 ! -o $WG_IF -j REJECT
COMMIT
*mangle
:MULLGATE-MARK - [0:0]
:MULLGATE-MFWD - [0:0]
${mark_rules}
-A MULLGATE-MFWD -i $TS_IF ! -o $WG_IF -j DROP
COMMIT
*nat
:MULLGATE-NAT - [0:0]
${nat_rules}
COMMIT
EOF
hook iptables filter FORWARD MULLGATE-FWD
hook iptables filter INPUT MULLGATE-IN
hook iptables filter OUTPUT MULLGATE-OUT
hook iptables mangle PREROUTING MULLGATE-MARK
hook iptables mangle FORWARD MULLGATE-MFWD
hook iptables nat POSTROUTING MULLGATE-NAT

# Policy routing: marked traffic only ever sees wg0 or an unreachable route.
ip route replace unreachable default table "$TABLE" metric 4096
while ip rule del priority "$RULE_PRIO" 2>/dev/null; do :; done
while ip rule del priority "$((RULE_PRIO + 1))" 2>/dev/null; do :; done
ip rule add fwmark "$MARK" lookup "$TABLE" priority "$RULE_PRIO"
# oif rules may name a missing device (kernel stores it detached), so this is
# safe in --guard-only before wg0 exists.
ip rule add oif "$WG_IF" lookup "$TABLE" priority "$((RULE_PRIO + 1))"

# --- IPv6: denied unless supported ------------------------------------------
v6=0
if ipv6_supported; then v6=1; fi

if ip6tables_usable; then
    fwd6_accept=""
    mfwd6_rule="-A MULLGATE-MFWD -i $TS_IF -j DROP"
    mark6_rules=""
    nat6_rules=""
    if [ "$v6" = 1 ]; then
        fwd6_accept="-A MULLGATE-FWD -i $TS_IF -o $WG_IF -j ACCEPT
-A MULLGATE-FWD -i $WG_IF -o $TS_IF -m conntrack --ctstate RELATED,ESTABLISHED -j ACCEPT"
        mfwd6_rule="-A MULLGATE-MFWD -i $TS_IF ! -o $WG_IF -j DROP"
        mark6_rules="-A MULLGATE-MARK -i $TS_IF -j MARK --set-mark $MARK"
        nat6_rules="-A MULLGATE-NAT -o $WG_IF -j MASQUERADE"
    fi
    ip6tables-restore --noflush <<EOF
*filter
:FORWARD DROP [0:0]
:MULLGATE-FWD - [0:0]
:MULLGATE-IN - [0:0]
:MULLGATE-OUT - [0:0]
${fwd6_accept}
-A MULLGATE-FWD -i $TS_IF -j REJECT --reject-with icmp6-adm-prohibited
-A MULLGATE-FWD -j DROP
-A MULLGATE-IN -i $TS_IF -p tcp --dport $UI_PORT -j DROP
-A MULLGATE-IN -i $WG_IF -m conntrack --ctstate RELATED,ESTABLISHED -j ACCEPT
-A MULLGATE-IN -i $WG_IF -j DROP
-A MULLGATE-OUT -m mark --mark $WG_FWMARK -j RETURN
-A MULLGATE-OUT -p udp --dport 53 ! -o $WG_IF -j REJECT
-A MULLGATE-OUT -p tcp --dport 53 ! -o $WG_IF -j REJECT
-A MULLGATE-OUT -p tcp --dport 853 ! -o $WG_IF -j REJECT
COMMIT
*mangle
:MULLGATE-MARK - [0:0]
:MULLGATE-MFWD - [0:0]
${mark6_rules}
${mfwd6_rule}
COMMIT
*nat
:MULLGATE-NAT - [0:0]
${nat6_rules}
COMMIT
EOF
    hook ip6tables filter FORWARD MULLGATE-FWD
    hook ip6tables filter INPUT MULLGATE-IN
    hook ip6tables filter OUTPUT MULLGATE-OUT
    hook ip6tables mangle PREROUTING MULLGATE-MARK
    hook ip6tables mangle FORWARD MULLGATE-MFWD
    hook ip6tables nat POSTROUTING MULLGATE-NAT
elif ! ipv6_disabled; then
    echo "FATAL: IPv6 is enabled but ip6tables is unusable; cannot deny IPv6 forwarding" >&2
    exit 1
fi

if [ "$v6" = 1 ]; then
    ip -6 route replace unreachable default table "$TABLE" metric 4096
    ip -6 route replace default dev "$WG_IF" table "$TABLE"
    while ip -6 rule del priority "$RULE_PRIO" 2>/dev/null; do :; done
    ip -6 rule add fwmark "$MARK" lookup "$TABLE" priority "$RULE_PRIO"
fi

# --- Resolver: container and exit-node DNS only via the tunnel ---------------
# tailscaled answers exit-node clients' DNS with the OS resolver, so this also
# covers tailnet clients using the exit node.
printf 'nameserver %s\n' "$DNS" >"$RESOLV_CONF"

if [ "$guard_only" = 1 ]; then
    echo "Fail-closed guard applied (IPv6 forwarding denied)."
    exit 0
fi

ip link show "$WG_IF" >/dev/null 2>&1 || { echo "FATAL: $WG_IF is not up" >&2; exit 1; }
wg set "$WG_IF" fwmark "$WG_FWMARK"
ip route replace default dev "$WG_IF" table "$TABLE"
ip route replace "$DNS/32" dev "$WG_IF"

if [ "$v6" = 1 ]; then
    echo "Routing rules applied (IPv4+IPv6 via $WG_IF, DNS $DNS)."
else
    echo "Routing rules applied (IPv4 via $WG_IF, IPv6 denied, DNS $DNS)."
fi
