package main

// This file: the embedded prox: its config, certificates and serve policy.

import (
	"fmt"
	"net"
	"os"
	"path/filepath"

	pconfig "github.com/nicois/prox/pkg/config"
	hooks "github.com/nicois/prox/pkg/hooks"
	prox "github.com/nicois/prox/pkg/prox"

	"foxesslocal/deploy"
	"foxesslocal/internal/certgen"
	"foxesslocal/internal/config"
	"foxesslocal/internal/framesvc"
	"foxesslocal/internal/leafhint"
	"foxesslocal/internal/policy"
	"foxesslocal/internal/store"
)

// run builds the full stack from cfg (config load is the caller's).
// Order per the wiring: store → forward state → maintenance window → gateway (with
// the lazy injector that breaks the gw → svc cycle) → frame service
// (registered on the prox pipeline, observer wired to the bus) → API
// → sim → scheduler → HTTP listener. Nothing starts here: Start runs
// the background loops, Shutdown drains them (prox first, then the
// HTTP server, then the store).
// attachCapture wires the prox capture registry to the store (per-
// connection capture persistence, the plan's data path). Chunk byte
// capture (trace contribution) is opt-in and must be set before any
// stream opens — the registry decides per stream at Open (G2).
func attachCapture(p *prox.Prox, st *store.Store, chunkBytesHours int) {
	if chunkBytesHours > 0 {
		p.Capture.EnableBytes()
	}
	st.AttachRegistry(p.Capture)
}

// installIdentityHint wires the captured cloud leaf identity onto local
// sessions (tls.identity_hint). The selector always speaks; prox's live
// mirror overrides it whenever an upstream observation exists.
func installIdentityHint(p *prox.Prox, h *handle) {
	p.SetLeafSelector(leafhint.New(p.Leaves,
		func(kind, detail string) { h.st.RecordAudit(h.clk(), kind, detail) }, nil).Fn())
}

// buildProx builds the run-owned embedded prox (see proxConfig).
func buildProx(cfg *config.Config) (*prox.Prox, error) {
	pcfg, err := proxConfig(cfg)
	if err != nil {
		return nil, err
	}
	return prox.New(pcfg)
}

// proxConfig builds the embedded prox config: the CA material from the
// certgen output, the tproxy port list from the inverter listen
// address, and store-owned persistence (DataRoot "").
func proxConfig(cfg *config.Config) (*pconfig.Config, error) {
	ca, err := certgen.CAMaterial(cfg.Certs.Manifest)
	if err != nil {
		return nil, err
	}
	ports, err := inverterPorts(cfg.Server.InverterListen)
	if err != nil {
		return nil, err
	}
	pcfg := pconfig.Default()
	pcfg.Listen = cfg.Server.InverterListen
	pcfg.Ports = ports
	pcfg.DataRoot = "" // embedded: the foxess store owns persistence
	pcfg.CAPaths = []pconfig.CAPath{{CertPEM: ca.CertPEM, KeyPEM: ca.KeyPEM}}
	pcfg.Isolation = "off"
	pcfg.Rules.Mode = "consumer" // the gate owns all TPROXY rules (C-007)
	upstream, err := upstreamCAs(cfg)
	if err != nil {
		return nil, err
	}
	pcfg.MITM.UpstreamCAs = upstream
	return pcfg, nil
}

// upstreamCAs returns the roots trusted on the upstream (real cloud)
// leg: forward.upstream_cas when set, else the embedded vendor cloud
// root materialised next to the cert manifest (prox takes PEM paths).
func upstreamCAs(cfg *config.Config) ([]string, error) {
	if len(cfg.Forward.UpstreamCAs) > 0 {
		return cfg.Forward.UpstreamCAs, nil
	}
	dir := filepath.Dir(cfg.Certs.Manifest)
	if err := os.MkdirAll(dir, stateDirMode); err != nil {
		return nil, fmt.Errorf("run: cert dir %s: %w", dir, err)
	}
	p := filepath.Join(dir, "cloud-root.pem")
	if err := os.WriteFile(p, deploy.CloudRootPEM, pemFileMode); err != nil {
		return nil, fmt.Errorf("run: %s: %w", p, err)
	}
	return []string{p}, nil
}

// posture maps the forward-mode state to the policy posture (the gate
// is live: an operator mode change re-decides the next frame; an
// active maintenance window overrides everything — both directions).
func (h *handle) posture() policy.Posture {
	mode, _, err := h.fwd.Get()
	if err != nil {
		return policy.Posture{Mode: policy.ModeOff}
	}
	return policy.Posture{Mode: mode, Window: h.maint.Active()}
}

// servePolicy decides the per-connection cloud leg: an active
// maintenance window mirrors everything (the unfettered leg),
// otherwise the forward-mode state decides.
type servePolicy struct{ h *handle }

func (sp servePolicy) Decide(c *hooks.Conn) (framesvc.ServeMode, framesvc.ServeLeg, string, error) {
	if sp.h.maint.Active() {
		return framesvc.ServeMirror, nil, "maintenance window: mirror", nil
	}
	return sp.h.fwd.Decide(c)
}

// inverterPorts derives the tproxy port list from the inverter listen
// address (the cloud channel is one port; the gate scopes to it).
func inverterPorts(listen string) ([]int, error) {
	_, port, err := net.SplitHostPort(listen)
	if err != nil {
		return nil, fmt.Errorf("run: server.inverter_listen %q: %w", listen, err)
	}
	var n int
	_, err = fmt.Sscanf(port, "%d", &n)
	if err != nil || n <= 0 || n > 65535 {
		return nil, fmt.Errorf("run: server.inverter_listen %q: bad port", listen)
	}
	return []int{n}, nil
}

// proxFor is the injected prox (tests), or one built from the config and
// owned by this handle.
func proxFor(cfg *config.Config, o *runOpts) (*prox.Prox, bool, error) {
	if o.prox != nil {
		return o.prox, false, nil
	}
	p, err := buildProx(cfg)
	return p, err == nil, err
}
