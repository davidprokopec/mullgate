package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func doSwitch(t *testing.T, h *Handlers, body string) (*httptest.ResponseRecorder, SwitchResponse) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/switch", strings.NewReader(body))
	rec := httptest.NewRecorder()
	h.HandleSwitch(rec, req)
	var resp SwitchResponse
	json.Unmarshal(rec.Body.Bytes(), &resp)
	return rec, resp
}

func doStatus(t *testing.T, h *Handlers) StatusResponse {
	t.Helper()
	rec := httptest.NewRecorder()
	h.HandleStatus(rec, httptest.NewRequest(http.MethodGet, "/api/status", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status code %d: %s", rec.Code, rec.Body)
	}
	var s StatusResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &s); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{`"public_ip"`, `"rx_bytes"`, `"tx_bytes"`} {
		if !strings.Contains(rec.Body.String(), k) {
			t.Errorf("status JSON missing %s: %s", k, rec.Body)
		}
	}
	return s
}

func TestSwitchLivePeerSwapVerifiesAndPersists(t *testing.T) {
	env := newTestEnv(t)
	target := testCatalog()[3] // de-fra-wg-001

	rec, resp := doSwitch(t, env.h, `{"hostname":"de-fra-wg-001"}`)
	if rec.Code != http.StatusOK || !resp.Success {
		t.Fatalf("switch failed: %d %s", rec.Code, rec.Body)
	}
	if resp.PublicIP == "" || resp.Country != "DEland" {
		t.Errorf("unexpected response %+v", resp)
	}

	if len(env.fake.wgSets) != 1 {
		t.Fatalf("expected exactly one wg set, got %v", env.fake.wgSets)
	}
	set := strings.Join(env.fake.wgSets[0], " ")
	wantSet := "set wg0 peer " + testKey(1) + " remove peer " + target.PublicKey +
		" endpoint " + target.IPv4Addr + ":51820 allowed-ips 0.0.0.0/0,::/0 persistent-keepalive 25"
	if set != wantSet {
		t.Errorf("wg set args\n got: %s\nwant: %s", set, wantSet)
	}
	for _, c := range env.fake.calls {
		if strings.Contains(c, "wg-quick") || strings.Contains(c, "routing") {
			t.Errorf("unexpected interface teardown/routing call: %s", c)
		}
		if strings.HasPrefix(c, "curl") && !strings.Contains(c, "--interface wg0") {
			t.Errorf("exit check not bound to wg0: %s", c)
		}
	}
	if keys := env.fake.peerKeys(); len(keys) != 1 || keys[0] != target.PublicKey {
		t.Errorf("live peers = %v", keys)
	}

	conf, _ := os.ReadFile(env.conf)
	pc, err := ParsePeerConfig(conf)
	if err != nil || pc.PublicKey != target.PublicKey || pc.Endpoint != target.IPv4Addr+":51820" {
		t.Errorf("config not persisted: %+v %v\n%s", pc, err, conf)
	}
	if !strings.Contains(string(conf), "PrivateKey = ") || !strings.Contains(string(conf), "DNS = 10.64.0.1") {
		t.Errorf("interface section lost:\n%s", conf)
	}

	s := doStatus(t, env.h)
	if s.Hostname != "de-fra-wg-001" || !s.Connected || s.PublicIP != resp.PublicIP {
		t.Errorf("status after switch = %+v", s)
	}
}

func assertRolledBack(t *testing.T, env *testEnv, origConf []byte) {
	t.Helper()
	if keys := env.fake.peerKeys(); len(keys) != 1 || keys[0] != testKey(1) {
		t.Errorf("live peers after rollback = %v, want original", keys)
	}
	env.fake.mu.Lock()
	p := env.fake.peers[0]
	env.fake.mu.Unlock()
	if p.Endpoint != testCatalog()[0].IPv4Addr+":51820" || p.AllowedIPs != "0.0.0.0/0,::/0" || p.PersistentKeepalive != "25" {
		t.Errorf("original peer settings not restored: %+v", p)
	}
	if conf, _ := os.ReadFile(env.conf); string(conf) != string(origConf) {
		t.Errorf("config changed despite failure:\n%s", conf)
	}
}

func TestSwitchRollsBackWhenNoHandshake(t *testing.T) {
	env := newTestEnv(t)
	orig, _ := os.ReadFile(env.conf)
	env.fake.dead[testKey(4)] = true

	rec, resp := doSwitch(t, env.h, `{"hostname":"de-fra-wg-001"}`)
	if rec.Code != http.StatusBadGateway || resp.Success || !resp.RolledBack {
		t.Fatalf("want rolled-back failure, got %d %s", rec.Code, rec.Body)
	}
	assertRolledBack(t, env, orig)
}

func TestSwitchRollsBackOnExitMismatch(t *testing.T) {
	env := newTestEnv(t)
	orig, _ := os.ReadFile(env.conf)
	env.fake.wrongExit[testKey(4)] = "nl-ams-wg-001"

	rec, resp := doSwitch(t, env.h, `{"hostname":"de-fra-wg-001"}`)
	if rec.Code != http.StatusBadGateway || !resp.RolledBack || !strings.Contains(resp.Error, "expected de-fra-wg-001") {
		t.Fatalf("want mismatch rollback, got %d %s", rec.Code, rec.Body)
	}
	assertRolledBack(t, env, orig)
}

func TestSwitchRollsBackWhenNotMullvadExit(t *testing.T) {
	env := newTestEnv(t)
	orig, _ := os.ReadFile(env.conf)
	env.fake.notMullvad = true

	rec, resp := doSwitch(t, env.h, `{"hostname":"de-fra-wg-001"}`)
	if rec.Code != http.StatusBadGateway || !resp.RolledBack {
		t.Fatalf("want rollback, got %d %s", rec.Code, rec.Body)
	}
	assertRolledBack(t, env, orig)
}

func TestSwitchRollsBackWhenPersistFails(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
	env := newTestEnv(t)
	orig, _ := os.ReadFile(env.conf)
	dir := filepath.Dir(env.conf)
	os.Chmod(dir, 0500)
	defer os.Chmod(dir, 0700)

	rec, resp := doSwitch(t, env.h, `{"hostname":"de-fra-wg-001"}`)
	if rec.Code != http.StatusBadGateway || !resp.RolledBack || !strings.Contains(resp.Error, "persisting config") {
		t.Fatalf("want persist rollback, got %d %s", rec.Code, rec.Body)
	}
	assertRolledBack(t, env, orig)
}

func TestSwitchRestoresPresharedKeyViaStdin(t *testing.T) {
	env := newTestEnv(t)
	env.fake.peers[0].PresharedKey = "PSKSECRET"
	env.fake.dead[testKey(4)] = true

	doSwitch(t, env.h, `{"hostname":"de-fra-wg-001"}`)
	last := len(env.fake.wgSets) - 1
	args := strings.Join(env.fake.wgSets[last], " ")
	if strings.Contains(args, "PSKSECRET") || !strings.Contains(args, "preshared-key /dev/stdin") {
		t.Errorf("rollback args leak or miss PSK: %s", args)
	}
	if string(env.fake.stdins[last]) != "PSKSECRET\n" {
		t.Errorf("PSK not passed on stdin")
	}
}

func TestSwitchRequestValidation(t *testing.T) {
	env := newTestEnv(t)
	cases := []struct {
		body string
		code int
	}{
		{`{`, http.StatusBadRequest},
		{`{"hostname":""}`, http.StatusBadRequest},
		{`{"hostname":"xx-nope-wg-001"}`, http.StatusBadRequest},
		{`{"hostname":"de-fra-wg-001","extra":1}`, http.StatusBadRequest},
		{`{"hostname":"` + strings.Repeat("a", 2000) + `"}`, http.StatusBadRequest},
	}
	for _, c := range cases {
		rec, _ := doSwitch(t, env.h, c.body)
		if rec.Code != c.code {
			t.Errorf("body %.40q: code %d, want %d", c.body, rec.Code, c.code)
		}
	}
	if len(env.fake.wgSets) != 0 {
		t.Errorf("invalid requests touched the tunnel: %v", env.fake.wgSets)
	}

	rec := httptest.NewRecorder()
	env.h.HandleSwitch(rec, httptest.NewRequest(http.MethodGet, "/api/switch", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET code %d", rec.Code)
	}

	env.h.switchMu.Lock()
	rec, _ = doSwitch(t, env.h, `{"hostname":"de-fra-wg-001"}`)
	env.h.switchMu.Unlock()
	if rec.Code != http.StatusConflict {
		t.Errorf("concurrent switch code %d", rec.Code)
	}
}

func TestStatusCountersAndUnverifiedIP(t *testing.T) {
	env := newTestEnv(t)
	env.fake.notMullvad = true

	// No sysfs stats: falls back to per-peer transfer counters; IP hidden until verified.
	env.h.refreshExit(context.Background(), testKey(1))
	s := doStatus(t, env.h)
	if s.Hostname != "se-got-wg-001" || s.City != "GOTtown" || s.CountryCode != "se" || !s.Connected {
		t.Errorf("unexpected status %+v", s)
	}
	if s.RxBytes != 100 || s.TxBytes != 50 || s.PublicIP != "" {
		t.Errorf("counters/IP = %d %d %q", s.RxBytes, s.TxBytes, s.PublicIP)
	}

	stats := filepath.Join(env.h.cfg.statsDir, "wg0", "statistics")
	os.MkdirAll(stats, 0755)
	os.WriteFile(filepath.Join(stats, "rx_bytes"), []byte("123456\n"), 0644)
	os.WriteFile(filepath.Join(stats, "tx_bytes"), []byte("654321\n"), 0644)
	env.fake.notMullvad = false
	env.h.refreshExit(context.Background(), testKey(1))
	s = doStatus(t, env.h)
	if s.RxBytes != 123456 || s.TxBytes != 654321 || s.PublicIP == "" {
		t.Errorf("counters/IP = %d %d %q", s.RxBytes, s.TxBytes, s.PublicIP)
	}
}
