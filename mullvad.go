package main

import (
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"sort"
	"sync"
	"time"
)

// Raw relay from Mullvad API (flat array)
type apiRelay struct {
	Hostname    string `json:"hostname"`
	Active      bool   `json:"active"`
	PublicKey   string `json:"pubkey"`
	IPv4Addr    string `json:"ipv4_addr_in"`
	IPv6Addr    string `json:"ipv6_addr_in"`
	Port        int    `json:"multihop_port"`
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
	Name    string `json:"name"`
	Code    string `json:"code"`
	Country string `json:"country"`
	Relay   Relay  `json:"relay"` // best relay for this city
}

type Relay struct {
	Hostname  string `json:"hostname"`
	PublicKey string `json:"public_key"`
	IPv4Addr  string `json:"ipv4_addr"`
	Port      int    `json:"port"`
}

type RelayCache struct {
	mu             sync.RWMutex
	countries      []Country
	byHostname     map[string]Relay    // hostname -> Relay
	byPubKey       map[string]string   // publicKey -> hostname
	cityByHostname map[string]cityInfo // hostname -> city info
	fetchedAt      time.Time
	cacheTTL       time.Duration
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

func (rc *RelayCache) refresh() ([]Country, error) {
	rc.mu.Lock()
	defer rc.mu.Unlock()

	// Double-check after acquiring write lock
	if time.Since(rc.fetchedAt) < rc.cacheTTL && rc.countries != nil {
		return rc.countries, nil
	}

	log.Println("Fetching relay list from Mullvad API...")

	client := &http.Client{Timeout: 15 * time.Second}
	resp, err := client.Get("https://api.mullvad.net/www/relays/wireguard/")
	if err != nil {
		if rc.countries != nil {
			log.Printf("API fetch failed, using stale cache: %v", err)
			return rc.countries, nil
		}
		return nil, fmt.Errorf("fetching relays: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != 200 {
		if rc.countries != nil {
			log.Printf("API returned %d, using stale cache", resp.StatusCode)
			return rc.countries, nil
		}
		return nil, fmt.Errorf("API returned status %d", resp.StatusCode)
	}

	var raw []apiRelay
	if err := json.NewDecoder(resp.Body).Decode(&raw); err != nil {
		return nil, fmt.Errorf("decoding relays: %w", err)
	}

	countries, byHostname, byPubKey, cityByHostname := processRelays(raw)

	rc.countries = countries
	rc.byHostname = byHostname
	rc.byPubKey = byPubKey
	rc.cityByHostname = cityByHostname
	rc.fetchedAt = time.Now()

	log.Printf("Cached %d countries with relays", len(countries))
	return countries, nil
}

func processRelays(raw []apiRelay) ([]Country, map[string]Relay, map[string]string, map[string]cityInfo) {
	byHostname := make(map[string]Relay)
	byPubKey := make(map[string]string)
	cityByHost := make(map[string]cityInfo)

	// Group active relays by country_code -> city_code
	type cityKey struct {
		countryCode string
		cityCode    string
	}
	type countryMeta struct {
		name string
		code string
	}
	type cityMeta struct {
		name        string
		code        string
		countryCode string
	}

	countryNames := make(map[string]countryMeta)
	cityNames := make(map[cityKey]cityMeta)
	cityRelays := make(map[cityKey][]apiRelay)

	for _, r := range raw {
		if !r.Active {
			continue
		}

		ck := cityKey{r.CountryCode, r.CityCode}
		countryNames[r.CountryCode] = countryMeta{r.CountryName, r.CountryCode}
		cityNames[ck] = cityMeta{r.CityName, r.CityCode, r.CountryCode}
		cityRelays[ck] = append(cityRelays[ck], r)

		// Index every active relay for lookups
		ci := cityInfo{
			CityName:    r.CityName,
			CityCode:    r.CityCode,
			CountryName: r.CountryName,
			CountryCode: r.CountryCode,
		}

		port := r.Port
		if port == 0 {
			port = 51820
		}
		rel := Relay{
			Hostname:  r.Hostname,
			PublicKey: r.PublicKey,
			IPv4Addr:  r.IPv4Addr,
			Port:      port,
		}
		byHostname[r.Hostname] = rel
		byPubKey[r.PublicKey] = r.Hostname
		cityByHost[r.Hostname] = ci
	}

	// Build country -> city -> best relay structure
	countryCities := make(map[string][]City)

	for ck, relays := range cityRelays {
		// Pick relay with highest network_port_speed, then first alphabetically
		sort.Slice(relays, func(i, j int) bool {
			if relays[i].Speed != relays[j].Speed {
				return relays[i].Speed > relays[j].Speed
			}
			return relays[i].Hostname < relays[j].Hostname
		})

		best := relays[0]
		port := best.Port
		if port == 0 {
			port = 51820
		}

		cm := cityNames[ck]
		countryCities[ck.countryCode] = append(countryCities[ck.countryCode], City{
			Name:    cm.name,
			Code:    cm.code,
			Country: cm.countryCode,
			Relay: Relay{
				Hostname:  best.Hostname,
				PublicKey: best.PublicKey,
				IPv4Addr:  best.IPv4Addr,
				Port:      port,
			},
		})
	}

	var countries []Country
	for code, cities := range countryCities {
		sort.Slice(cities, func(i, j int) bool {
			return cities[i].Name < cities[j].Name
		})
		cm := countryNames[code]
		countries = append(countries, Country{
			Name:   cm.name,
			Code:   cm.code,
			Cities: cities,
		})
	}

	sort.Slice(countries, func(i, j int) bool {
		return countries[i].Name < countries[j].Name
	})

	return countries, byHostname, byPubKey, cityByHost
}
