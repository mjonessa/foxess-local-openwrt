package leafhint

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"log/slog"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nicois/prox/pkg/config"
	"github.com/nicois/prox/pkg/tlsutil"

	"github.com/stretchr/testify/require"
)

func TestTemplateCarriesCloudIdentity(t *testing.T) {
	tmpl := Template("203.0.113.9")
	require.Equal(t, "monitor", tmpl.Subject.CommonName)
	require.Equal(t, []string{"CN"}, tmpl.Subject.Country)
	require.Equal(t, []string{"JiangSu"}, tmpl.Subject.Province)
	require.Equal(t, []string{"Wuxi"}, tmpl.Subject.Locality)
	require.Equal(t, []string{"FoxESS"}, tmpl.Subject.Organization)
	require.Equal(t, cloudNotBefore, tmpl.NotBefore)
	require.Equal(t, cloudNotAfter, tmpl.NotAfter)
	require.Equal(t, cloudDNS, tmpl.DNSNames)
	for _, s := range cloudIPs {
		require.Contains(t, tmpl.IPAddresses, net.ParseIP(s), "cloud SAN set must carry %s", s)
	}
	require.Contains(t, tmpl.IPAddresses, net.ParseIP("203.0.113.9"),
		"the dialed dst must be unioned into the SANs")
	require.True(t, strings.HasPrefix(string(tmpl.Raw), rawPrefix),
		"synthetic Raw must be namespaced per dst")
}

// The SAN union dedups: a dst already in the cloud set must not appear twice.
func TestSANUnionDedups(t *testing.T) {
	tmpl := Template(cloudIPs[0])
	seen := map[string]int{}
	for _, ip := range tmpl.IPAddresses {
		seen[ip.String()]++
	}
	require.Len(t, tmpl.IPAddresses, len(cloudIPs))
	require.Equal(t, 1, seen[net.ParseIP(cloudIPs[0]).String()])
}

// LeavesMirror caches by sha256(real.Raw): identical Raw across dsts would
// hand every destination the first minted leaf and silently defeat the union.
func TestRawUniquePerDst(t *testing.T) {
	a, b := Template("198.51.100.1"), Template("198.51.100.2")
	require.NotEqual(t, string(a.Raw), string(b.Raw))
}

// chooseRSA picks by public-key type, never by position.
func TestChooseRSAByTypeNotPosition(t *testing.T) {
	ecKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	ecLeaf := fakeLeaf(t, &ecKey.PublicKey, ecKey)
	rsaLeaf := fakeLeaf(t, &rsaKey.PublicKey, rsaKey)
	ecCert := tls.Certificate{Certificate: [][]byte{ecLeaf.Raw}, Leaf: ecLeaf}
	rsaCert := tls.Certificate{Certificate: [][]byte{rsaLeaf.Raw}, Leaf: rsaLeaf}

	for _, order := range [][]tls.Certificate{{ecCert, rsaCert}, {rsaCert, ecCert}} {
		pick := chooseRSA(order)
		require.NotNil(t, pick)
		_, ok := pick.Leaf.PublicKey.(*rsa.PublicKey)
		require.True(t, ok, "the RSA candidate must win regardless of order")
	}
	only := chooseRSA([]tls.Certificate{ecCert})
	require.NotNil(t, only, "with no RSA candidate the first parseable leaf is the fallback")
}

func fakeLeaf(t *testing.T, pub crypto.PublicKey, signer crypto.Signer) *x509.Certificate {
	t.Helper()
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(7), Subject: pkix.Name{CommonName: "fake"}}
	tmpl.BasicConstraintsValid = true
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, pub, signer)
	require.NoError(t, err)
	leaf, err := x509.ParseCertificate(der)
	require.NoError(t, err)
	return leaf
}

func TestSelectorStaysSilentWhenMirroringIsLive(t *testing.T) {
	called := false
	var audit []string
	s := New(errProvider{&called}, func() (bool, string) { return true, "forward=telemetry_only" },
		func(kind, detail string) { audit = append(audit, kind+": "+detail) },
		slog.New(slog.DiscardHandler))
	cert, err := s.Fn()("host", "198.51.100.1")
	require.NoError(t, err)
	require.Nil(t, cert, "(nil, nil) falls through to the built-in minter")
	require.False(t, called, "the live-mirror posture must short-circuit before minting")
	// Silence is a decision, not an absence: a report must be able to tell
	// "dormant by design" from "broken".
	require.Len(t, audit, 1)
	require.Equal(t, "hint: silent host=host dst=198.51.100.1 forward=telemetry_only", audit[0])
}

type errProvider struct{ called *bool }

func (e errProvider) LeavesMirror(*x509.Certificate, time.Time) ([]tls.Certificate, error) {
	*e.called = true
	return nil, errors.New("boom")
}

// A mirror failure must not fail the flow: fall through, and say why.
func TestSelectorFallsBackAndAuditsOnMirrorError(t *testing.T) {
	var audit []string
	called := false
	s := New(errProvider{&called}, func() (bool, string) { return false, "" },
		func(kind, detail string) { audit = append(audit, kind+": "+detail) },
		slog.New(slog.DiscardHandler))
	cert, err := s.Fn()("host", "198.51.100.1")
	require.NoError(t, err)
	require.Nil(t, cert)
	require.True(t, called)
	require.Len(t, audit, 1)
	require.Contains(t, audit[0], "mirror failed")
	require.Contains(t, audit[0], "built-in minter")
}

// End-to-end against the real provider: the synthesized template mirrors
// through tlsutil's tested signing path under our CA, per-dst leaves stay
// distinct (the cache landmine), and the RSA candidate wins.
func TestSelectorMintsWithRealProvider(t *testing.T) {
	ca := newCA(t)
	prov := newProvider(t, ca)
	var audit []string
	s := New(prov, func() (bool, string) { return false, "" },
		func(_, detail string) { audit = append(audit, detail) },
		slog.New(slog.DiscardHandler))

	for _, dst := range []string{"198.51.100.1", "198.51.100.2"} {
		cert, err := s.Fn()("host", dst)
		require.NoError(t, err)
		require.NotNil(t, cert)
		require.Equal(t, ca.cert.Subject.String(), cert.Leaf.Issuer.String(),
			"the leaf must chain under our intermediate (T2 anchor)")
		_, ok := cert.Leaf.PublicKey.(*rsa.PublicKey)
		require.True(t, ok, "the RSA candidate matches the cloud leaf key type")
		got := make([]string, 0, len(cert.Leaf.IPAddresses))
		for _, ip := range cert.Leaf.IPAddresses {
			got = append(got, ip.String())
		}
		require.Contains(t, got, dst)
		require.Len(t, got, len(cloudIPs)+1)
		require.Equal(t, "monitor", cert.Leaf.Subject.CommonName)
	}
	require.Len(t, audit, 2)
	require.Contains(t, audit[0], "spoke")
	require.Contains(t, audit[0], "key=rsa-2048")
}

func newCA(t *testing.T) *struct {
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
} {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "leafhint-test-ca"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(48 * time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	require.NoError(t, err)
	cert, err := x509.ParseCertificate(der)
	require.NoError(t, err)
	return &struct {
		cert *x509.Certificate
		key  *ecdsa.PrivateKey
	}{cert: cert, key: key}
}

func newProvider(t *testing.T, ca *struct {
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
},
) *tlsutil.Provider {
	t.Helper()
	dir := t.TempDir()
	certPEM := filepath.Join(dir, "ca-cert.pem")
	keyPEM := filepath.Join(dir, "ca-key.pem")
	certOut := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ca.cert.Raw})
	keyDER, err := x509.MarshalECPrivateKey(ca.key)
	require.NoError(t, err)
	keyOut := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
	require.NoError(t, os.WriteFile(certPEM, certOut, 0o600))
	require.NoError(t, os.WriteFile(keyPEM, keyOut, 0o600))
	p, err := tlsutil.NewProvider([]config.CAPath{{CertPEM: certPEM, KeyPEM: keyPEM}},
		config.MITM{ValidityDays: 365})
	require.NoError(t, err)
	return p
}
