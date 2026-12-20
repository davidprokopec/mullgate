package main

import (
	"context"
	"encoding/json"
	"log"
	"net/http"
	"sync"
	"sync/atomic"
	"time"
)

type Handlers struct {
	cache         *RelayCache
	confPath      string
	containerMode bool
	routingScript string
	switchMu      sync.Mutex

	cfg            tunnelConfig
	run            runFunc
	now            func() time.Time
	sleep          func(context.Context, time.Duration) bool
	exitMu         sync.Mutex
	exit           exitState
	exitRefreshing atomic.Bool
}

// NewHandlers keeps its original signature. Peer switches are applied live with
// `wg set`, so containerMode and routingScript no longer drive interface restarts.
func NewHandlers(cache *RelayCache, confPath string, containerMode bool, routingScript string) *Handlers {
	return &Handlers{
		cache:         cache,
		confPath:      confPath,
		containerMode: containerMode,
		routingScript: routingScript,
		cfg:           defaultTunnelConfig(),
		run:           execRun,
		now:           time.Now,
		sleep:         sleepCtx,
	}
}

// StatusResponse is the JSON response for /api/status
type StatusResponse struct {
	Hostname    string `json:"hostname"`
	City        string `json:"city"`
	Country     string `json:"country"`
	CountryCode string `json:"country_code"`
	Connected   bool   `json:"connected"`
	PublicIP    string `json:"public_ip"`
	RxBytes     uint64 `json:"rx_bytes"`
	TxBytes     uint64 `json:"tx_bytes"`
}

func (h *Handlers) HandleStatus(w http.ResponseWriter, r *http.Request) {
	peers, dumpErr := h.wgDump(r.Context())

	var pubKey string
	if dumpErr == nil && len(peers) > 0 {
		pubKey = peers[0].PublicKey
	} else {
		if dumpErr != nil {
			log.Printf("Status: reading tunnel state: %v", dumpErr)
		}
		k, err := ParsePeerPublicKey(h.confPath)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{
				"error": "cannot read tunnel state or wg config",
			})
			return
		}
		pubKey = k
	}

	resp := StatusResponse{}
	if _, err := h.cache.GetRelays(); err != nil {
		resp.Hostname = "unknown (relay list unavailable)"
	} else if hostname, found := h.cache.LookupPubKey(pubKey); found {
		resp.Hostname = hostname
		if ci, ok := h.cache.GetCityInfo(hostname); ok {
			resp.City = ci.CityName
			resp.Country = ci.CountryName
			resp.CountryCode = ci.CountryCode
		}
	} else {
		resp.Hostname = "unknown (key not in relay list)"
	}

	if dumpErr == nil {
		for _, p := range peers {
			if p.PublicKey == pubKey {
				resp.Connected = h.handshakeFresh(p)
			}
		}
		resp.RxBytes, resp.TxBytes = h.interfaceCounters(peers)

		e := h.getExit()
		if e.PeerKey == pubKey && e.Verified {
			resp.PublicIP = e.IP
		}
		if e.PeerKey != pubKey || h.now().Sub(e.CheckedAt) >= h.cfg.exitTTL {
			h.refreshExitAsync(pubKey)
		}
	}

	writeJSON(w, http.StatusOK, resp)
}

func (h *Handlers) HandleRelays(w http.ResponseWriter, r *http.Request) {
	countries, err := h.cache.GetRelays()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{
			"error": err.Error(),
		})
		return
	}
	writeJSON(w, http.StatusOK, countries)
}

// SwitchRequest is the JSON body for POST /api/switch
type SwitchRequest struct {
	Hostname string `json:"hostname"`
}

// SwitchResponse is the JSON response for POST /api/switch
type SwitchResponse struct {
	Success    bool   `json:"success"`
	Hostname   string `json:"hostname"`
	City       string `json:"city"`
	Country    string `json:"country"`
	PublicIP   string `json:"public_ip,omitempty"`
	RolledBack bool   `json:"rolled_back,omitempty"`
	Error      string `json:"error,omitempty"`
}

func (h *Handlers) HandleSwitch(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "POST required"})
		return
	}

	// Try to acquire the switch mutex (non-blocking)
	if !h.switchMu.TryLock() {
		writeJSON(w, http.StatusConflict, map[string]string{
			"error": "another switch is in progress",
		})
		return
	}
	defer h.switchMu.Unlock()

	var req SwitchRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{
			"error": "invalid JSON body",
		})
		return
	}

	if req.Hostname == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{
			"error": "hostname is required",
		})
		return
	}

	// Ensure cache is loaded
	if _, err := h.cache.GetRelays(); err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{
			"error": "cannot fetch relays: " + err.Error(),
		})
		return
	}

	relay, found := h.cache.LookupHostname(req.Hostname)
	if !found {
		writeJSON(w, http.StatusBadRequest, map[string]string{
			"error": "unknown or inactive relay hostname",
		})
		return
	}

	ci, _ := h.cache.GetCityInfo(relay.Hostname)
	log.Printf("Switching to %s (%s, %s) endpoint=%s", relay.Hostname, ci.CityName, ci.CountryName, relay.Endpoint())

	// Finish (or roll back) even if the client disconnects mid-switch.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 90*time.Second)
	defer cancel()

	out, err := h.switchTo(ctx, relay)
	if err != nil {
		log.Printf("Switch to %s failed (rolled back: %v): %v", relay.Hostname, out.RolledBack, err)
		writeJSON(w, http.StatusBadGateway, SwitchResponse{
			Hostname:   relay.Hostname,
			City:       ci.CityName,
			Country:    ci.CountryName,
			Error:      "switch failed: " + err.Error(),
			RolledBack: out.RolledBack,
		})
		return
	}

	log.Printf("Successfully switched to %s (exit IP %s)", relay.Hostname, out.Check.IP)

	writeJSON(w, http.StatusOK, SwitchResponse{
		Success:  true,
		Hostname: relay.Hostname,
		City:     ci.CityName,
		Country:  ci.CountryName,
		PublicIP: out.Check.IP,
	})
}

func writeJSON(w http.ResponseWriter, status int, data any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(data)
}
