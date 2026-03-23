#!/bin/bash
set -e

# --- Cleanup previous rules (idempotent for re-runs on server switch) ---
iptables -t mangle -D PREROUTING -i tailscale0 -j MARK --set-mark 0x1 2>/dev/null || true
iptables -D FORWARD -i tailscale0 -o wg0 -j ACCEPT 2>/dev/null || true
iptables -D FORWARD -i wg0 -o tailscale0 -m state --state RELATED,ESTABLISHED -j ACCEPT 2>/dev/null || true
iptables -t nat -D POSTROUTING -o wg0 -j MASQUERADE 2>/dev/null || true
ip rule del fwmark 0x1 table 100 2>/dev/null || true

ip6tables -t mangle -D PREROUTING -i tailscale0 -j MARK --set-mark 0x1 2>/dev/null || true
ip6tables -D FORWARD -i tailscale0 -o wg0 -j ACCEPT 2>/dev/null || true
ip6tables -D FORWARD -i wg0 -o tailscale0 -m state --state RELATED,ESTABLISHED -j ACCEPT 2>/dev/null || true
ip6tables -t nat -D POSTROUTING -o wg0 -j MASQUERADE 2>/dev/null || true
ip -6 rule del fwmark 0x1 table 100 2>/dev/null || true

# --- Policy routing: send marked packets through wg0 ---
ip route replace default dev wg0 table 100
ip rule add fwmark 0x1 table 100

# --- Mark forwarded packets from tailscale0 ---
iptables -t mangle -A PREROUTING -i tailscale0 -j MARK --set-mark 0x1

# --- Allow forwarding and NAT ---
iptables -A FORWARD -i tailscale0 -o wg0 -j ACCEPT
iptables -A FORWARD -i wg0 -o tailscale0 -m state --state RELATED,ESTABLISHED -j ACCEPT
iptables -t nat -A POSTROUTING -o wg0 -j MASQUERADE

# --- IPv6 (best-effort, kernel may lack xt_MARK for ip6tables) ---
ip -6 route replace default dev wg0 table 100 2>/dev/null || true
ip -6 rule add fwmark 0x1 table 100 2>/dev/null || true
ip6tables -t mangle -A PREROUTING -i tailscale0 -j MARK --set-mark 0x1 2>/dev/null || true
ip6tables -A FORWARD -i tailscale0 -o wg0 -j ACCEPT 2>/dev/null || true
ip6tables -A FORWARD -i wg0 -o tailscale0 -m state --state RELATED,ESTABLISHED -j ACCEPT 2>/dev/null || true
ip6tables -t nat -A POSTROUTING -o wg0 -j MASQUERADE 2>/dev/null || true

echo "Routing rules applied."
