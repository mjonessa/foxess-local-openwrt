// Package leafhint presents the captured cloud leaf identity on local
// sessions: when a TLS flow has no upstream leg to mirror live (forward
// mode off, no maintenance window), the selector hands prox's tested
// CA-chained mirror (tlsutil.Provider.LeavesMirror) a synthesized template
// carrying the real cloud leaf's identity metadata — subject DN, SAN set,
// validity window — with the dialed destination IP unioned into the SANs.
// The union is a coverage guarantee, not fidelity theatre: the single
// dialed-IP SAN is the only leaf shape ever observed accepted (profile §2),
// and LeavesMirror copies SANs verbatim from the template.
//
// Two prox internals shape this package:
//
//   - LeavesMirror caches by sha256(real.Raw) and the cache window follows
//     the mirrored validity, so a synthesized template must carry
//     per-dst-unique Raw bytes (only hashed, never parsed by the mirror
//     path) or every destination would silently reuse the first leaf.
//   - The selector contract (proxy.Ladder.LeafSelector): (cert, nil) is
//     authoritative, (nil, nil) falls through to the built-in minter, so
//     both the posture gate and every failure path return (nil, nil) and
//     say so in the log/audit instead of failing the flow.
package leafhint

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/asn1"
	"fmt"
	"log/slog"
	"math/big"
	"net"
	"time"
)

// The cloud leaf's identity as captured (profile §2.1): self-signed
// (SHA-256 0ff6d2d0b548f0a03dced31ce7621a8c9497bdc074d723bc152094e4d299c1b7,
// the profile §8 closed item), C=CN, ST=JiangSu, L=Wuxi, O=FoxESS,
// CN=monitor, RSA-2048, valid 2024-06-14 → 2124-05-21, SAN = the 11-IP
// failover set plus two wildcards. Public material; no
// installation-identifying data.
var (
	cloudIPs = []string{
		"8.209.116.72", "8.209.80.124", "47.91.86.144", "8.211.20.96",
		"8.209.79.219", "47.254.142.98", "47.254.159.190", "101.133.233.208",
		"47.102.203.29", "139.224.232.119", "139.196.46.234",
	}
	cloudDNS = []string{"*.maitian-yun.com", "*.foxesscloud.com"}

	cloudNotBefore = time.Date(2024, 6, 14, 0, 0, 0, 0, time.UTC)
	cloudNotAfter  = time.Date(2124, 5, 21, 0, 0, 0, 0, time.UTC)
)

// rawPrefix namespaces the synthetic cache key; the bytes are hashed only.
const rawPrefix = "leafhint:"

// serialBits is the entropy width of the synthesized leaf serials.
const serialBits = 128

// cloudSubjectDER is the DER encoding of the cloud leaf subject DN in the
// profile §2.1 order (C=CN, ST=JiangSu, L=Wuxi, O=FoxESS, CN=monitor).
// LeavesMirror copies RawSubject verbatim into the minted leaf, so the
// synthesized template must carry the DN as DER, not just as a struct.
var cloudSubjectDER = mustMarshalSubject()

func mustMarshalSubject() []byte {
	rdn := func(oid []int, value string) pkix.RelativeDistinguishedNameSET {
		return []pkix.AttributeTypeAndValue{{Type: oid, Value: value}}
	}
	der, err := asn1.Marshal(pkix.RDNSequence{
		rdn([]int{2, 5, 4, 6}, "CN"),      // C
		rdn([]int{2, 5, 4, 8}, "JiangSu"), // ST
		rdn([]int{2, 5, 4, 7}, "Wuxi"),    // L
		rdn([]int{2, 5, 4, 10}, "FoxESS"), // O
		rdn([]int{2, 5, 4, 3}, "monitor"), // CN
	})
	if err != nil {
		panic("leafhint: marshal cloud subject DN: " + err.Error())
	}
	return der
}

// Template synthesizes the LeavesMirror input for a flow dialing dst: the
// cloud identity with dst unioned into the SANs. Raw is per-dst unique so
// the provider cache keys on the destination, not on an empty hash.
func Template(dst string) *x509.Certificate {
	tmpl := &x509.Certificate{
		SerialNumber: serial(),
		Subject: pkix.Name{
			Country:      []string{"CN"},
			Province:     []string{"JiangSu"},
			Locality:     []string{"Wuxi"},
			Organization: []string{"FoxESS"},
			CommonName:   "monitor",
		},
		NotBefore:             cloudNotBefore,
		NotAfter:              cloudNotAfter,
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:              cloudDNS,
		RawSubject:            cloudSubjectDER,
		Raw:                   []byte(rawPrefix + dst),
		BasicConstraintsValid: true,
	}
	seen := make(map[string]bool, len(cloudIPs)+1)
	for _, s := range append(append([]string{}, cloudIPs...), dst) {
		ip := net.ParseIP(s)
		if ip == nil || seen[ip.String()] {
			continue
		}
		seen[ip.String()] = true
		tmpl.IPAddresses = append(tmpl.IPAddresses, ip)
	}
	return tmpl
}

// serial is a fresh random 128-bit serial; the mirror copies it verbatim.
func serial() *big.Int {
	n, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), serialBits))
	if err != nil {
		return big.NewInt(1)
	}
	return n
}

// chooseRSA picks the RSA candidate by inspecting the leaf public key,
// never by position: the minter's order ("ECDSA then RSA") is an
// implementation detail. Falls back to the first parseable leaf.
func chooseRSA(certs []tls.Certificate) *tls.Certificate {
	var fallback *tls.Certificate
	for i := range certs {
		leaf := certs[i].Leaf
		if leaf == nil || leaf.PublicKey == nil {
			continue
		}
		if _, ok := leaf.PublicKey.(*rsa.PublicKey); ok {
			return &certs[i]
		}
		if fallback == nil {
			fallback = &certs[i]
		}
	}
	return fallback
}

// Provider is the slice of tlsutil.Provider the selector uses.
type Provider interface {
	LeavesMirror(observed *x509.Certificate, now time.Time) ([]tls.Certificate, error)
}

// Selector builds the proxy.Ladder.LeafSelector callback. gate reports
// whether live mirroring serves this flow (forward mode not off, or an
// active maintenance window): then the selector stays silent — audited,
// with the reason, so dormancy is evidence rather than absence — and
// prox's live observation, fresher than any baked-in copy, decides the
// leaf.
type Selector struct {
	prov  Provider
	gate  func() (silent bool, reason string)
	audit func(kind, detail string)
	log   *slog.Logger
	now   func() time.Time
}

// New wires a selector; gate reports silence and its reason, audit may
// be nil (log still fires).
func New(prov Provider, gate func() (bool, string), audit func(kind, detail string), log *slog.Logger) *Selector {
	if log == nil {
		log = slog.Default()
	}
	return &Selector{prov: prov, gate: gate, audit: audit, log: log, now: time.Now}
}

// Fn returns the LeafSelector callback. Every non-speaking path logs and
// audits why, so a future failure report carries the decision trail
// without needing a pcap.
func (s *Selector) Fn() func(host, dst string) (*tls.Certificate, error) {
	return func(host, dst string) (*tls.Certificate, error) {
		if s.gate != nil {
			if silent, reason := s.gate(); silent {
				s.auditf(fmt.Sprintf("silent host=%s dst=%s %s", host, dst, reason))
				return nil, nil
			}
		}
		certs, err := s.prov.LeavesMirror(Template(dst), s.now())
		if err != nil {
			s.note(host, dst, fmt.Sprintf("mirror failed err=%s; built-in minter", err))
			return nil, nil
		}
		pick := chooseRSA(certs)
		if pick == nil || pick.Leaf == nil {
			s.note(host, dst, "no usable candidate leaf; built-in minter")
			return nil, nil
		}
		bits := 0
		if k, ok := pick.Leaf.PublicKey.(*rsa.PublicKey); ok {
			bits = k.N.BitLen()
		}
		s.auditf(fmt.Sprintf("spoke host=%s dst=%s key=rsa-%d ips=%d dns=%d serial=%s",
			host, dst, bits, len(pick.Leaf.IPAddresses), len(pick.Leaf.DNSNames),
			pick.Leaf.SerialNumber.String()))
		return pick, nil
	}
}

// note logs and audits a fallback decision at warn level.
func (s *Selector) note(host, dst, reason string) {
	s.log.Warn("identity hint: falling back to built-in minter",
		"host", host, "dst", dst, "reason", reason)
	s.auditf(fmt.Sprintf("%s host=%s dst=%s", reason, host, dst))
}

// auditf writes one audit row when an audit sink is wired.
func (s *Selector) auditf(detail string) {
	if s.audit == nil {
		return
	}
	s.audit("hint", detail)
}
