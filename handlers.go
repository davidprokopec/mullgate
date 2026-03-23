package main

import (
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os/exec"
	"strings"
	"sync"
	"time"
)

type Handlers struct {
	cache         *RelayCache
	confPath      string
	containerMode bool
	routingScript string
	switchMu      sync.Mutex
}

func NewHandlers(cache *RelayCache, confPath string, containerMode bool, routingScript string) *Handlers {
	return &Handlers{
		cache:         cache,
		confPath:      confPath,
		containerMode: containerMode,
		routingScript: routingScript,
	}
}

// StatusResponse is the JSON response for /api/status
type StatusResponse struct {
	Hostname    string `json:"hostname"`
	City        string `json:"city"`
	Country     string `json:"country"`
	CountryCode string `json:"country_code"`
	Connected   bool   `json:"connected"`
}

func (h *Handlers) HandleStatus(w http.ResponseWriter, r *http.Request) {
	pubKey, err := ParsePeerPublicKey(h.confPath)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{
			"error": "cannot read wg config: " + err.Error(),
		})
		return
	}

	// Ensure relay cache is loaded so we can look up the pubkey
	if _, err := h.cache.GetRelays(); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{
			"error": "cannot fetch relays: " + err.Error(),
		})
		return
	}

	hostname, found := h.cache.LookupPubKey(pubKey)

	resp := StatusResponse{}
	if found {
		resp.Hostname = hostname
		if ci, ok := h.cache.GetCityInfo(hostname); ok {
			resp.City = ci.CityName
			resp.Country = ci.CountryName
			resp.CountryCode = ci.CountryCode
		}
	} else {
		resp.Hostname = "unknown (key not in relay list)"
	}

	resp.Connected = checkWgHandshake()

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
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{
			"error": "invalid JSON: " + err.Error(),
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
		writeJSON(w, http.StatusInternalServerError, map[string]string{
			"error": "cannot fetch relays: " + err.Error(),
		})
		return
	}

	relay, found := h.cache.LookupHostname(req.Hostname)
	if !found {
		writeJSON(w, http.StatusBadRequest, map[string]string{
			"error": "unknown relay hostname: " + req.Hostname,
		})
		return
	}

	ci, _ := h.cache.GetCityInfo(req.Hostname)
	endpoint := fmt.Sprintf("%s:%d", relay.IPv4Addr, relay.Port)

	log.Printf("Switching to %s (%s, %s) endpoint=%s", relay.Hostname, ci.CityName, ci.CountryName, endpoint)

	// Rewrite config
	backup, err := RewritePeer(h.confPath, relay.PublicKey, endpoint)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, SwitchResponse{
			Error: "failed to rewrite config: " + err.Error(),
		})
		return
	}

	// Restart WireGuard
	if err := h.restartWireGuard(); err != nil {
		log.Printf("wg-quick restart failed, rolling back: %v", err)
		h.rollback(backup)
		writeJSON(w, http.StatusInternalServerError, SwitchResponse{
			Error:      "wg-quick restart failed: " + err.Error(),
			RolledBack: true,
		})
		return
	}

	// Restart routing
	if err := h.restartRouting(); err != nil {
		log.Printf("routing restart failed, rolling back: %v", err)
		h.rollback(backup)
		writeJSON(w, http.StatusInternalServerError, SwitchResponse{
			Error:      "routing restart failed: " + err.Error(),
			RolledBack: true,
		})
		return
	}

	log.Printf("Successfully switched to %s", relay.Hostname)

	writeJSON(w, http.StatusOK, SwitchResponse{
		Success:  true,
		Hostname: relay.Hostname,
		City:     ci.CityName,
		Country:  ci.CountryName,
	})
}

func (h *Handlers) restartWireGuard() error {
	if h.containerMode {
		return runCmd("bash", "-c", "wg-quick down wg0; wg-quick up wg0")
	}
	return runCmd("systemctl", "restart", "wg-quick@wg0")
}

func (h *Handlers) restartRouting() error {
	if h.containerMode {
		return runCmd("bash", h.routingScript)
	}
	return runCmd("systemctl", "restart", "mullvad-exit-node")
}

func (h *Handlers) rollback(backup []byte) {
	if err := RestoreConfig(h.confPath, backup); err != nil {
		log.Printf("CRITICAL: rollback config restore failed: %v", err)
		return
	}
	if err := h.restartWireGuard(); err != nil {
		log.Printf("CRITICAL: rollback wg-quick restart failed: %v", err)
	}
	if err := h.restartRouting(); err != nil {
		log.Printf("CRITICAL: rollback routing restart failed: %v", err)
	}
}

func checkWgHandshake() bool {
	out, err := exec.Command("wg", "show", "wg0", "latest-handshakes").Output()
	if err != nil {
		return false
	}
	// Format: "<pubkey>\t<unix_timestamp>\n"
	for _, line := range strings.Split(string(out), "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 2 && fields[1] != "0" {
			// Parse timestamp, consider connected if handshake within 3 minutes
			var ts int64
			fmt.Sscanf(fields[1], "%d", &ts)
			if ts > 0 {
				age := time.Since(time.Unix(ts, 0))
				return age < 3*time.Minute
			}
		}
	}
	return false
}

func runCmd(name string, args ...string) error {
	cmd := exec.Command(name, args...)
	output, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("%s %v: %v\noutput: %s", name, args, err, string(output))
	}
	return nil
}

func writeJSON(w http.ResponseWriter, status int, data any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(data)
}
