FROM golang:1.24-alpine AS builder

WORKDIR /src
COPY go.mod ./
COPY *.go ./
COPY static/ static/

RUN CGO_ENABLED=0 go build -o /mullvad-switcher .

FROM alpine:3.21

RUN apk add --no-cache \
    wireguard-tools \
    iptables \
    ip6tables \
    iproute2 \
    bash \
    curl \
    supervisor

# Install Tailscale from official static tarball (auto-detect arch)
ARG TAILSCALE_VERSION=1.94.1
ARG TARGETARCH
RUN curl -fsSL "https://pkgs.tailscale.com/stable/tailscale_${TAILSCALE_VERSION}_${TARGETARCH}.tgz" \
    | tar xzf - -C /usr/local/bin --strip-components=1 \
        tailscale_${TAILSCALE_VERSION}_${TARGETARCH}/tailscaled \
        tailscale_${TAILSCALE_VERSION}_${TARGETARCH}/tailscale

WORKDIR /app

COPY --from=builder /mullvad-switcher /app/mullvad-switcher
COPY entrypoint.sh /app/entrypoint.sh
COPY routing.sh /app/routing.sh
COPY tailscale-up.sh /app/tailscale-up.sh
COPY supervisord.conf /etc/supervisord.conf

RUN chmod +x /app/entrypoint.sh /app/routing.sh /app/tailscale-up.sh /app/mullvad-switcher

ENTRYPOINT ["/app/entrypoint.sh"]
