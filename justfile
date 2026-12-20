image := "mullgate:local"

# List recipes
default:
    @just --list

# Run every check CI runs, except the image builds
check: test lint
    docker compose config -q

# Go race tests and the stubbed network script tests
test:
    go test -race -count=1 ./...
    bash tests/net_test.sh

# Static analysis for Go, shell and the dashboard script
lint:
    go vet ./...
    shellcheck -s bash entrypoint.sh routing.sh tailscale-up.sh tests/net_test.sh
    node --check static/app.js

# Build the image for the host architecture
build:
    docker build -t {{image}} .

# Build amd64 and arm64 without loading them, as CI does
build-multiarch:
    docker buildx build --platform linux/amd64,linux/arm64 .

# Start the exit node from compose.yaml (needs ./secrets, see README)
up:
    docker compose up -d --build

# Stop the exit node; volumes keep the Tailscale identity and saved location
down:
    docker compose down

# Follow container logs (they include the Tailscale sign-in link on first start)
logs:
    docker compose logs -f mullgate
