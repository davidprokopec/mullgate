#!/bin/bash
set -euo pipefail

WG_CONF="${WG_CONF:-/etc/wireguard/wg0.conf}"
WG_SECRET="${WG_SECRET:-/run/secrets/wg0.conf}"
RUN_DIR="${MULLGATE_RUN_DIR:-/run/mullgate}"
ROUTING="${ROUTING_SCRIPT:-/app/routing.sh}"

umask 077
mkdir -p "$(dirname "$WG_CONF")" "$RUN_DIR"

# The persistent config is the switcher's source of truth; seed it once from the secret.
if [ ! -s "$WG_CONF" ]; then
    if [ ! -s "$WG_SECRET" ]; then
        echo "FATAL: neither $WG_CONF nor $WG_SECRET exists" >&2
        exit 1
    fi
    echo "Initialising $WG_CONF from $WG_SECRET"
    cp "$WG_SECRET" "$WG_CONF"
fi
chmod 600 "$WG_CONF"

# Fail-closed guard first: nothing may forward or resolve outside wg0 from here on.
echo "Applying fail-closed guard..."
"$ROUTING" --guard-only

# wg-quick needs resolvconf for DNS= and would install routes unless Table=off,
# so bring the interface up from a sanitised copy; routing.sh owns DNS and routes.
# IPv6 addresses are dropped when the namespace has IPv6 disabled (Docker default),
# otherwise wg-quick fails; routing.sh then denies IPv6 forwarding.
echo "Starting WireGuard..."
keep_v6=0
if [ "$(cat "${PROC_SYS:-/proc/sys}/net/ipv6/conf/all/disable_ipv6" 2>/dev/null || echo 1)" = "0" ]; then
    keep_v6=1
fi
awk -v keep_v6="$keep_v6" '
    /^[ \t]*(DNS|Table)[ \t]*=/ { next }
    /^[ \t]*Address[ \t]*=/ && keep_v6 == 0 {
        sub(/^[^=]*=[ \t]*/, "")
        n = split($0, a, /[ \t]*,[ \t]*/)
        out = ""
        for (i = 1; i <= n; i++) if (a[i] !~ /:/ && a[i] != "") out = out (out == "" ? "" : ",") a[i]
        print "Address = " out
        next
    }
    { print }
    /^[ \t]*\[Interface\][ \t]*$/ { print "Table = off" }
' "$WG_CONF" > "$RUN_DIR/wg0.conf"
wg-quick down "$RUN_DIR/wg0.conf" 2>/dev/null || true
wg-quick up "$RUN_DIR/wg0.conf"

echo "Setting up routing..."
"$ROUTING"

echo "Starting supervisord..."
exec supervisord -c /etc/supervisord.conf
