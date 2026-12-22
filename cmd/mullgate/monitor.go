package main

import (
	"context"
	"log"
	"time"
)

// monitorState is owned by the Monitor goroutine.
type monitorState struct {
	failures      int
	cooldownUntil time.Time
}

// Monitor checks tunnel health periodically and, after repeated failures, fails over
// to another relay in the same city. It blocks; run it in its own goroutine.
func (h *Handlers) Monitor() {
	var st monitorState
	ticker := time.NewTicker(h.cfg.monitorInterval)
	defer ticker.Stop()
	for {
		h.monitorTick(context.Background(), &st)
		<-ticker.C
	}
}

func (h *Handlers) monitorTick(ctx context.Context, st *monitorState) {
	// A user-initiated switch owns the tunnel; check again next tick.
	if !h.switchMu.TryLock() {
		return
	}
	defer h.switchMu.Unlock()

	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()

	current, healthy := h.checkHealth(ctx)
	if healthy {
		st.failures = 0
		return
	}

	st.failures++
	log.Printf("Tunnel unhealthy (%d/%d consecutive)", st.failures, h.cfg.failThreshold)
	if st.failures < h.cfg.failThreshold || h.now().Before(st.cooldownUntil) {
		return
	}

	h.failover(ctx, current)
	st.failures = 0
	st.cooldownUntil = h.now().Add(h.cfg.failoverCooldown)
}

// checkHealth returns the current peer key and whether the tunnel passes traffic.
// A fresh handshake is healthy; a stale one is probed with a tunnel-bound Mullvad check.
func (h *Handlers) checkHealth(ctx context.Context) (string, bool) {
	peers, err := h.wgDump(ctx)
	if err != nil {
		log.Printf("Monitor: reading tunnel state: %v", err)
		return "", false
	}
	if len(peers) == 0 {
		log.Printf("Monitor: no peer configured on %s", h.cfg.iface)
		return "", false
	}
	cur := peers[0]

	if h.handshakeFresh(cur) {
		e := h.getExit()
		if e.PeerKey != cur.PublicKey || h.now().Sub(e.CheckedAt) >= h.cfg.exitTTL {
			if err := h.refreshExit(ctx, cur.PublicKey); err != nil {
				log.Printf("Monitor: exit check failed (handshake fresh, not failing over): %v", err)
			}
		}
		return cur.PublicKey, true
	}

	if err := h.refreshExit(ctx, cur.PublicKey); err != nil {
		log.Printf("Monitor: handshake stale and exit check failed: %v", err)
		return cur.PublicKey, false
	}
	return cur.PublicKey, true
}

// failover tries up to maxFailover other relays in the current relay's city.
// Each failed attempt is rolled back by switchTo, leaving the original peer in place.
func (h *Handlers) failover(ctx context.Context, currentKey string) {
	if _, err := h.cache.GetRelays(); err != nil {
		log.Printf("Failover skipped: relay list unavailable: %v", err)
		return
	}
	hostname, ok := h.cache.LookupPubKey(currentKey)
	if !ok {
		log.Printf("Failover skipped: current peer is not a known relay")
		return
	}
	candidates := h.cache.SameCityRelays(hostname)
	if len(candidates) > h.cfg.maxFailover {
		candidates = candidates[:h.cfg.maxFailover]
	}
	if len(candidates) == 0 {
		log.Printf("Failover skipped: no other relay in the city of %s", hostname)
		return
	}
	for _, r := range candidates {
		log.Printf("Failover: %s -> %s", hostname, r.Hostname)
		if _, err := h.switchTo(ctx, r); err != nil {
			log.Printf("Failover to %s failed: %v", r.Hostname, err)
			continue
		}
		log.Printf("Failover: now using %s", r.Hostname)
		return
	}
	log.Printf("Failover: all %d candidates failed; staying on %s for %s", len(candidates), hostname, h.cfg.failoverCooldown)
}
