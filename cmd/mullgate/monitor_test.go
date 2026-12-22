package main

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"
)

// breakCurrent makes the current peer's handshake stale and its traffic fail.
func breakCurrent(env *testEnv) {
	env.fake.mu.Lock()
	env.fake.peers[0].LatestHandshake = env.clock.Now().Add(-10 * time.Minute).Unix()
	env.fake.dead[env.fake.peers[0].PublicKey] = true
	env.fake.mu.Unlock()
}

func countSets(env *testEnv) int {
	env.fake.mu.Lock()
	defer env.fake.mu.Unlock()
	return len(env.fake.wgSets)
}

func TestMonitorHealthyDoesNothing(t *testing.T) {
	env := newTestEnv(t)
	var st monitorState
	for i := 0; i < 5; i++ {
		env.h.monitorTick(context.Background(), &st)
	}
	if countSets(env) != 0 || st.failures != 0 {
		t.Fatalf("healthy tunnel touched: sets=%d failures=%d", countSets(env), st.failures)
	}
	if e := env.h.getExit(); !e.Verified || e.PeerKey != testKey(1) {
		t.Errorf("exit not recorded: %+v", e)
	}
}

func TestMonitorStaleHandshakeButTrafficOKIsHealthy(t *testing.T) {
	env := newTestEnv(t)
	env.fake.peers[0].LatestHandshake = env.clock.Now().Add(-10 * time.Minute).Unix()
	var st monitorState
	for i := 0; i < 5; i++ {
		env.h.monitorTick(context.Background(), &st)
	}
	if countSets(env) != 0 {
		t.Fatal("failover despite working traffic")
	}
}

func TestMonitorFailsOverWithinSameCityAfterThreshold(t *testing.T) {
	env := newTestEnv(t)
	breakCurrent(env)
	var st monitorState

	for i := 0; i < env.h.cfg.failThreshold-1; i++ {
		env.h.monitorTick(context.Background(), &st)
	}
	if countSets(env) != 0 {
		t.Fatal("failover before threshold")
	}
	env.h.monitorTick(context.Background(), &st)

	keys := env.fake.peerKeys()
	if len(keys) != 1 || keys[0] != testKey(2) {
		t.Fatalf("expected failover to se-got-wg-002, live peers %v", keys)
	}
	conf, _ := os.ReadFile(env.conf)
	if pc, _ := ParsePeerConfig(conf); pc.PublicKey != testKey(2) {
		t.Errorf("failover not persisted")
	}
	if st.failures != 0 || !st.cooldownUntil.After(env.clock.Now()) {
		t.Errorf("state after failover %+v", st)
	}
}

func TestMonitorFailoverIsBoundedAndRollsBack(t *testing.T) {
	env := newTestEnv(t)
	orig, _ := os.ReadFile(env.conf)
	breakCurrent(env)
	env.fake.dead[testKey(2)] = true
	env.fake.dead[testKey(3)] = true
	env.h.cfg.maxFailover = 1
	var st monitorState

	for i := 0; i < env.h.cfg.failThreshold; i++ {
		env.h.monitorTick(context.Background(), &st)
	}
	var tried []string
	for _, s := range env.fake.wgSets {
		joined := strings.Join(s, " ")
		for _, k := range []string{testKey(2), testKey(3), testKey(4)} {
			if strings.Contains(joined, "remove peer "+k) {
				tried = append(tried, k)
			}
		}
	}
	if len(tried) != 1 || tried[0] != testKey(2) {
		t.Fatalf("expected one same-city attempt (wg-002), got %v", tried)
	}
	if keys := env.fake.peerKeys(); len(keys) != 1 || keys[0] != testKey(1) {
		t.Errorf("original peer not restored: %v", keys)
	}
	if conf, _ := os.ReadFile(env.conf); string(conf) != string(orig) {
		t.Error("config changed after failed failover")
	}

	// Cooldown: further failures do not trigger new attempts.
	before := countSets(env)
	for i := 0; i < env.h.cfg.failThreshold*2; i++ {
		env.h.monitorTick(context.Background(), &st)
	}
	if countSets(env) != before {
		t.Error("failover retried during cooldown")
	}

	env.clock.Advance(env.h.cfg.failoverCooldown)
	env.h.monitorTick(context.Background(), &st)
	if countSets(env) == before {
		t.Error("failover not retried after cooldown")
	}
}

func TestMonitorSkipsWhileSwitchInProgress(t *testing.T) {
	env := newTestEnv(t)
	breakCurrent(env)
	env.h.switchMu.Lock()
	var st monitorState
	for i := 0; i < 5; i++ {
		env.h.monitorTick(context.Background(), &st)
	}
	env.h.switchMu.Unlock()
	if st.failures != 0 || len(env.fake.calls) != 0 {
		t.Fatalf("monitor ran during switch: %+v %v", st, env.fake.calls)
	}
}

func TestMonitorNoSameCityAlternative(t *testing.T) {
	env := newTestEnv(t)
	cat := testCatalog()
	env.fake.peers[0].PublicKey = cat[3].PublicKey // de-fra-wg-001, alone in its city
	breakCurrent(env)
	var st monitorState
	for i := 0; i < env.h.cfg.failThreshold; i++ {
		env.h.monitorTick(context.Background(), &st)
	}
	if countSets(env) != 0 {
		t.Fatalf("switched to another city: %v", env.fake.wgSets)
	}
}
