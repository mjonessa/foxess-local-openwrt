package proxconformance

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/nicois/prox/pkg/capture"
	"github.com/nicois/prox/pkg/chanpipe"
	"github.com/nicois/prox/pkg/hooks"

	"github.com/stretchr/testify/require"
)

// TestR7a_IPSNIMinting: IP-SNI minting works on the pin, in the two
// levels the test seams allow:
//
//  1. full flow: a client dialing the cloud endpoint by raw IP (no SNI in
//     the ClientHello — Go's stdlib client suppresses the SNI extension
//     for IP-literal ServerNames, crypto/tls hostnameInSNI; the real
//     inverter, an OpenSSL client, does send SNI=IP) completes the MITM:
//     the forged leaf is minted from the original destination and carries
//     the dst IP as an iPAddress SAN (the client verified it — otherwise
//     the handshake would have failed), and the capture record carries
//     TLSInfo with result "success";
//  2. minting seam: the leaf minter given an IP-literal SNI (the inverter's
//     dial shape, including the Aliyun failover IP set) mints a leaf whose
//     SANs include that IP.
//
// sniff's SNI parse is byte-generic (no hostname assumption), so the
// hostname-SNI plumbing is exercised end-to-end in TestR1.
func TestR7a_IPSNIMinting(t *testing.T) {
	const c2sPayload = "R7-c2s"
	const s2cPayload = "R7-s2c"

	reg := capture.NewRegistry()
	var stream *capture.Stream
	reg.OnConnection(func(s *capture.Stream) { stream = s })
	h := newTLSHarness(t, reg, dstIP)
	state, err := runTLSFlow(t, h, c2sPayload, s2cPayload)
	require.NoError(t, err)

	// Level 1: the forged leaf for the IP dial carries the IP SAN.
	require.NotEmpty(t, state.PeerCertificates)
	leaf, err := x509.ParseCertificate(state.PeerCertificates[0].Raw)
	require.NoError(t, err)
	require.Contains(t, leaf.IPAddresses, net.ParseIP(dstIP).To4(),
		"forged leaf must carry the dst IP as an iPAddress SAN")

	require.NotNil(t, stream)
	<-stream.Wait()
	info := stream.Info()
	require.NotNil(t, info.TLS, "the TLS outcome must be attached to the record")
	require.Equal(t, "success", info.TLS.Result)
	require.NotZero(t, info.TLS.Version)

	// Level 2: SNI = IP literal (a distinct failover-set IP, so the mint
	// is fresh, not the cached leaf from level 1) mints an iPAddress SAN.
	cert, err := h.ladder.Leaves.Leaf(failoverIP, failoverIP, time.Now())
	require.NoError(t, err)
	leaf2, err := x509.ParseCertificate(cert.Certificate[0])
	require.NoError(t, err)
	require.Contains(t, leaf2.IPAddresses, net.ParseIP(failoverIP).To4(),
		"IP-literal SNI must mint an iPAddress SAN")
}

// TestR7b_CertSelectionCallback pins the leaf-selector contract on the
// pin: the consumer callback is consulted per TLS flow before the
// built-in minter, receives the client offer (host = SNI, dst = dialed
// IP) and is authoritative when it speaks; (nil, nil) falls through to
// the minter.
//
// The flows run in ServeLocal mode — the production shape of an identity
// hint (a local session with no upstream leg): with a live upstream leg
// the mirror adapters replace the served certs with a re-mint of the
// upstream identity, so the selector's leaf would never reach the device.
// Three flows carry hostname SNIs; the selector answers each with a leaf
// pre-minted under a distinct CA, and each flow's forged leaf must chain
// under exactly the CA chosen for its SNI (each client trusts only its
// own CA pool, so a misrouted leaf fails the handshake instead of
// passing unnoticed). A fourth flow dials with an IP-literal ServerName:
// Go's stdlib client suppresses the SNI extension for IP literals
// (crypto/tls hostnameInSNI), so the IP-literal form of the offer reaches
// the selector as dst with an empty host — the real inverter, an OpenSSL
// client, sends SNI=IP and prox passes it through as host. There the
// selector stays silent and the built-in minter serves.
func TestR7b_CertSelectionCallback(t *testing.T) {
	snis := []string{"r7b-a.example", "r7b-b.example", "r7b-c.example"}
	cas, choices := r7bLeafChoices(t, snis)
	var mu sync.Mutex
	type offer struct{ host, dst string }
	var offers []offer
	record := func(host, dst string) {
		mu.Lock()
		defer mu.Unlock()
		offers = append(offers, offer{host, dst})
	}
	selector := func(host, dst string) (*tls.Certificate, error) {
		record(host, dst)
		return choices[host], nil // unknown offers (empty host) fall through
	}

	// The last flow's ServerName is an IP literal: suppressed on the wire,
	// so the offer arrives with an empty host and the dialed IP as dst.
	flows := append(append([]string{}, snis...), dstIP)
	for i, sni := range flows {
		r7bOneFlow(t, i, sni, cas, selector)
	}

	mu.Lock()
	defer mu.Unlock()
	require.Len(t, offers, len(flows))
	for i, sni := range snis {
		require.Equal(t, offer{sni, dstIP}, offers[i],
			"the selector must receive the client SNI offer verbatim")
	}
	require.Equal(t, offer{"", dstIP}, offers[len(snis)],
		"the IP-literal dial reaches the selector as an empty host and the dialed IP as dst")
}

// r7bLeafChoices pre-mints one leaf per SNI under its own CA.
func r7bLeafChoices(t *testing.T, snis []string) ([]*testCA, map[string]*tls.Certificate) {
	t.Helper()
	cas := make([]*testCA, len(snis))
	choices := map[string]*tls.Certificate{}
	for i, sni := range snis {
		ca := newTestCA(t, fmt.Sprintf("r7b-ca-%d", i))
		cas[i] = ca
		certs, err := newLeafProvider(t, ca).Leaves(sni, sni, time.Now())
		require.NoError(t, err)
		require.NotEmpty(t, certs)
		choices[sni] = &certs[0]
	}
	return cas, choices
}

// r7bConsumer is the local-leg side of one flow: read the client's bytes,
// answer with s2c.
func r7bConsumer(t *testing.T, other net.Conn, c2s, s2c string) chan error {
	t.Helper()
	done := make(chan error, 1)
	go func() {
		buf := make([]byte, len(c2s))
		if _, err := io.ReadFull(other, buf); err != nil {
			done <- err
			return
		}
		if string(buf) != c2s {
			done <- fmt.Errorf("local leg got %q, want %q", buf, c2s)
			return
		}
		_, err := other.Write([]byte(s2c))
		done <- err
	}()
	return done
}

// r7bOneFlow drives one ServeLocal flow and asserts its forged leaf chains
// under the CA the selector chose for the offer (the ladder CA when the
// selector stays silent).
func r7bOneFlow(t *testing.T, i int, sni string, cas []*testCA,
	selector func(string, string) (*tls.Certificate, error),
) {
	t.Helper()
	const c2sPayload = "R7b-c2s"
	const s2cPayload = "R7b-s2c"
	ladderCA := newTestCA(t, fmt.Sprintf("r7b-ladder-%d", i))
	clientRoots := ladderCA.pool()
	if i < len(cas) {
		clientRoots = cas[i].pool()
	}
	leg, other := chanpipe.New()
	l := newLadder(t, capture.NewRegistry(),
		localServing{dec: hooks.ServeDecision{Mode: hooks.ServeLocal, Local: leg}})
	l.Leaves = newLeafProvider(t, ladderCA)
	l.LeafSelector = selector
	l.Dial = func(net.Addr) (net.Conn, error) {
		return nil, errors.New("no upstream dial in ServeLocal mode")
	}
	serverEnd, clientEnd := chanpipe.New()
	serveErr := make(chan error, 1)
	go func() { serveErr <- l.Serve(&addrShim{Conn: serverEnd, remote: clientAddr()}, dstAddr()) }()
	consumerDone := r7bConsumer(t, other, c2sPayload, s2cPayload)
	client := tls.Client(clientEnd, &tls.Config{ServerName: sni, RootCAs: clientRoots})
	require.NoError(t, client.Handshake())
	state := client.ConnectionState()
	_, err := client.Write([]byte(c2sPayload))
	require.NoError(t, err)
	got := make([]byte, len(s2cPayload))
	_, err = io.ReadFull(client, got)
	require.NoError(t, err)
	require.Equal(t, s2cPayload, string(got))
	require.NoError(t, <-consumerDone)
	_ = other.Close()
	_ = client.Close()
	require.NoError(t, <-serveErr)
	require.NotEmpty(t, state.PeerCertificates)
	leaf, err := x509.ParseCertificate(state.PeerCertificates[0].Raw)
	require.NoError(t, err)
	want := ladderCA.cert.Subject.String()
	if i < len(cas) {
		want = cas[i].cert.Subject.String()
	}
	require.Equal(t, want, leaf.Issuer.String(),
		"flow %q must chain under the CA the selector chose", sni)
}

// localServing serves every flow locally on a fixed leg: the ServeLocal
// shape an identity hint runs in (no upstream leg, so the mirror adapters
// never replace the selector's leaf).
type localServing struct{ dec hooks.ServeDecision }

func (localServing) Filter() hooks.Match                                { return hooks.Match{} }
func (localServing) OnOpen(*hooks.Conn, *hooks.HookConn) hooks.Result   { return hooks.Result{} }
func (localServing) OnData(*hooks.Conn, hooks.Dir, []byte) hooks.Result { return hooks.Result{} }
func (localServing) OnClose(*hooks.Conn, string)                        {}
func (s localServing) Serve(*hooks.Conn) (hooks.ServeDecision, error)   { return s.dec, nil }
