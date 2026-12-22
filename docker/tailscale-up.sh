#!/bin/bash
set -euo pipefail

SOCK="${TS_SOCKET:-/var/run/tailscale/tailscaled.sock}"
RUN_DIR="${MULLGATE_RUN_DIR:-/run/mullgate}"

echo "Waiting for tailscaled..."
while [ ! -S "$SOCK" ]; do
    sleep 1
done

echo "tailscaled is ready, advertising exit node..."

# netfilter off: routing.sh owns every rule, so tailscaled cannot insert a
# FORWARD accept ahead of the guard. accept-dns off: keep the Mullvad resolver.
# --reset makes the run idempotent against prefs persisted in the state volume.
args=(--reset --advertise-exit-node --netfilter-mode=off --accept-dns=false)

# Auth keys go via file: so they never appear on the command line.
if [ -n "${TS_AUTHKEY_FILE:-}" ]; then
    if [ ! -r "$TS_AUTHKEY_FILE" ]; then
        echo "FATAL: TS_AUTHKEY_FILE=$TS_AUTHKEY_FILE is not readable" >&2
        exit 1
    fi
    args+=("--auth-key=file:$TS_AUTHKEY_FILE")
elif [ -n "${TS_AUTHKEY:-}" ]; then
    umask 077
    mkdir -p "$RUN_DIR"
    trap 'rm -f "$RUN_DIR/ts-authkey"' EXIT
    printf '%s' "$TS_AUTHKEY" >"$RUN_DIR/ts-authkey"
    args+=("--auth-key=file:$RUN_DIR/ts-authkey")
fi
if [ -n "${TS_HOSTNAME:-}" ]; then
    args+=(--hostname "$TS_HOSTNAME")
fi
if [ -n "${TS_LOGINSERVER:-}" ]; then
    args+=(--login-server "$TS_LOGINSERVER")
fi

tailscale up "${args[@]}"

# Prefs persist in the state volume; refuse to report success unless netfilter is off.
if ! tailscale debug prefs | grep -Eq '"NetfilterMode":[[:space:]]*0[,[:space:]]*$'; then
    echo "FATAL: tailscaled NetfilterMode is not off" >&2
    exit 1
fi

echo "Tailscale exit node advertised."
