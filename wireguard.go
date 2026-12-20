package main

import (
	"bufio"
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// PeerConfig holds the [Peer] settings of a wg-quick config that matter for live switching.
type PeerConfig struct {
	PublicKey           string
	Endpoint            string
	AllowedIPs          string
	PersistentKeepalive string
}

// ParsePeerConfig extracts the first [Peer] section of a wg-quick config.
func ParsePeerConfig(data []byte) (PeerConfig, error) {
	var pc PeerConfig
	inPeer := false
	seenPeer := false
	scanner := bufio.NewScanner(bytes.NewReader(data))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if strings.HasPrefix(line, "[") {
			if seenPeer {
				break
			}
			inPeer = strings.EqualFold(line, "[Peer]")
			seenPeer = inPeer
			continue
		}
		if !inPeer {
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		value = strings.TrimSpace(value)
		switch strings.ToLower(strings.TrimSpace(key)) {
		case "publickey":
			pc.PublicKey = value
		case "endpoint":
			pc.Endpoint = value
		case "allowedips":
			if pc.AllowedIPs != "" {
				pc.AllowedIPs += ","
			}
			pc.AllowedIPs += strings.Join(strings.Fields(strings.ReplaceAll(value, ",", " ")), ",")
		case "persistentkeepalive":
			pc.PersistentKeepalive = value
		}
	}
	if err := scanner.Err(); err != nil {
		return pc, fmt.Errorf("reading config: %w", err)
	}
	if pc.PublicKey == "" {
		return pc, fmt.Errorf("no PublicKey found in [Peer] section")
	}
	return pc, nil
}

// ParsePeerPublicKey reads wg0.conf and extracts the PublicKey from the [Peer] section.
func ParsePeerPublicKey(confPath string) (string, error) {
	data, err := os.ReadFile(confPath)
	if err != nil {
		return "", fmt.Errorf("opening config: %w", err)
	}
	pc, err := ParsePeerConfig(data)
	if err != nil {
		return "", err
	}
	return pc.PublicKey, nil
}

// RewritePeerContent returns config content with the [Peer] PublicKey and Endpoint
// replaced, preserving everything else. A PresharedKey belongs to the old relay, so it is dropped.
func RewritePeerContent(data []byte, newPubKey, newEndpoint string) ([]byte, error) {
	lines := strings.Split(string(data), "\n")
	out := make([]string, 0, len(lines))
	inPeer := false
	peers := 0
	replacedKey := false

	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "[") {
			inPeer = strings.EqualFold(trimmed, "[Peer]")
			if inPeer {
				peers++
			}
			out = append(out, line)
			continue
		}
		if inPeer {
			key, _, _ := strings.Cut(trimmed, "=")
			prefix := line[:len(line)-len(strings.TrimLeft(line, " \t"))]
			switch strings.ToLower(strings.TrimSpace(key)) {
			case "publickey":
				out = append(out, prefix+"PublicKey = "+newPubKey)
				replacedKey = true
				continue
			case "endpoint":
				out = append(out, prefix+"Endpoint = "+newEndpoint)
				continue
			case "presharedkey":
				continue
			}
		}
		out = append(out, line)
	}

	if peers != 1 {
		return nil, fmt.Errorf("expected exactly one [Peer] section, found %d", peers)
	}
	if !replacedKey {
		return nil, fmt.Errorf("no PublicKey found in [Peer] section")
	}
	return []byte(strings.Join(out, "\n")), nil
}

// WriteFileAtomic replaces path with data via a synced temp file and rename in the same directory,
// so readers and crashes see either the old or the new content, never a partial file.
func WriteFileAtomic(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	if fi, err := os.Stat(path); err == nil {
		perm = fi.Mode().Perm()
	}
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return fmt.Errorf("creating temp file: %w", err)
	}
	tmpName := tmp.Name()
	cleanup := func() { os.Remove(tmpName) }

	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		cleanup()
		return fmt.Errorf("writing temp file: %w", err)
	}
	if err := tmp.Chmod(perm); err != nil {
		tmp.Close()
		cleanup()
		return fmt.Errorf("chmod temp file: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		cleanup()
		return fmt.Errorf("syncing temp file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		cleanup()
		return fmt.Errorf("closing temp file: %w", err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		cleanup()
		return fmt.Errorf("renaming temp file: %w", err)
	}
	if d, err := os.Open(dir); err == nil {
		d.Sync()
		d.Close()
	}
	return nil
}

// LivePeer is one peer line of `wg show <iface> dump`.
type LivePeer struct {
	PublicKey           string
	PresharedKey        string // empty when none
	Endpoint            string // empty when none
	AllowedIPs          string // comma-separated, empty when none
	LatestHandshake     int64  // unix seconds, 0 when never
	RxBytes             uint64
	TxBytes             uint64
	PersistentKeepalive string // "off" or seconds
}

// ParseWgDump parses `wg show <iface> dump` output. The first line carries the
// interface private key and is skipped without being retained.
func ParseWgDump(out []byte) ([]LivePeer, error) {
	lines := strings.Split(strings.TrimRight(string(out), "\n"), "\n")
	if len(lines) == 0 || strings.TrimSpace(lines[0]) == "" {
		return nil, fmt.Errorf("empty wg dump")
	}
	var peers []LivePeer
	for i, line := range lines[1:] {
		if strings.TrimSpace(line) == "" {
			continue
		}
		f := strings.Split(line, "\t")
		if len(f) != 8 {
			return nil, fmt.Errorf("wg dump peer line %d: expected 8 fields, got %d", i+1, len(f))
		}
		hs, err1 := strconv.ParseInt(f[4], 10, 64)
		rx, err2 := strconv.ParseUint(f[5], 10, 64)
		tx, err3 := strconv.ParseUint(f[6], 10, 64)
		if err1 != nil || err2 != nil || err3 != nil {
			return nil, fmt.Errorf("wg dump peer line %d: invalid numeric field", i+1)
		}
		p := LivePeer{
			PublicKey:           f[0],
			PresharedKey:        noneToEmpty(f[1]),
			Endpoint:            noneToEmpty(f[2]),
			AllowedIPs:          noneToEmpty(f[3]),
			LatestHandshake:     hs,
			RxBytes:             rx,
			TxBytes:             tx,
			PersistentKeepalive: f[7],
		}
		peers = append(peers, p)
	}
	return peers, nil
}

func noneToEmpty(s string) string {
	if s == "(none)" {
		return ""
	}
	return s
}
