package certgen

import (
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"os"
	"path/filepath"
	"time"

	"foxesslocal/internal/emudhra"
)

// Modes of the certificate directory and the files in it.
const (
	dirMode  = 0o700
	fileMode = 0o600
)

// PEMCertificate is the PEM block type of an X.509 certificate.
const PEMCertificate = "CERTIFICATE"

// KeyPair names a CA's certificate and key files.
type KeyPair struct{ CertPEM, KeyPEM string }

// DefaultLeafIP is the bootstrap leaf's iPAddress SAN (certgen requires
// one). Only the CA half of the bootstrap output is used at runtime —
// prox mints the inverter-facing leaf per connection — so this is the
// cloud's primary endpoint for completeness, not a configured identity.
var DefaultLeafIP = netip.MustParseAddr("8.209.116.72")

// CAMaterial derives the prox leaf-mint CA from the certgen output:
// T1 self-signed (cert.pem + key.pem as the one CA — the inverter
// trusts any CA) or T2 small-key (the issuer is the second PEM block of
// cert.pem, the key is the eMudhra small key). T3/T4 do not persist the
// issuer key, so they refuse at startup (the operator re-mints as T1/T2).
func CAMaterial(manifestPath string) (KeyPair, error) {
	m, err := LoadManifest(manifestPath)
	if errors.Is(err, os.ErrNotExist) {
		// First start without a certgen run: self-mint the T2 anchor
		// (embedded G3C public cert + small scalar k) and cache it in
		// the standard location.
		if berr := bootstrapDefaultCA(manifestPath); berr != nil {
			return KeyPair{}, berr
		}
		m, err = LoadManifest(manifestPath)
	}
	if err != nil {
		return KeyPair{}, fmt.Errorf("certgen: manifest: %w (delete the manifest to re-bootstrap, or run certgen)", err)
	}
	dir := filepath.Dir(manifestPath)
	certPath := filepath.Join(dir, "cert.pem")
	certData, err := os.ReadFile(certPath) //nolint:gosec // G304: operator-configured path
	if err != nil {
		return KeyPair{}, fmt.Errorf("certgen: %s: %w", certPath, err)
	}
	switch m.AnchorKind {
	case AnchorSelfSigned:
		return KeyPair{CertPEM: certPath, KeyPEM: filepath.Join(dir, "key.pem")}, nil
	case AnchorSmallKey:
		return smallKeyMaterial(dir, certPath, certData, m.SmallKey)
	case AnchorExtracted, AnchorOwnCA:
		return KeyPair{}, fmt.Errorf("certgen: anchor %s: the issuer key is not persisted by certgen; re-mint as selfsigned or small-key", m.AnchorKind)
	default:
		return KeyPair{}, fmt.Errorf("certgen: unknown anchor kind %s", m.AnchorKind)
	}
}

// smallKeyMaterial derives the T2 small-key CA pair from the certgen
// output. The build writes both files non-atomically; a crash between
// the writes leaves the issuer without its key — rebuild when either
// file is missing.
func smallKeyMaterial(dir, certPath string, certData []byte, smallKey int) (KeyPair, error) {
	issuerPath := filepath.Join(dir, "issuer.pem")
	keyPath := filepath.Join(dir, "issuer-key.pem")
	needBuild := false
	for _, p := range []string{issuerPath, keyPath} {
		if _, err := os.Stat(p); errors.Is(err, os.ErrNotExist) {
			needBuild = true
		}
	}
	if needBuild {
		if err := buildSmallKeyMaterial(certPath, issuerPath, keyPath, certData, smallKey); err != nil {
			return KeyPair{}, err
		}
	}
	return KeyPair{CertPEM: issuerPath, KeyPEM: keyPath}, nil
}

// bootstrapDefaultCA self-mints the T2 small-key anchor when no
// certgen output exists yet: the issuer is the embedded public G3C
// certificate (its key is the small scalar k — derived, never stored),
// the SANs come from [identity]. Output lands in the standard location
// (the [certs] manifest directory) and is reused on later starts
// — the operator never handles cert files. The certgen CLI remains for
// explicit re-mints and the other anchors (T1 self-signed, T3/T4).
func bootstrapDefaultCA(manifestPath string) error {
	issuer, err := emudhra.G3CCert()
	if err != nil {
		return fmt.Errorf("certgen: bootstrap anchor: %w", err)
	}
	k, ok := emudhra.SmallKeyFor(issuer, emudhra.SmallKeys)
	if !ok {
		return fmt.Errorf("certgen: bootstrap anchor: embedded G3C cert is not a small-key intermediate")
	}
	certPEM, keyPEM, m, err := Generate(Options{
		Kind:       AnchorSmallKey,
		IssuerCert: issuer,
		IssuerKey:  emudhra.KeyFromSmallK(k),
		SANIPs:     []netip.Addr{DefaultLeafIP},
	}, time.Now)
	if err != nil {
		return fmt.Errorf("certgen: bootstrap anchor: %w", err)
	}
	dir := filepath.Dir(manifestPath)
	if err := os.MkdirAll(dir, dirMode); err != nil {
		return fmt.Errorf("certgen: bootstrap dir %s: %w", dir, err)
	}
	if err := os.WriteFile(filepath.Join(dir, "cert.pem"), certPEM, fileMode); err != nil {
		return fmt.Errorf("certgen: bootstrap cert.pem: %w", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "key.pem"), keyPEM, fileMode); err != nil {
		return fmt.Errorf("certgen: bootstrap key.pem: %w", err)
	}
	if err := WriteManifest(manifestPath, m); err != nil {
		return fmt.Errorf("certgen: bootstrap manifest: %w", err)
	}
	slog.Info("certgen: no certgen output — bootstrapped the T2 anchor (embedded G3C public cert, small key k) and cached it",
		"cert_manifest_dir", dir, "small_key", k)
	return nil
}

// buildSmallKeyMaterial derives the T2 small-key CA material: the
// issuer is the second CERTIFICATE block of cert.pem (parsed and
// persisted), the key is the eMudhra small key re-marshaled.
func buildSmallKeyMaterial(certPath, issuerPath, keyPath string, certData []byte, smallKey int) error {
	issuer, ok := secondCertPEM(certData)
	if !ok {
		return fmt.Errorf("certgen: %s: no issuer %s block (small-key anchor)", certPath, PEMCertificate)
	}
	block, _ := pem.Decode(issuer)
	if block == nil {
		return fmt.Errorf("certgen: %s: no issuer %s block (small-key anchor)", certPath, PEMCertificate)
	}
	if _, err := x509.ParseCertificate(block.Bytes); err != nil {
		return fmt.Errorf("certgen: %s: bad issuer block: %w", certPath, err)
	}
	//nolint:gosec // G304: the paths are derived from the operator's cert dir
	if err := os.WriteFile(issuerPath, issuer, fileMode); err != nil {
		return fmt.Errorf("certgen: %s: %w", issuerPath, err)
	}
	keyDER, err := x509.MarshalECPrivateKey(emudhra.KeyFromSmallK(smallKey))
	if err != nil {
		return fmt.Errorf("certgen: small-key %d: %w", smallKey, err)
	}

	if err := os.WriteFile(keyPath, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}), fileMode); err != nil {
		return fmt.Errorf("certgen: %s: %w", keyPath, err)
	}
	return nil
}

// secondCertPEM returns the second CERTIFICATE block of a concatenated
// PEM file (the certgen T2 output: leaf + issuer).
func secondCertPEM(data []byte) ([]byte, bool) {
	rest := data
	for {
		var block *pem.Block
		block, rest = pem.Decode(rest)
		if block == nil {
			return nil, false
		}
		if block.Type == PEMCertificate {
			second, _ := pem.Decode(rest)
			if second == nil || second.Type != PEMCertificate {
				return nil, false
			}
			return pem.EncodeToMemory(second), true
		}
	}
}
