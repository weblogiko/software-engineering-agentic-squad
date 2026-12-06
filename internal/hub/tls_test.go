package hub

import (
	"crypto/tls"
	"crypto/x509"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func certPaths(t *testing.T) (cert, key string) {
	d := filepath.Join(t.TempDir(), "tls")
	return filepath.Join(d, "hub.crt"), filepath.Join(d, "hub.key")
}

func TestSelfSignedCertCoversIPAndIsReused(t *testing.T) {
	cert, key := certPaths(t)
	ip := net.ParseIP("192.168.1.20")
	now := time.Now()
	fp, created, err := EnsureSelfSignedCert(cert, key, ip, "pi.local", now)
	if err != nil || !created || !strings.Contains(fp, ":") {
		t.Fatalf("create: %q %v %v", fp, created, err)
	}
	fi, _ := os.Stat(key)
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("key mode %v, want 0600", fi.Mode().Perm())
	}
	di, _ := os.Stat(filepath.Dir(key))
	if di.Mode().Perm() != 0o700 {
		t.Fatalf("tls dir mode %v, want 0700", di.Mode().Perm())
	}
	pair, err := tls.LoadX509KeyPair(cert, key)
	if err != nil {
		t.Fatal(err)
	}
	c, _ := x509.ParseCertificate(pair.Certificate[0])
	var hasIP, hasLoop bool
	for _, a := range c.IPAddresses {
		hasIP = hasIP || a.Equal(ip)
		hasLoop = hasLoop || a.Equal(net.IPv4(127, 0, 0, 1))
	}
	if !hasIP || !hasLoop || len(c.DNSNames) != 1 || c.DNSNames[0] != "pi.local" {
		t.Fatalf("SANs wrong: %v %v", c.IPAddresses, c.DNSNames)
	}
	if c.IsCA {
		t.Fatal("must not be a CA")
	}
	if c.NotAfter.Sub(now) < 300*24*time.Hour {
		t.Fatalf("validity too short: %v", c.NotAfter)
	}
	fp2, created2, err := EnsureSelfSignedCert(cert, key, ip, "pi.local", now.Add(24*time.Hour))
	if err != nil || created2 || fp2 != fp {
		t.Fatalf("second call must reuse: %v %v", created2, err)
	}
}

func TestSelfSignedCertReissuedOnIPChangeOrNearExpiry(t *testing.T) {
	cert, key := certPaths(t)
	now := time.Now()
	fp, _, err := EnsureSelfSignedCert(cert, key, net.ParseIP("10.0.0.5"), "", now)
	if err != nil {
		t.Fatal(err)
	}
	fp2, created, _ := EnsureSelfSignedCert(cert, key, net.ParseIP("10.0.0.6"), "", now)
	if !created || fp2 == fp {
		t.Fatal("a new IP needs a new certificate")
	}
	fp3, created, _ := EnsureSelfSignedCert(cert, key, net.ParseIP("10.0.0.6"), "", now.Add(340*24*time.Hour))
	if !created || fp3 == fp2 {
		t.Fatal("a certificate within 30 days of expiry must be renewed")
	}
}

func TestLoadServerTLSRefusesOpenKey(t *testing.T) {
	cert, key := certPaths(t)
	if _, _, err := EnsureSelfSignedCert(cert, key, net.ParseIP("127.0.0.1"), "", time.Now()); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadServerTLS(cert, key)
	if err != nil || cfg.MinVersion < tls.VersionTLS12 {
		t.Fatalf("load: %v", err)
	}
	_ = os.Chmod(key, 0o644)
	if _, err := LoadServerTLS(cert, key); err == nil {
		t.Fatal("a group/world-readable key must be refused")
	}
	// And EnsureSelfSignedCert treats it as invalid rather than trusting it.
	if _, _, err := EnsureSelfSignedCert(cert, key, net.ParseIP("127.0.0.1"), "", time.Now()); err != nil {
		t.Fatalf("should regenerate cleanly: %v", err)
	}
}
