# Mullgate

Run one Tailscale exit node through your own Mullvad subscription. Pick a
relay in the dashboard without changing the device selected in Tailscale.
Everyone using the node shares that location and may briefly lose connectivity
during a switch.

## Run locally

Use Docker Compose with Linux containers, `/dev/net/tun`, kernel WireGuard,
and support for iptables and policy routing. Do not use host networking,
privileged mode, or a shared Tailscale state directory.

1. Download a **dedicated** [Mullvad WireGuard config](https://mullvad.net/en/account/wireguard-config)
   with one peer and an IPv4 endpoint. Its city is the initial location.
   Only use a trusted config: `wg-quick` can execute shell hooks.
2. From this checkout, set up the secrets and start the container:

   ```sh
   umask 077
   mkdir -p secrets
   cp /path/to/your-mullvad.conf secrets/wg0.conf
   openssl rand -hex 24 >secrets/dashboard
   docker compose up -d --build
   docker compose logs -f mullgate
   ```

3. Open the Tailscale sign-in link in the logs privately. Approve **Use as exit node**
   for `mullgate` in [Machines](https://login.tailscale.com/admin/machines).
   Restrict exit-node access with your tailnet policy.
4. Open <http://127.0.0.1:8080> with username `admin` and the password in
   `secrets/dashboard`. For a remote server use an SSH tunnel or HTTPS proxy.
5. Select `mullgate` on a client. Check [Mullvad's connection test](https://mullvad.net/check)
   **on that client**, including DNS and IPv6, before and after a switch.
   Dashboard checks measure the container's tunnel, not the client's route.

## Operation

- The `identity` volume holds Tailscale state. The `tunnel` volume holds the
  private key and last saved location. Protect both. The input file seeds
  `wg0.conf` only on first start. To rotate keys, stop the service and replace
  the persistent config as well as the input file. Never share keys across nodes.
- Relay data comes from Mullvad. Favorites stay in the browser. The service
  changes peers on `wg0`, checks the handshake and Mullvad exit, then saves
  the config. On failure it tries to restore the previous peer. Repeated health
  failures trigger up to three alternate relays in the same city if available.
- The container routes forwarded client traffic through WireGuard, with firewall
  rules to block fallback. Its own Tailscale transport and relay catalog requests
  use the Docker uplink. The resolver depends on the tunnel; a cold start with
  an unreachable relay can require manually replacing the saved configuration.
  Custom client DNS or tailnet DNS policies may change what clients use.
- For unattended enrollment, mount an auth key as a secret and set
  `TS_AUTHKEY_FILE` to its path. Keep logs private.

## Authentik or another identity proxy

Remove `ports`, `MULLGATE_PASSWORD_FILE`, and the `dashboard` secret from
Compose. Connect the service to a trusted proxy network. Set `MULLGATE_PROXY_IP`
to the **exact, stable source IP** of the proxy. Use HTTPS and require login on
every path. The proxy must strip any client `X-Authentik-Username` and set it
from the authenticated identity. Only grant access to users allowed to change
the shared exit. Never let untrusted containers take over the proxy IP.
OIDC is handled by the proxy, not by Mullgate.

## Development

| Path | Contents |
| --- | --- |
| `cmd/mullgate/` | Dashboard server, relay switching and health monitor (Go) |
| `web/static/` | Dashboard page, embedded into the binary |
| `docker/` | Container entrypoint, routing and firewall rules, Tailscale startup |
| `tests/` | Tests for the `docker/` scripts, run against stubbed tools |

With [just](https://github.com/casey/just), `just check` runs the tests and
linters, and `just` lists the other recipes (`build`, `up`, `logs`, …).
Without it:

```sh
go test -race ./...
go vet ./...
shellcheck -s bash docker/*.sh tests/net_test.sh
node --check web/static/app.js
bash tests/net_test.sh
docker compose config -q
```

Based on [iamd3vil/mullvad-tailscale](https://git.simhadri.rocks/iamd3vil/mullvad-tailscale).
[MIT licensed](LICENSE). Not affiliated with Mullvad or Tailscale.
