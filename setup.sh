#!/bin/bash
set -euo pipefail

# ============================================================================
# Tailscale Exit Node with Mullvad WireGuard Chaining
# Ubuntu 24.04
# ============================================================================
# Traffic flow: Tailscale clients -> This server -> Mullvad -> Internet
# ============================================================================

# Colors for output
RED='\033[0;31m'
GREEN='\033[0;32m'
YELLOW='\033[1;33m'
NC='\033[0m'

log() { echo -e "${GREEN}[+]${NC} $1"; }
warn() { echo -e "${YELLOW}[!]${NC} $1"; }
err() { echo -e "${RED}[ERROR]${NC} $1"; exit 1; }

# Check root
[[ $EUID -ne 0 ]] && err "Run as root"

# ============================================================================
# CONFIGURATION - MODIFY THESE
# ============================================================================
MULLVAD_CONF="/etc/wireguard/wg0.conf"
ROUTING_TABLE_ID=100
ROUTING_TABLE_NAME="mullvad"
FWMARK=0x1

# ============================================================================
# Step 1: Install required packages
# ============================================================================
install_packages() {
    log "Installing packages..."
    apt update
    apt install -y wireguard wireguard-tools iptables-persistent curl

    # Install Tailscale
    if ! command -v tailscale &>/dev/null; then
        log "Installing Tailscale..."
        curl -fsSL https://tailscale.com/install.sh | sh
    fi
}

# ============================================================================
# Step 2: Enable IP forwarding (persistent)
# ============================================================================
enable_ip_forwarding() {
    log "Enabling IP forwarding..."

    cat > /etc/sysctl.d/99-tailscale-mullvad.conf << 'EOF'
# Enable IP forwarding for Tailscale exit node
net.ipv4.ip_forward = 1
net.ipv6.conf.all.forwarding = 1

# Recommended for WireGuard performance
net.core.rmem_max = 2500000
net.core.wmem_max = 2500000
EOF

    sysctl --system
}

# ============================================================================
# Step 3: Set up custom routing table for Mullvad
# ============================================================================
setup_routing_table() {
    log "Setting up routing table..."

    # Add custom routing table if not exists
    if ! grep -q "^${ROUTING_TABLE_ID}.*${ROUTING_TABLE_NAME}" /etc/iproute2/rt_tables; then
        echo "${ROUTING_TABLE_ID} ${ROUTING_TABLE_NAME}" >> /etc/iproute2/rt_tables
    fi
}

# ============================================================================
# Step 4: Create Mullvad WireGuard config
# Download your config from Mullvad and place at /etc/wireguard/wg0.conf
# This function modifies it for our routing setup
# ============================================================================
setup_mullvad_config() {
    log "Setting up Mullvad WireGuard config..."

    if [[ ! -f "$MULLVAD_CONF" ]]; then
        warn "Mullvad config not found at $MULLVAD_CONF"
        warn "Download from https://mullvad.net/en/account/wireguard-config"
        warn "Place it at $MULLVAD_CONF and re-run this script"
        return 1
    fi

    # Backup original
    cp "$MULLVAD_CONF" "${MULLVAD_CONF}.original" 2>/dev/null || true

    # Remove any existing PostUp/PostDown (we'll handle routing ourselves)
    # Also remove AllowedIPs = 0.0.0.0/0 route - we use policy routing instead
    sed -i '/^PostUp/d; /^PostDown/d' "$MULLVAD_CONF"

    # Check if Table directive exists, add if not
    if ! grep -q "^Table" "$MULLVAD_CONF"; then
        # Add Table = off to prevent wg-quick from adding default routes
        sed -i '/^\[Interface\]/a Table = off' "$MULLVAD_CONF"
    fi

    log "Mullvad config prepared (Table = off to use policy routing)"
}

# ============================================================================
# Step 5: Create routing and iptables setup script
# This runs when wg0 comes up
# ============================================================================
create_routing_scripts() {
    log "Creating routing scripts..."

    # Script to set up routing when Mullvad comes up
    cat > /usr/local/bin/mullvad-routing-up.sh << 'SCRIPT'
#!/bin/bash
set -e

ROUTING_TABLE="mullvad"
FWMARK=0x1
WG_INTERFACE="wg0"
TS_INTERFACE="tailscale0"

# Get the WireGuard endpoint IP (Mullvad server)
WG_ENDPOINT=$(wg show "$WG_INTERFACE" endpoints | awk '{print $2}' | cut -d: -f1)
# Get default gateway and interface
DEFAULT_GW=$(ip route show default | awk '/default/ {print $3; exit}')
DEFAULT_IF=$(ip route show default | awk '/default/ {print $5; exit}')
DEFAULT_GW6=$(ip -6 route show default | awk '/default/ {print $3; exit}')

echo "[+] WG Endpoint: $WG_ENDPOINT, Default GW: $DEFAULT_GW, Default IF: $DEFAULT_IF"
echo "[+] IPv6 Default GW: ${DEFAULT_GW6:-none}"

# Ensure Mullvad endpoint is reachable via normal route (not through tunnel)
ip route add "$WG_ENDPOINT" via "$DEFAULT_GW" dev "$DEFAULT_IF" 2>/dev/null || true

# ============================================================================
# IPv4 Routing
# ============================================================================
ip route add default dev "$WG_INTERFACE" table "$ROUTING_TABLE"
ip rule add fwmark "$FWMARK" table "$ROUTING_TABLE" priority 100 2>/dev/null || true

# iptables: Mark packets from Tailscale for policy routing
iptables -t mangle -F PREROUTING 2>/dev/null || true
iptables -t mangle -A PREROUTING -i "$TS_INTERFACE" -j MARK --set-mark "$FWMARK"

# NAT: Masquerade traffic going out wg0
iptables -t nat -F POSTROUTING 2>/dev/null || true
iptables -t nat -A POSTROUTING -o "$WG_INTERFACE" -j MASQUERADE

# Allow forwarding between tailscale0 and wg0
iptables -F FORWARD 2>/dev/null || true
iptables -A FORWARD -i "$TS_INTERFACE" -o "$WG_INTERFACE" -j ACCEPT
iptables -A FORWARD -i "$WG_INTERFACE" -o "$TS_INTERFACE" -m state --state RELATED,ESTABLISHED -j ACCEPT
iptables -A FORWARD -i "$TS_INTERFACE" -o "$DEFAULT_IF" -j ACCEPT
iptables -A FORWARD -i "$DEFAULT_IF" -o "$TS_INTERFACE" -m state --state RELATED,ESTABLISHED -j ACCEPT

echo "[+] IPv4 routing configured"

# ============================================================================
# IPv6 Routing (if wg0 has IPv6)
# ============================================================================
WG_IPV6=$(ip -6 addr show dev "$WG_INTERFACE" 2>/dev/null | grep -oP 'inet6 \K[^/]+' | grep -v '^fe80' | head -1)

if [[ -n "$WG_IPV6" ]]; then
    echo "[+] wg0 has IPv6: $WG_IPV6 - configuring IPv6 routing"

    # IPv6 default route via wg0 in mullvad table
    ip -6 route add default dev "$WG_INTERFACE" table "$ROUTING_TABLE" 2>/dev/null || true
    ip -6 rule add fwmark "$FWMARK" table "$ROUTING_TABLE" priority 100 2>/dev/null || true

    # ip6tables: Mark packets from Tailscale
    ip6tables -t mangle -F PREROUTING 2>/dev/null || true
    ip6tables -t mangle -A PREROUTING -i "$TS_INTERFACE" -j MARK --set-mark "$FWMARK"

    # NAT66: Masquerade IPv6 traffic going out wg0
    ip6tables -t nat -F POSTROUTING 2>/dev/null || true
    ip6tables -t nat -A POSTROUTING -o "$WG_INTERFACE" -j MASQUERADE

    # Allow IPv6 forwarding between tailscale0 and wg0
    ip6tables -F FORWARD 2>/dev/null || true
    ip6tables -A FORWARD -i "$TS_INTERFACE" -o "$WG_INTERFACE" -j ACCEPT
    ip6tables -A FORWARD -i "$WG_INTERFACE" -o "$TS_INTERFACE" -m state --state RELATED,ESTABLISHED -j ACCEPT
    ip6tables -A FORWARD -i "$TS_INTERFACE" -o "$DEFAULT_IF" -j ACCEPT
    ip6tables -A FORWARD -i "$DEFAULT_IF" -o "$TS_INTERFACE" -m state --state RELATED,ESTABLISHED -j ACCEPT

    echo "[+] IPv6 routing configured"
else
    echo "[!] No IPv6 on wg0 - skipping IPv6 setup"
fi

echo "[+] Routing and iptables configured for Tailscale->Mullvad"
SCRIPT

    # Script to clean up when Mullvad goes down
    cat > /usr/local/bin/mullvad-routing-down.sh << 'SCRIPT'
#!/bin/bash
ROUTING_TABLE="mullvad"
FWMARK=0x1

# IPv4 cleanup
ip rule del fwmark "$FWMARK" table "$ROUTING_TABLE" 2>/dev/null || true
ip route flush table "$ROUTING_TABLE" 2>/dev/null || true
iptables -t mangle -F PREROUTING 2>/dev/null || true
iptables -t nat -F POSTROUTING 2>/dev/null || true
iptables -F FORWARD 2>/dev/null || true

# IPv6 cleanup
ip -6 rule del fwmark "$FWMARK" table "$ROUTING_TABLE" 2>/dev/null || true
ip -6 route flush table "$ROUTING_TABLE" 2>/dev/null || true
ip6tables -t mangle -F PREROUTING 2>/dev/null || true
ip6tables -t nat -F POSTROUTING 2>/dev/null || true
ip6tables -F FORWARD 2>/dev/null || true

echo "[+] IPv4 and IPv6 routing cleaned up"
SCRIPT

    chmod +x /usr/local/bin/mullvad-routing-up.sh
    chmod +x /usr/local/bin/mullvad-routing-down.sh
}

# ============================================================================
# Step 6: Create systemd service for proper ordering
# ============================================================================
create_systemd_service() {
    log "Creating systemd service..."

    cat > /etc/systemd/system/mullvad-exit-node.service << 'EOF'
[Unit]
Description=Mullvad Exit Node Routing
After=wg-quick@wg0.service tailscaled.service
Requires=wg-quick@wg0.service
Wants=tailscaled.service

[Service]
Type=oneshot
RemainAfterExit=yes
ExecStart=/usr/local/bin/mullvad-routing-up.sh
ExecStop=/usr/local/bin/mullvad-routing-down.sh

[Install]
WantedBy=multi-user.target
EOF

    systemctl daemon-reload
}

# ============================================================================
# Step 7: Configure Tailscale as exit node
# ============================================================================
configure_tailscale() {
    log "Configuring Tailscale..."

    # Start tailscaled if not running
    systemctl enable --now tailscaled

    # Check if already logged in
    if ! tailscale status &>/dev/null; then
        warn "Tailscale not logged in. Run: tailscale up --advertise-exit-node"
        warn "Then approve the exit node in Tailscale admin console"
    else
        log "Advertising as exit node..."
        tailscale set --advertise-exit-node
        warn "Remember to approve the exit node in Tailscale admin console!"
    fi
}

# ============================================================================
# Step 8: Start everything
# ============================================================================
start_services() {
    log "Starting services..."

    # Enable and start WireGuard
    systemctl enable wg-quick@wg0
    systemctl start wg-quick@wg0 || warn "Failed to start wg0 - check config"

    # Start our routing service
    systemctl enable mullvad-exit-node
    systemctl start mullvad-exit-node || warn "Failed to start routing service"

    # Restart Tailscale to pick up changes
    systemctl restart tailscaled
    sleep 2
    tailscale set --advertise-exit-node
}

# ============================================================================
# Verification
# ============================================================================
verify_setup() {
    log "Verifying setup..."
    echo ""

    echo "=== WireGuard Status ==="
    wg show wg0 2>/dev/null || echo "wg0 not up"
    echo ""

    echo "=== Tailscale Status ==="
    tailscale status 2>/dev/null || echo "Tailscale not connected"
    echo ""

    echo "=== IP Rules ==="
    ip rule list | grep -E "fwmark|mullvad" || echo "No custom rules"
    echo ""

    echo "=== Mullvad Routing Table ==="
    ip route show table mullvad 2>/dev/null || echo "Table empty or not exists"
    echo ""

    echo "=== iptables Mangle ==="
    iptables -t mangle -L PREROUTING -n -v 2>/dev/null | head -5
    echo ""

    echo "=== iptables NAT ==="
    iptables -t nat -L POSTROUTING -n -v 2>/dev/null | head -5
    echo ""

    echo "=== External IP (via Mullvad) ==="
    # This checks what IP the server itself exits from
    curl -s --interface wg0 https://am.i.mullvad.net/ip 2>/dev/null || echo "Cannot reach Mullvad check"
}

# ============================================================================
# Main
# ============================================================================
main() {
    echo "========================================"
    echo "Tailscale Exit Node + Mullvad Setup"
    echo "========================================"
    echo ""

    install_packages
    enable_ip_forwarding
    setup_routing_table
    setup_mullvad_config || exit 1
    create_routing_scripts
    create_systemd_service
    configure_tailscale
    start_services

    echo ""
    log "Setup complete!"
    echo ""
    verify_setup

    echo ""
    echo "========================================"
    echo "NEXT STEPS:"
    echo "========================================"
    echo "1. If not logged in: tailscale up --advertise-exit-node"
    echo "2. Approve exit node in Tailscale admin: https://login.tailscale.com/admin/machines"
    echo "3. On client: tailscale set --exit-node=<this-machine-name>"
    echo "4. Verify on client: curl https://am.i.mullvad.net/ip"
    echo "========================================"
}

# Run with: sudo ./setup.sh
# Or specific functions: sudo ./setup.sh verify
case "${1:-}" in
    verify) verify_setup ;;
    start) start_services ;;
    stop)
        systemctl stop mullvad-exit-node
        systemctl stop wg-quick@wg0
        ;;
    *) main ;;
esac
