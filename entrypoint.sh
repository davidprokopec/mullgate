#!/bin/bash
set -e

echo "Starting WireGuard..."
wg-quick up wg0

echo "Setting up routing..."
/app/routing.sh

echo "Starting supervisord..."
exec supervisord -c /etc/supervisord.conf
