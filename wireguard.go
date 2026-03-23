package main

import (
	"bufio"
	"fmt"
	"os"
	"strings"
)

// ParsePeerPublicKey reads wg0.conf and extracts the PublicKey from the [Peer] section.
func ParsePeerPublicKey(confPath string) (string, error) {
	f, err := os.Open(confPath)
	if err != nil {
		return "", fmt.Errorf("opening config: %w", err)
	}
	defer f.Close()

	inPeer := false
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "[Peer]" {
			inPeer = true
			continue
		}
		if strings.HasPrefix(line, "[") {
			inPeer = false
			continue
		}
		if inPeer && strings.HasPrefix(line, "PublicKey") {
			parts := strings.SplitN(line, "=", 2)
			if len(parts) == 2 {
				return strings.TrimSpace(parts[1]), nil
			}
		}
	}

	if err := scanner.Err(); err != nil {
		return "", fmt.Errorf("reading config: %w", err)
	}

	return "", fmt.Errorf("no PublicKey found in [Peer] section")
}

// RewritePeer rewrites the [Peer] section's PublicKey and Endpoint lines,
// preserving all other content (AllowedIPs, PersistentKeepalive, etc.).
// Returns the original file contents for rollback.
func RewritePeer(confPath string, newPubKey, newEndpoint string) (backup []byte, err error) {
	backup, err = os.ReadFile(confPath)
	if err != nil {
		return nil, fmt.Errorf("reading config for backup: %w", err)
	}

	lines := strings.Split(string(backup), "\n")
	var out []string
	inPeer := false

	for _, line := range lines {
		trimmed := strings.TrimSpace(line)

		if trimmed == "[Peer]" {
			inPeer = true
			out = append(out, line)
			continue
		}
		if strings.HasPrefix(trimmed, "[") {
			inPeer = false
			out = append(out, line)
			continue
		}

		if inPeer {
			if strings.HasPrefix(trimmed, "PublicKey") {
				// Preserve original indentation
				prefix := line[:len(line)-len(strings.TrimLeft(line, " \t"))]
				out = append(out, prefix+"PublicKey = "+newPubKey)
				continue
			}
			if strings.HasPrefix(trimmed, "Endpoint") {
				prefix := line[:len(line)-len(strings.TrimLeft(line, " \t"))]
				out = append(out, prefix+"Endpoint = "+newEndpoint)
				continue
			}
		}

		out = append(out, line)
	}

	result := strings.Join(out, "\n")

	if err := os.WriteFile(confPath, []byte(result), 0600); err != nil {
		return backup, fmt.Errorf("writing config: %w", err)
	}

	return backup, nil
}

// RestoreConfig writes the backup content back to the config file.
func RestoreConfig(confPath string, backup []byte) error {
	return os.WriteFile(confPath, backup, 0600)
}
