package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func testKey(n int) string {
	return base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{byte(n)}, 32))
}

func testRelay(host string, n int, cc, city string, speed int) apiRelay {
	return apiRelay{
		Hostname:    host,
		Active:      true,
		Type:        "wireguard",
		PublicKey:   testKey(n),
		IPv4Addr:    fmt.Sprintf("185.65.134.%d", n),
		CountryCode: cc,
		CountryName: strings.ToUpper(cc) + "land",
		CityCode:    city,
		CityName:    strings.ToUpper(city) + "town",
		Speed:       speed,
	}
}

// Catalog: se-got has three relays, de-fra has one.
func testCatalog() []apiRelay {
	return []apiRelay{
		testRelay("se-got-wg-001", 1, "se", "got", 10),
		testRelay("se-got-wg-002", 2, "se", "got", 10),
		testRelay("se-got-wg-003", 3, "se", "got", 1),
		testRelay("de-fra-wg-001", 4, "de", "fra", 10),
	}
}

// fakeTunnel simulates `wg show/set` and the tunnel-bound Mullvad check.
type fakeTunnel struct {
	mu         sync.Mutex
	peers      []LivePeer
	hostByKey  map[string]string
	dead       map[string]bool // peers that never handshake or pass traffic
	wrongExit  map[string]string
	notMullvad bool
	failSet    bool
	now        func() time.Time
	wgSets     [][]string
	calls      []string
	stdins     [][]byte
}

func newFakeTunnel(now func() time.Time, current apiRelay, catalog []apiRelay) *fakeTunnel {
	f := &fakeTunnel{
		hostByKey: map[string]string{},
		dead:      map[string]bool{},
		wrongExit: map[string]string{},
		now:       now,
	}
	for _, r := range catalog {
		f.hostByKey[r.PublicKey] = r.Hostname
	}
	f.peers = []LivePeer{{
		PublicKey:           current.PublicKey,
		Endpoint:            current.IPv4Addr + ":51820",
		AllowedIPs:          "0.0.0.0/0,::/0",
		LatestHandshake:     now().Unix(),
		RxBytes:             100,
		TxBytes:             50,
		PersistentKeepalive: "25",
	}}
	return f
}

func (f *fakeTunnel) run(ctx context.Context, stdin []byte, name string, args ...string) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, name+" "+strings.Join(args, " "))
	switch {
	case name == "wg" && len(args) == 3 && args[0] == "show" && args[2] == "dump":
		var b strings.Builder
		b.WriteString("PRIVATEKEY\tPUBKEY\t0\toff\n")
		for _, p := range f.peers {
			psk := p.PresharedKey
			if psk == "" {
				psk = "(none)"
			}
			fmt.Fprintf(&b, "%s\t%s\t%s\t%s\t%d\t%d\t%d\t%s\n", p.PublicKey, psk, p.Endpoint, p.AllowedIPs,
				p.LatestHandshake, p.RxBytes, p.TxBytes, p.PersistentKeepalive)
		}
		return []byte(b.String()), nil
	case name == "wg" && len(args) >= 2 && args[0] == "set":
		f.wgSets = append(f.wgSets, args)
		f.stdins = append(f.stdins, stdin)
		if f.failSet {
			return nil, fmt.Errorf("wg set: Unable to modify interface")
		}
		f.applySet(args[2:])
		return nil, nil
	case name == "curl":
		if len(f.peers) == 0 || f.dead[f.peers[0].PublicKey] {
			return nil, fmt.Errorf("curl: (28) Operation timed out")
		}
		key := f.peers[0].PublicKey
		host := f.hostByKey[key]
		if w, ok := f.wrongExit[key]; ok {
			host = w
		}
		body, _ := json.Marshal(map[string]any{
			"ip":                       "193.138.218." + fmt.Sprint(len(host)),
			"mullvad_exit_ip":          !f.notMullvad,
			"mullvad_exit_ip_hostname": host,
		})
		return body, nil
	}
	return nil, fmt.Errorf("unexpected command %s %v", name, args)
}

func (f *fakeTunnel) applySet(args []string) {
	var cur *LivePeer
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "peer":
			key := args[i+1]
			i++
			cur = nil
			for j := range f.peers {
				if f.peers[j].PublicKey == key {
					cur = &f.peers[j]
				}
			}
			if cur == nil {
				hs := f.now().Unix()
				if f.dead[key] {
					hs = 0
				}
				f.peers = append([]LivePeer{{PublicKey: key, LatestHandshake: hs}}, f.peers...)
				cur = &f.peers[0]
			}
		case "remove":
			key := cur.PublicKey
			var keep []LivePeer
			for _, p := range f.peers {
				if p.PublicKey != key {
					keep = append(keep, p)
				}
			}
			f.peers = keep
			cur = nil
		case "endpoint":
			cur.Endpoint = args[i+1]
			i++
		case "allowed-ips":
			cur.AllowedIPs = args[i+1]
			i++
		case "persistent-keepalive":
			cur.PersistentKeepalive = args[i+1]
			i++
		case "preshared-key":
			i++
		}
	}
}

func (f *fakeTunnel) peerKeys() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var keys []string
	for _, p := range f.peers {
		keys = append(keys, p.PublicKey)
	}
	return keys
}

const testConfTemplate = `[Interface]
PrivateKey = cHJpdmF0ZWtleXByaXZhdGVrZXlwcml2YXRla2V5MTI=
Address = 10.64.1.2/32
DNS = 10.64.0.1

[Peer]
PublicKey = %s
AllowedIPs = 0.0.0.0/0, ::/0
Endpoint = %s:51820
PersistentKeepalive = 25
`

type testEnv struct {
	h     *Handlers
	fake  *fakeTunnel
	conf  string
	clock *fakeClock
}

func newTestEnv(t *testing.T) *testEnv {
	t.Helper()
	catalog := testCatalog()
	cache := NewRelayCache(time.Hour)
	if err := cache.load(catalog); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	conf := filepath.Join(dir, "wg0.conf")
	if err := os.WriteFile(conf, []byte(fmt.Sprintf(testConfTemplate, catalog[0].PublicKey, catalog[0].IPv4Addr)), 0600); err != nil {
		t.Fatal(err)
	}
	clock := &fakeClock{t: time.Unix(1_800_000_000, 0)}

	h := NewHandlers(cache, conf, true, "/app/routing.sh")
	fake := newFakeTunnel(clock.Now, catalog[0], catalog)
	h.run = fake.run
	h.now = clock.Now
	h.sleep = func(ctx context.Context, d time.Duration) bool {
		clock.Advance(d)
		return ctx.Err() == nil
	}
	h.cfg.statsDir = filepath.Join(dir, "sys")
	return &testEnv{h: h, fake: fake, conf: conf, clock: clock}
}

type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}
