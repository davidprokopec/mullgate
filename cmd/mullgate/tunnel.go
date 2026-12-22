package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const mullvadCheckURL = "https://am.i.mullvad.net/json"

// runFunc runs an external command. stdin may carry secrets and must never be logged.
type runFunc func(ctx context.Context, stdin []byte, name string, args ...string) ([]byte, error)

func execRun(ctx context.Context, stdin []byte, name string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		sub := ""
		if len(args) > 0 {
			sub = " " + args[0]
		}
		return stdout.Bytes(), fmt.Errorf("%s%s: %v: %s", name, sub, err, strings.TrimSpace(stderr.String()))
	}
	return stdout.Bytes(), nil
}

type tunnelConfig struct {
	iface            string
	statsDir         string
	checkURL         string
	handshakeTimeout time.Duration
	pollInterval     time.Duration
	checkAttempts    int
	checkTimeout     time.Duration
	exitTTL          time.Duration
	handshakeStale   time.Duration
	defaultKeepalive string

	monitorInterval  time.Duration
	failThreshold    int
	maxFailover      int
	failoverCooldown time.Duration
}

func defaultTunnelConfig() tunnelConfig {
	return tunnelConfig{
		iface:            "wg0",
		statsDir:         "/sys/class/net",
		checkURL:         mullvadCheckURL,
		handshakeTimeout: 15 * time.Second,
		pollInterval:     500 * time.Millisecond,
		checkAttempts:    3,
		checkTimeout:     10 * time.Second,
		exitTTL:          5 * time.Minute,
		handshakeStale:   3 * time.Minute,
		defaultKeepalive: "25",
		monitorInterval:  30 * time.Second,
		failThreshold:    3,
		maxFailover:      3,
		failoverCooldown: 10 * time.Minute,
	}
}

// exitState is the last Mullvad check result observed through the tunnel.
type exitState struct {
	PeerKey   string
	IP        string
	Hostname  string
	Verified  bool
	CheckedAt time.Time
}

type mullvadCheck struct {
	IP         string `json:"ip"`
	MullvadIP  bool   `json:"mullvad_exit_ip"`
	ExitHost   string `json:"mullvad_exit_ip_hostname"`
	ServerType string `json:"mullvad_server_type"`
}

func (h *Handlers) wgDump(ctx context.Context) ([]LivePeer, error) {
	out, err := h.run(ctx, nil, "wg", "show", h.cfg.iface, "dump")
	if err != nil {
		return nil, err
	}
	return ParseWgDump(out)
}

// checkExit asks the Mullvad check service, bound to the tunnel interface, which exit we use.
func (h *Handlers) checkExit(ctx context.Context) (mullvadCheck, error) {
	secs := strconv.Itoa(int(h.cfg.checkTimeout / time.Second))
	out, err := h.run(ctx, nil, "curl", "-fsS", "--max-time", secs, "--max-filesize", "65536",
		"--interface", h.cfg.iface, h.cfg.checkURL)
	if err != nil {
		return mullvadCheck{}, err
	}
	var mc mullvadCheck
	if err := json.Unmarshal(out, &mc); err != nil {
		return mullvadCheck{}, fmt.Errorf("decoding Mullvad check: %w", err)
	}
	if _, err := netip.ParseAddr(mc.IP); err != nil {
		return mullvadCheck{}, fmt.Errorf("Mullvad check returned invalid IP")
	}
	if !mc.MullvadIP {
		return mc, fmt.Errorf("traffic via %s does not exit through Mullvad (ip %s)", h.cfg.iface, mc.IP)
	}
	return mc, nil
}

// verifyExit retries the Mullvad check and requires the reported exit relay to match want (when reported).
func (h *Handlers) verifyExit(ctx context.Context, want string) (mullvadCheck, error) {
	var lastErr error
	for i := 0; i < h.cfg.checkAttempts; i++ {
		if i > 0 && !h.sleep(ctx, h.cfg.pollInterval) {
			break
		}
		mc, err := h.checkExit(ctx)
		if err == nil && want != "" && mc.ExitHost != "" && mc.ExitHost != want {
			err = fmt.Errorf("exit relay is %s, expected %s", mc.ExitHost, want)
		}
		if err == nil {
			return mc, nil
		}
		lastErr = err
	}
	if lastErr == nil {
		lastErr = ctx.Err()
	}
	return mullvadCheck{}, lastErr
}

// waitHandshake polls until peer key has completed a handshake.
func (h *Handlers) waitHandshake(ctx context.Context, key string) error {
	deadline := h.now().Add(h.cfg.handshakeTimeout)
	for {
		peers, err := h.wgDump(ctx)
		if err == nil {
			for _, p := range peers {
				if p.PublicKey == key && p.LatestHandshake > 0 {
					return nil
				}
			}
		}
		if !h.now().Before(deadline) {
			return fmt.Errorf("no handshake with new peer within %s", h.cfg.handshakeTimeout)
		}
		if !h.sleep(ctx, h.cfg.pollInterval) {
			return ctx.Err()
		}
	}
}

// setPeers removes the given peers and configures add, in a single `wg set` call so
// the interface, its addresses and routes stay in place.
func (h *Handlers) setPeers(ctx context.Context, remove []string, add LivePeer) error {
	args := []string{"set", h.cfg.iface}
	for _, k := range remove {
		if k != add.PublicKey {
			args = append(args, "peer", k, "remove")
		}
	}
	args = append(args, "peer", add.PublicKey)
	var stdin []byte
	if add.PresharedKey != "" {
		args = append(args, "preshared-key", "/dev/stdin")
		stdin = []byte(add.PresharedKey + "\n")
	}
	if add.Endpoint != "" {
		args = append(args, "endpoint", add.Endpoint)
	}
	args = append(args, "allowed-ips", add.AllowedIPs)
	if add.PersistentKeepalive != "" {
		args = append(args, "persistent-keepalive", add.PersistentKeepalive)
	}
	_, err := h.run(ctx, stdin, "wg", args...)
	return err
}

type switchOutcome struct {
	Check      mullvadCheck
	RolledBack bool
}

// switchTo moves the tunnel to relay with a live peer swap, verifies the new exit,
// persists the config atomically, and restores the previous peer on any failure.
// The caller must hold h.switchMu.
func (h *Handlers) switchTo(ctx context.Context, relay Relay) (switchOutcome, error) {
	orig, err := os.ReadFile(h.confPath)
	if err != nil {
		return switchOutcome{}, fmt.Errorf("reading config: %w", err)
	}
	confPeer, err := ParsePeerConfig(orig)
	if err != nil {
		return switchOutcome{}, fmt.Errorf("parsing config: %w", err)
	}
	newConf, err := RewritePeerContent(orig, relay.PublicKey, relay.Endpoint())
	if err != nil {
		return switchOutcome{}, fmt.Errorf("preparing config: %w", err)
	}

	live, err := h.wgDump(ctx)
	if err != nil {
		return switchOutcome{}, fmt.Errorf("reading live tunnel state: %w", err)
	}

	next := LivePeer{
		PublicKey:           relay.PublicKey,
		Endpoint:            relay.Endpoint(),
		AllowedIPs:          confPeer.AllowedIPs,
		PersistentKeepalive: confPeer.PersistentKeepalive,
	}
	if len(live) > 0 {
		next.AllowedIPs = live[0].AllowedIPs
		next.PersistentKeepalive = live[0].PersistentKeepalive
	}
	if next.AllowedIPs == "" {
		next.AllowedIPs = "0.0.0.0/0,::/0"
	}
	if next.PersistentKeepalive == "" || next.PersistentKeepalive == "off" || next.PersistentKeepalive == "0" {
		next.PersistentKeepalive = h.cfg.defaultKeepalive
	}

	var oldKeys []string
	for _, p := range live {
		oldKeys = append(oldKeys, p.PublicKey)
	}

	if err := h.setPeers(ctx, oldKeys, next); err != nil {
		// wg set applies the whole change in one netlink message; still restore defensively.
		rbErr := h.restorePeers(ctx, live, relay.PublicKey)
		return switchOutcome{RolledBack: rbErr == nil}, joinRollback(fmt.Errorf("applying peer: %w", err), rbErr)
	}

	fail := func(cause error) (switchOutcome, error) {
		rbErr := h.restorePeers(ctx, live, relay.PublicKey)
		return switchOutcome{RolledBack: rbErr == nil}, joinRollback(cause, rbErr)
	}

	if err := h.waitHandshake(ctx, relay.PublicKey); err != nil {
		return fail(err)
	}
	mc, err := h.verifyExit(ctx, relay.Hostname)
	if err != nil {
		return fail(fmt.Errorf("verifying exit: %w", err))
	}
	if !bytes.Equal(orig, newConf) {
		if err := WriteFileAtomic(h.confPath, newConf, 0600); err != nil {
			return fail(fmt.Errorf("persisting config: %w", err))
		}
	}

	h.setExit(exitState{
		PeerKey:   relay.PublicKey,
		IP:        mc.IP,
		Hostname:  mc.ExitHost,
		Verified:  true,
		CheckedAt: h.now(),
	})
	return switchOutcome{Check: mc}, nil
}

// restorePeers reinstates the peers captured before a switch, removing the attempted one.
func (h *Handlers) restorePeers(ctx context.Context, prev []LivePeer, attempted string) error {
	// Use a fresh context so a cancelled request still gets rolled back.
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer cancel()
	if len(prev) == 0 {
		_, err := h.run(rctx, nil, "wg", "set", h.cfg.iface, "peer", attempted, "remove")
		return err
	}
	remove := []string{attempted}
	if err := h.setPeers(rctx, remove, prev[0]); err != nil {
		return err
	}
	for _, p := range prev[1:] {
		if err := h.setPeers(rctx, nil, p); err != nil {
			return err
		}
	}
	return nil
}

func joinRollback(cause, rbErr error) error {
	if rbErr != nil {
		log.Printf("CRITICAL: rollback failed: %v", rbErr)
		return errors.Join(cause, fmt.Errorf("rollback failed: %w", rbErr))
	}
	return cause
}

func (h *Handlers) setExit(e exitState) {
	h.exitMu.Lock()
	h.exit = e
	h.exitMu.Unlock()
}

func (h *Handlers) getExit() exitState {
	h.exitMu.Lock()
	defer h.exitMu.Unlock()
	return h.exit
}

// refreshExit runs a tunnel-bound Mullvad check for peerKey and records the result.
func (h *Handlers) refreshExit(ctx context.Context, peerKey string) error {
	mc, err := h.checkExit(ctx)
	e := exitState{PeerKey: peerKey, CheckedAt: h.now()}
	if err == nil {
		e.IP, e.Hostname, e.Verified = mc.IP, mc.ExitHost, true
	}
	h.setExit(e)
	return err
}

// refreshExitAsync starts a background exit check unless one is already running.
func (h *Handlers) refreshExitAsync(peerKey string) {
	if !h.exitRefreshing.CompareAndSwap(false, true) {
		return
	}
	go func() {
		defer h.exitRefreshing.Store(false)
		ctx, cancel := context.WithTimeout(context.Background(), h.cfg.checkTimeout+5*time.Second)
		defer cancel()
		if err := h.refreshExit(ctx, peerKey); err != nil {
			log.Printf("Exit check failed: %v", err)
		}
	}()
}

// interfaceCounters returns wg0 rx/tx byte counters. Interface statistics survive
// peer switches; per-peer transfer counters are the fallback.
func (h *Handlers) interfaceCounters(peers []LivePeer) (rx, tx uint64) {
	base := filepath.Join(h.cfg.statsDir, h.cfg.iface, "statistics")
	r, errR := readUint(filepath.Join(base, "rx_bytes"))
	t, errT := readUint(filepath.Join(base, "tx_bytes"))
	if errR == nil && errT == nil {
		return r, t
	}
	for _, p := range peers {
		rx += p.RxBytes
		tx += p.TxBytes
	}
	return rx, tx
}

func readUint(path string) (uint64, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0, err
	}
	return strconv.ParseUint(strings.TrimSpace(string(b)), 10, 64)
}

func (h *Handlers) handshakeFresh(p LivePeer) bool {
	if p.LatestHandshake <= 0 {
		return false
	}
	return h.now().Sub(time.Unix(p.LatestHandshake, 0)) < h.cfg.handshakeStale
}

func sleepCtx(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}
