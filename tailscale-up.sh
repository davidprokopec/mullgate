#!/bin/bash
set -e

# Wait for tailscaled socket to be ready
echo "Waiting for tailscaled..."
while [ ! -S /var/run/tailscale/tailscaled.sock ]; do
    sleep 1
done

echo "tailscaled is ready, advertising exit node..."

args=(--advertise-exit-node)
if [ -n "$TS_AUTHKEY" ]; then
    args+=(--authkey "$TS_AUTHKEY")
fi
if [ -n "$TS_HOSTNAME" ]; then
    args+=(--hostname "$TS_HOSTNAME")
fi
if [ -n "$TS_LOGINSERVER" ]; then
    args+=(--login-server "$TS_LOGINSERVER")
fi

tailscale up "${args[@]}"

echo "Tailscale exit node advertised."
