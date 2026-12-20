package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParsePeerConfig(t *testing.T) {
	conf := "[Interface]\nPrivateKey = x\n\n[Peer]\nPublicKey = " + testKey(1) +
		"\nAllowedIPs = 0.0.0.0/0, ::/0\nEndpoint = 1.2.3.4:51820\nPersistentKeepalive = 25\n"
	pc, err := ParsePeerConfig([]byte(conf))
	if err != nil {
		t.Fatal(err)
	}
	if pc.PublicKey != testKey(1) || pc.AllowedIPs != "0.0.0.0/0,::/0" || pc.Endpoint != "1.2.3.4:51820" || pc.PersistentKeepalive != "25" {
		t.Fatalf("unexpected %+v", pc)
	}
}

func TestRewritePeerContent(t *testing.T) {
	orig := "[Interface]\nPrivateKey = keep\nAddress = 10.64.1.2/32\n\n[Peer]\n  PublicKey = old\nPresharedKey = secret\nAllowedIPs = 0.0.0.0/0\nEndpoint = 1.1.1.1:51820\n"
	out, err := RewritePeerContent([]byte(orig), "new", "2.2.2.2:51820")
	if err != nil {
		t.Fatal(err)
	}
	s := string(out)
	for _, want := range []string{"PrivateKey = keep", "  PublicKey = new", "Endpoint = 2.2.2.2:51820", "AllowedIPs = 0.0.0.0/0", "Address = 10.64.1.2/32"} {
		if !strings.Contains(s, want) {
			t.Errorf("missing %q in:\n%s", want, s)
		}
	}
	if strings.Contains(s, "secret") || strings.Contains(s, "old") {
		t.Errorf("stale peer data left in:\n%s", s)
	}

	if _, err := RewritePeerContent([]byte(orig+"\n[Peer]\nPublicKey = b\n"), "n", "e"); err == nil {
		t.Error("expected error for multiple peers")
	}
	if _, err := RewritePeerContent([]byte("[Interface]\n"), "n", "e"); err == nil {
		t.Error("expected error without peer")
	}
}

func TestWriteFileAtomicPreservesModeAndLeavesNoTemp(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "wg0.conf")
	if err := os.WriteFile(p, []byte("old"), 0640); err != nil {
		t.Fatal(err)
	}
	if err := WriteFileAtomic(p, []byte("new"), 0600); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(p)
	fi, _ := os.Stat(p)
	if string(b) != "new" || fi.Mode().Perm() != 0640 {
		t.Fatalf("content=%q mode=%v", b, fi.Mode().Perm())
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 {
		t.Fatalf("temp files left behind: %v", entries)
	}
}

func TestWriteFileAtomicFailureKeepsOriginal(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
	dir := t.TempDir()
	p := filepath.Join(dir, "wg0.conf")
	os.WriteFile(p, []byte("old"), 0600)
	os.Chmod(dir, 0500)
	defer os.Chmod(dir, 0700)
	if err := WriteFileAtomic(p, []byte("new"), 0600); err == nil {
		t.Fatal("expected error")
	}
	if b, _ := os.ReadFile(p); string(b) != "old" {
		t.Fatalf("original changed: %q", b)
	}
}

func TestParseWgDump(t *testing.T) {
	out := "PRIV\tPUB\t0\toff\n" +
		testKey(1) + "\t(none)\t1.2.3.4:51820\t0.0.0.0/0,::/0\t1700000000\t10\t20\t25\n" +
		testKey(2) + "\tPSK\t(none)\t(none)\t0\t0\t0\toff\n"
	peers, err := ParseWgDump([]byte(out))
	if err != nil {
		t.Fatal(err)
	}
	if len(peers) != 2 {
		t.Fatalf("got %d peers", len(peers))
	}
	p := peers[0]
	if p.PresharedKey != "" || p.Endpoint != "1.2.3.4:51820" || p.LatestHandshake != 1700000000 || p.RxBytes != 10 || p.TxBytes != 20 || p.PersistentKeepalive != "25" {
		t.Errorf("unexpected peer %+v", p)
	}
	if peers[1].PresharedKey != "PSK" || peers[1].Endpoint != "" || peers[1].AllowedIPs != "" {
		t.Errorf("unexpected peer %+v", peers[1])
	}
	if _, err := ParseWgDump([]byte("PRIV\tPUB\t0\toff\nbroken\tline\n")); err == nil {
		t.Error("expected error on malformed line")
	}
}
