package hub

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"fmt"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/weblogiko/software-engineering-agentic-squad/internal/secrets"
)

const (
	certLifetime = 365 * 24 * time.Hour
	certRenewIn  = 30 * 24 * time.Hour
)

// EnsureSelfSignedCert makes sure certPath/keyPath hold a valid self-signed
// certificate covering ip (and 127.0.0.1) that does not expire within 30
// days, creating or replacing it if not. It returns the SHA-256 fingerprint
// of the certificate so the user can verify it in the browser. The key file
// is written with mode 0600 in a private directory.
func EnsureSelfSignedCert(certPath, keyPath string, ip net.IP, hostname string, now time.Time) (fingerprint string, created bool, err error) {
	if err := secrets.EnsureDir(filepath.Dir(keyPath)); err != nil {
		return "", false, err
	}
	if fp, ok := validExistingCert(certPath, keyPath, ip, now); ok {
		return fp, false, nil
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return "", false, err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 126))
	if err != nil {
		return "", false, err
	}
	tmpl := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: "squad hub", Organization: []string{"Agentic Squad (self-signed)"}},
		NotBefore:             now.Add(-5 * time.Minute),
		NotAfter:              now.Add(certLifetime),
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		IPAddresses:           uniqueIPs(ip, net.IPv4(127, 0, 0, 1)),
	}
	if hostname != "" {
		tmpl.DNSNames = []string{hostname}
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return "", false, err
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return "", false, err
	}
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
	if err := secrets.Write(keyPath, secrets.New(strings.TrimSpace(string(keyPEM)))); err != nil {
		return "", false, err
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	if err := os.WriteFile(certPath, certPEM, 0o644); err != nil {
		return "", false, err
	}
	return fingerprintOf(der), true, nil
}

func uniqueIPs(ips ...net.IP) []net.IP {
	var out []net.IP
	for _, ip := range ips {
		dup := false
		for _, o := range out {
			if o.Equal(ip) {
				dup = true
			}
		}
		if !dup && ip != nil {
			out = append(out, ip)
		}
	}
	return out
}

func fingerprintOf(der []byte) string {
	sum := sha256.Sum256(der)
	h := strings.ToUpper(hex.EncodeToString(sum[:]))
	parts := make([]string, 0, 32)
	for i := 0; i < len(h); i += 2 {
		parts = append(parts, h[i:i+2])
	}
	return strings.Join(parts, ":")
}

func validExistingCert(certPath, keyPath string, ip net.IP, now time.Time) (string, bool) {
	if _, err := secrets.Read(keyPath); err != nil {
		return "", false
	}
	pair, err := tls.LoadX509KeyPair(certPath, keyPath)
	if err != nil || len(pair.Certificate) == 0 {
		return "", false
	}
	c, err := x509.ParseCertificate(pair.Certificate[0])
	if err != nil {
		return "", false
	}
	if now.Add(certRenewIn).After(c.NotAfter) || now.Before(c.NotBefore) {
		return "", false
	}
	for _, have := range c.IPAddresses {
		if have.Equal(ip) {
			return fingerprintOf(pair.Certificate[0]), true
		}
	}
	return "", false
}

// LoadServerTLS builds the UI's TLS configuration from the key pair on disk.
// The key file must be private (see secrets.Read).
func LoadServerTLS(certPath, keyPath string) (*tls.Config, error) {
	if _, err := secrets.Read(keyPath); err != nil {
		return nil, fmt.Errorf("tls key: %w", err)
	}
	pair, err := tls.LoadX509KeyPair(certPath, keyPath)
	if err != nil {
		return nil, err
	}
	return &tls.Config{Certificates: []tls.Certificate{pair}, MinVersion: tls.VersionTLS12}, nil
}
