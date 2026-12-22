package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestProcessRelaysValidatesAndBuildsFullCatalog(t *testing.T) {
	raw := testCatalog()

	inactive := testRelay("se-got-wg-009", 9, "se", "got", 99)
	inactive.Active = false
	badKey := testRelay("se-got-wg-010", 10, "se", "got", 99)
	badKey.PublicKey = "not-a-key"
	privateIP := testRelay("se-got-wg-011", 11, "se", "got", 99)
	privateIP.IPv4Addr = "10.0.0.1"
	badHost := testRelay("se-got-wg-012", 12, "se", "got", 99)
	badHost.Hostname = "Bad Host;rm"
	openvpn := testRelay("se-got-ovpn-001", 13, "se", "got", 99)
	openvpn.Type = "openvpn"
	dupHost := testRelay("se-got-wg-001", 14, "se", "got", 99)
	dupKey := testRelay("se-got-wg-015", 1, "se", "got", 99)
	raw = append(raw, inactive, badKey, privateIP, badHost, openvpn, dupHost, dupKey)

	countries, byHost, byKey, cityBy := processRelays(raw)

	if len(byHost) != 4 || len(byKey) != 4 || len(cityBy) != 4 {
		t.Fatalf("want 4 valid relays, got hosts=%d keys=%d cities=%d", len(byHost), len(byKey), len(cityBy))
	}
	if len(countries) != 2 || countries[0].Code != "de" || countries[1].Code != "se" {
		t.Fatalf("unexpected countries: %+v", countries)
	}
	got := countries[1].Cities[0]
	want := []string{"se-got-wg-001", "se-got-wg-002", "se-got-wg-003"}
	if len(got.Relays) != len(want) {
		t.Fatalf("city relays = %+v", got.Relays)
	}
	for i, r := range got.Relays {
		if r.Hostname != want[i] {
			t.Errorf("relay %d = %s, want %s", i, r.Hostname, want[i])
		}
		if r.Port != WireGuardPort {
			t.Errorf("relay %s port = %d, want %d", r.Hostname, r.Port, WireGuardPort)
		}
	}
	if got.Relay != got.Relays[0] {
		t.Errorf("best relay %+v != first of relays %+v", got.Relay, got.Relays[0])
	}
	if byHost["se-got-wg-001"].PublicKey != testKey(1) {
		t.Error("duplicate hostname replaced the first relay")
	}
}

func TestRelaysJSONContract(t *testing.T) {
	countries, _, _, _ := processRelays(testCatalog())
	b, err := json.Marshal(countries)
	if err != nil {
		t.Fatal(err)
	}
	var decoded []struct {
		Cities []struct {
			Relay  map[string]any   `json:"relay"`
			Relays []map[string]any `json:"relays"`
		} `json:"cities"`
	}
	if err := json.Unmarshal(b, &decoded); err != nil {
		t.Fatal(err)
	}
	city := decoded[1].Cities[0]
	if city.Relay["hostname"] != "se-got-wg-001" || len(city.Relays) != 3 {
		t.Fatalf("unexpected JSON: %s", b)
	}
	for _, k := range []string{"hostname", "public_key", "ipv4_addr", "port"} {
		if _, ok := city.Relays[0][k]; !ok {
			t.Errorf("relay JSON missing %q", k)
		}
	}
}

func TestSameCityRelays(t *testing.T) {
	rc := NewRelayCache(time.Hour)
	if err := rc.load(testCatalog()); err != nil {
		t.Fatal(err)
	}
	got := rc.SameCityRelays("se-got-wg-002")
	if len(got) != 2 || got[0].Hostname != "se-got-wg-001" || got[1].Hostname != "se-got-wg-003" {
		t.Fatalf("SameCityRelays = %+v", got)
	}
	if got := rc.SameCityRelays("de-fra-wg-001"); len(got) != 0 {
		t.Fatalf("expected no alternatives, got %+v", got)
	}
}

func TestRelayCacheRefreshKeepsStaleOnFailure(t *testing.T) {
	var fail atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if fail.Load() {
			w.Write([]byte(`{"not":"an array"`))
			return
		}
		json.NewEncoder(w).Encode(testCatalog())
	}))
	defer srv.Close()

	rc := NewRelayCache(time.Hour)
	rc.url = srv.URL
	if _, err := rc.GetRelays(); err != nil {
		t.Fatal(err)
	}
	fail.Store(true)
	rc.fetchedAt = time.Time{}
	countries, err := rc.GetRelays()
	if err != nil || len(countries) != 2 {
		t.Fatalf("expected stale catalog, got %v %v", countries, err)
	}
}

func TestRelayCacheRejectsEmptyCatalog(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		bad := testRelay("se-got-wg-001", 1, "se", "got", 1)
		bad.Active = false
		json.NewEncoder(w).Encode([]apiRelay{bad})
	}))
	defer srv.Close()

	rc := NewRelayCache(time.Hour)
	rc.url = srv.URL
	if _, err := rc.GetRelays(); err == nil {
		t.Fatal("expected error for catalog without valid relays")
	}
}
