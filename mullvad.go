package main

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/netip"
	"regexp"
	"sort"
	"sync"
	"time"
)

const (
	mullvadRelaysURL = "https://api.mullvad.net/www/relays/wireguard/"
	// WireGuardPort is the standard Mullvad WireGuard port. The API's multihop_port is
	// a per-relay multihop forwarding port and must not be used for direct connections.
	WireGuardPort   = 51820
	maxRelayPayload = 16 << 20
)

var (
	hostnameRe = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)
	locCodeRe  = regexp.MustCompile(`^[a-z0-9]{2,8}$`)
)

// Raw relay from Mullvad API (flat array)
type apiRelay struct {
	Hostname    string `json:"hostname"`
	Active      bool   `json:"active"`
	Type        string `json:"type"`
	PublicKey   string `json:"pubkey"`
	IPv4Addr    string `json:"ipv4_addr_in"`
	IPv6Addr    string `json:"ipv6_addr_in"`
	CountryCode string `json:"country_code"`
	CountryName string `json:"country_name"`
	CityCode    string `json:"city_code"`
	CityName    string `json:"city_name"`
	Speed       int    `json:"network_port_speed"`
}

// Processed types for our API
type Country struct {
	Name   string `json:"name"`
	Code   string `json:"code"`
	Cities []City `json:"cities"`
}

type City struct {
	Name    string  `json:"name"`
	Code    string  `json:"code"`
	Country string  `json:"country"`
	Relay   Relay   `json:"relay"`  // best relay for this city
	Relays  []Relay `json:"relays"` // all active relays, best first
}

type Relay struct {
	Hostname  string `json:"hostname"`
	PublicKey string `json:"public_key"`
	IPv4Addr  string `json:"ipv4_addr"`
	Port      int    `json:"port"`
}

// Endpoint is the WireGuard endpoint for this relay.
func (r Relay) Endpoint() string {
	return fmt.Sprintf("%s:%d", r.IPv4Addr, r.Port)
}

type RelayCache struct {
	mu             sync.RWMutex
	countries      []Country
	byHostname     map[string]Relay    // hostname -> Relay
	byPubKey       map[string]string   // publicKey -> hostname
	cityByHostname map[string]cityInfo // hostname -> city info
	fetchedAt      time.Time
	cacheTTL       time.Duration
	url            string
	client         *http.Client
}

type cityInfo struct {
	CityName    string
	CityCode    string
	CountryName string
	CountryCode string
}

func NewRelayCache(ttl time.Duration) *RelayCache {
	return &RelayCache{
		cacheTTL:       ttl,
		url:            mullvadRelaysURL,
		client:         &http.Client{Timeout: 15 * time.Second},
		byHostname:     make(map[string]Relay),
		byPubKey:       make(map[string]string),
		cityByHostname: make(map[string]cityInfo),
	}
}

func (rc *RelayCache) GetRelays() ([]Country, error) {
	rc.mu.RLock()
	if time.Since(rc.fetchedAt) < rc.cacheTTL && rc.countries != nil {
		defer rc.mu.RUnlock()
		return rc.countries, nil
	}
	rc.mu.RUnlock()

	return rc.refresh()
}

func (rc *RelayCache) LookupHostname(hostname string) (Relay, bool) {
	rc.mu.RLock()
	defer rc.mu.RUnlock()
	r, ok := rc.byHostname[hostname]
	return r, ok
}

func (rc *RelayCache) LookupPubKey(pubKey string) (string, bool) {
	rc.mu.RLock()
	defer rc.mu.RUnlock()
	h, ok := rc.byPubKey[pubKey]
	return h, ok
}

func (rc *RelayCache) GetCityInfo(hostname string) (cityInfo, bool) {
	rc.mu.RLock()
	defer rc.mu.RUnlock()
	ci, ok := rc.cityByHostname[hostname]
	return ci, ok
}

// SameCityRelays returns the other active relays in hostname's city, best first.
func (rc *RelayCache) SameCityRelays(hostname string) []Relay {
	rc.mu.RLock()
	defer rc.mu.RUnlock()
	ci, ok := rc.cityByHostname[hostname]
	if !ok {
		return nil
	}
	for _, c := range rc.countries {
		if c.Code != ci.CountryCode {
			continue
		}
		for _, city := range c.Cities {
			if city.Code != ci.CityCode {
				continue
			}
			var out []Relay
			for _, r := range city.Relays {
				if r.Hostname != hostname {
					out = append(out, r)
				}
			}
			return out
		}
	}
	return nil
}

func (rc *RelayCache) refresh() ([]Country, error) {
	rc.mu.Lock()
	defer rc.mu.Unlock()

	// Double-check after acquiring write lock
	if time.Since(rc.fetchedAt) < rc.cacheTTL && rc.countries != nil {
		return rc.countries, nil
	}

	log.Println("Fetching relay list from Mullvad API...")

	raw, err := rc.fetch()
	if err == nil {
		err = rc.load(raw)
	}
	if err != nil {
		if rc.countries != nil {
			log.Printf("Relay refresh failed, using stale cache: %v", err)
			return rc.countries, nil
		}
		return nil, err
	}

	log.Printf("Cached %d countries with relays", len(rc.countries))
	return rc.countries, nil
}

func (rc *RelayCache) fetch() ([]apiRelay, error) {
	resp, err := rc.client.Get(rc.url)
	if err != nil {
		return nil, fmt.Errorf("fetching relays: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("API returned status %d", resp.StatusCode)
	}

	var raw []apiRelay
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxRelayPayload)).Decode(&raw); err != nil {
		return nil, fmt.Errorf("decoding relays: %w", err)
	}
	return raw, nil
}

// load replaces the cache contents; caller holds rc.mu for writing.
func (rc *RelayCache) load(raw []apiRelay) error {
	countries, byHostname, byPubKey, cityByHostname := processRelays(raw)
	if len(byHostname) == 0 {
		return fmt.Errorf("relay list contains no valid active relays (%d entries)", len(raw))
	}
	rc.countries = countries
	rc.byHostname = byHostname
	rc.byPubKey = byPubKey
	rc.cityByHostname = cityByHostname
	rc.fetchedAt = time.Now()
	return nil
}

// validateRelay reports why an API relay cannot be used, or nil if it can.
func validateRelay(r apiRelay) error {
	if !r.Active {
		return fmt.Errorf("inactive")
	}
	if r.Type != "" && r.Type != "wireguard" {
		return fmt.Errorf("type %q", r.Type)
	}
	if len(r.Hostname) > 63 || !hostnameRe.MatchString(r.Hostname) {
		return fmt.Errorf("invalid hostname")
	}
	if !validWGKey(r.PublicKey) {
		return fmt.Errorf("invalid public key")
	}
	addr, err := netip.ParseAddr(r.IPv4Addr)
	if err != nil || !addr.Is4() || !addr.IsGlobalUnicast() || addr.IsPrivate() {
		return fmt.Errorf("invalid IPv4 address")
	}
	if !locCodeRe.MatchString(r.CountryCode) || !locCodeRe.MatchString(r.CityCode) {
		return fmt.Errorf("invalid location code")
	}
	if r.CountryName == "" || r.CityName == "" {
		return fmt.Errorf("missing location name")
	}
	return nil
}

func validWGKey(k string) bool {
	if len(k) != 44 {
		return false
	}
	b, err := base64.StdEncoding.DecodeString(k)
	return err == nil && len(b) == 32
}

func processRelays(raw []apiRelay) ([]Country, map[string]Relay, map[string]string, map[string]cityInfo) {
	byHostname := make(map[string]Relay)
	byPubKey := make(map[string]string)
	cityByHost := make(map[string]cityInfo)

	type cityKey struct {
		countryCode string
		cityCode    string
	}

	countryNames := make(map[string]string)
	cityNames := make(map[cityKey]string)
	cityRelays := make(map[cityKey][]apiRelay)
	skipped := 0

	for _, r := range raw {
		if err := validateRelay(r); err != nil {
			if r.Active {
				skipped++
			}
			continue
		}
		if _, dup := byHostname[r.Hostname]; dup {
			skipped++
			continue
		}
		if _, dup := byPubKey[r.PublicKey]; dup {
			skipped++
			continue
		}

		ck := cityKey{r.CountryCode, r.CityCode}
		if _, ok := countryNames[r.CountryCode]; !ok {
			countryNames[r.CountryCode] = r.CountryName
		}
		if _, ok := cityNames[ck]; !ok {
			cityNames[ck] = r.CityName
		}
		cityRelays[ck] = append(cityRelays[ck], r)

		byHostname[r.Hostname] = toRelay(r)
		byPubKey[r.PublicKey] = r.Hostname
		cityByHost[r.Hostname] = cityInfo{
			CityName:    cityNames[ck],
			CityCode:    r.CityCode,
			CountryName: countryNames[r.CountryCode],
			CountryCode: r.CountryCode,
		}
	}
	if skipped > 0 {
		log.Printf("Skipped %d invalid or duplicate active relays", skipped)
	}

	countryCities := make(map[string][]City)
	for ck, relays := range cityRelays {
		// Best first: highest network_port_speed, then hostname
		sort.Slice(relays, func(i, j int) bool {
			if relays[i].Speed != relays[j].Speed {
				return relays[i].Speed > relays[j].Speed
			}
			return relays[i].Hostname < relays[j].Hostname
		})
		all := make([]Relay, len(relays))
		for i, r := range relays {
			all[i] = toRelay(r)
		}
		countryCities[ck.countryCode] = append(countryCities[ck.countryCode], City{
			Name:    cityNames[ck],
			Code:    ck.cityCode,
			Country: ck.countryCode,
			Relay:   all[0],
			Relays:  all,
		})
	}

	countries := []Country{}
	for code, cities := range countryCities {
		sort.Slice(cities, func(i, j int) bool {
			return cities[i].Name < cities[j].Name
		})
		countries = append(countries, Country{
			Name:   countryNames[code],
			Code:   code,
			Cities: cities,
		})
	}
	sort.Slice(countries, func(i, j int) bool {
		return countries[i].Name < countries[j].Name
	})

	return countries, byHostname, byPubKey, cityByHost
}

func toRelay(r apiRelay) Relay {
	return Relay{
		Hostname:  r.Hostname,
		PublicKey: r.PublicKey,
		IPv4Addr:  r.IPv4Addr,
		Port:      WireGuardPort,
	}
}
