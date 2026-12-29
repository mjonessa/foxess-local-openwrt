// run.go: the plan-2 host — embedded prox (the inverter's cloud channel
// on 14431) wired into the frame service, the command gateway, the REST
// + SSE API, the sim surface, the forward-mode machine, and the
// force-charge scheduler. One process, one stack (C-006).
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"sync"
	"time"

	prox "github.com/nicois/prox/pkg/prox"

	apispec "foxesslocal/api"
	"foxesslocal/internal/api"
	"foxesslocal/internal/config"
	"foxesslocal/internal/device"
	"foxesslocal/internal/diskspace"
	"foxesslocal/internal/forward"
	"foxesslocal/internal/framesvc"
	"foxesslocal/internal/fwstore"
	"foxesslocal/internal/gateway"
	"foxesslocal/internal/guard"
	"foxesslocal/internal/liveness"
	"foxesslocal/internal/mcp"
	"foxesslocal/internal/notify"
	"foxesslocal/internal/policy"
	"foxesslocal/internal/proxpin"
	"foxesslocal/internal/scan"
	"foxesslocal/internal/settings"
	"foxesslocal/internal/sim"
	"foxesslocal/internal/siteclock"
	"foxesslocal/internal/store"
	"foxesslocal/internal/update"
	"foxesslocal/internal/web"
	"foxesslocal/internal/wincap"
)

// version is the build tag (-ldflags "-X main.version=…"); "dev" for a
// plain build.
var version = "dev"

// runOption customises run (the smoke injects a pre-built prox and a
// virtual clock; production passes none).
type runOption func(*runOpts)

// maxStreams caps concurrent live-update (SSE) streams: a household's
// browsers and Home Assistant need a handful (audit S6).
const maxStreams = 32

// httpReadHeaderTimeout bounds the HTTP header read (slowloris guard).
const httpReadHeaderTimeout = 10 * time.Second

// pemFileMode is the mode of the vendor root written for prox.
const pemFileMode = 0o600

// stateDirMode is the mode of a directory made in the state directory.
const stateDirMode = 0o700

type runOpts struct {
	prox *prox.Prox
	// storeOpen overrides store.Open (the smoke needs pool headroom:
	// a bubble reader must never park on the pool while the
	// root-group flusher holds a conn).
	storeOpen func(string, string) (*store.Store, error)
	// gateLib overrides the gate files' directory (gateLibDir): a test
	// must not read the host's own install
	gateLib string
}

func withProx(p *prox.Prox) runOption {
	return func(o *runOpts) { o.prox = p }
}

func withStoreOpen(f func(string, string) (*store.Store, error)) runOption {
	return func(o *runOpts) { o.storeOpen = f }
}

func withGateLib(dir string) runOption {
	return func(o *runOpts) { o.gateLib = dir }
}

// handle is the built stack (the smoke drives its ladder and REST
// surface; runCmd serves it for the process lifetime).
type handle struct {
	capt      *wincap.Capturer   // maintenance-window captures
	fw        *fwstore.Store     // the cloud's firmware files, kept (D-035)
	notifier  *notify.Notifier   // outbound notifications (F2)
	clockSync *siteclock.Syncer  // keeps the inverter's clock (D-027)
	apiSrv    *api.Server        // the API (its schedule-override expiry loop runs in Start)
	grid      gridWatch          // grid lost / restored, from the inverter state
	soc       socWatch           // the battery alerts, from the state of charge
	full      fullChargeWatch    // the battery's full charges, from its snapshots
	energy    energyWatch        // the lifetime energy counters
	pprof     *http.Server       // [debug] pprof_listen; nil when off
	live      *liveness.Tracker  // online = a session up and fresh telemetry
	tok       *api.TokenStore    // flushed on shutdown (token last_used)
	set       *settings.Settings // the UI-settable settings over the config (F12)
	// clockTrack keeps the inverter clock's readings for its sub-second
	// estimate (the poller fills it; a clock write resets it)
	clockTrack *siteclock.Tracker
	// scanner runs read-only device scans (F8)
	scanner *scan.Scanner
	cfg     *config.Config
	clk     func() time.Time
	// gateLib is the gate files' directory (gateLibDir; a test's own)
	gateLib string
	// waitStreamsHook and storeClosingHook let a test observe Shutdown's
	// order (nil outside tests).
	waitStreamsHook, storeClosingHook func()
	// loops are the background loops, ended by stopLoops (Shutdown)
	loops     sync.WaitGroup
	stopLoops context.CancelFunc
	st        *store.Store
	fwd       *forward.State
	maint     *forward.Maintenance
	gw        *gateway.Gateway
	svc       *framesvc.Service
	bus       *api.Bus
	sim       *sim.Server
	sched     *forward.Scheduler
	prox      *prox.Prox

	proxOwned bool // run built it (Start runs its listener)
	// fatal carries a supervised component's unrecoverable error
	// (DEF-009: the inverter listener) to runCmd, which exits non-zero.
	fatal chan error
	// pollStop/pollDone: the live-value poller's own lifecycle (it must
	// be stopped and drained before the store closes — see Shutdown).
	pollStop context.CancelFunc
	pollDone chan struct{}
	ln       net.Listener
	srv      *http.Server
	upd      *update.Service // self-upgrade (D-023)
}

func run(cfg *config.Config, opts ...runOption) (*handle, error) {
	o := &runOpts{}
	for _, f := range opts {
		f(o)
	}
	clk := time.Now

	h, err := startupHandle(cfg, o, clk)
	if err != nil {
		return nil, err
	}
	if err := h.buildHTTP(cfg, h.tok); err != nil {
		_ = h.st.Close()
		return nil, err
	}
	return h, nil
}

// startupHandle opens the store, tokens and prox, assembles the handle and
// starts its upkeep: everything before the HTTP bind.
func startupHandle(cfg *config.Config, o *runOpts, clk func() time.Time) (*handle, error) {
	st, err := openStore(cfg.Store.Path, o)
	if err != nil {
		return nil, err
	}

	// The installer gate, before the heavy setup (see tokenStoreOpen).
	tok, err := tokenStoreOpen(cfg.Tokens.Path, clk)
	if err != nil {
		_ = st.Close()
		return nil, err
	}

	p, proxOwned, err := proxFor(cfg, o)
	if err != nil {
		_ = st.Close()
		return nil, err
	}
	attachCapture(p, st, cfg.Retention.ChunkBytesHours)

	set, fwd, err := buildSettings(st, cfg, clk)
	if err != nil {
		_ = st.Close()
		return nil, err
	}
	h := &handle{cfg: cfg, clk: clk, st: st, fwd: fwd, set: set, prox: p, proxOwned: proxOwned, bus: api.NewBus(), clockTrack: &siteclock.Tracker{}}
	h.gateLib = gateLibDir
	if o.gateLib != "" {
		h.gateLib = o.gateLib
	}
	h.bus.SetMaxSubscribers(maxStreams)
	h.maint = forward.NewMaintenance(st, clk, func() policy.ForwardMode {
		m, _, _ := h.fwd.Get()
		return m
	}, h.maintEmit)
	// Identity hint (design D): local sessions with no upstream leg to
	// mirror present the captured cloud leaf identity (tls.identity_hint).
	if cfg.TLS.IdentityHint {
		installIdentityHint(p, h)
	} else {
		h.st.RecordAudit(h.clk(), "hint", "identity_hint=false: selector not installed")
	}
	// prox's typed lifecycle events become audit rows: the upstream dial
	// failure and the client's TLS alert are what a residual connection
	// failure report needs, and the journal is not a shareable artifact.
	p.Register(framesvc.NewRelayObserver(func(kind, detail string) { h.st.RecordAudit(h.clk(), kind, detail) }))
	h.startStoreUpkeep()
	if err := h.buildService(p); err != nil {
		return nil, err
	}
	h.reconnectOnModeChange()

	h.sim, err = h.buildSim(cfg)
	if err != nil {
		_ = st.Close()
		return nil, err
	}
	h.sched, err = h.buildSched(cfg)
	if err != nil {
		_ = st.Close()
		return nil, err
	}
	h.tok = tok
	return h, nil
}

// buildHTTP binds the REST/UI listener and builds its server: the
// LAN-only source guard, then the Host check (DNS rebinding — audit S6),
// then the routes. Timeouts: the header read (slowloris) and idle
// keep-alives (audit R7); no ReadTimeout or WriteTimeout — either would
// cut the event stream, and request bodies are size-limited by the
// handlers.
func (h *handle) buildHTTP(cfg *config.Config, tok *api.TokenStore) error {
	ln, err := net.Listen("tcp", cfg.Server.HTTPListen)
	if err != nil {
		return err
	}
	h.ln = ln
	hostname, _ := os.Hostname()
	h.srv = &http.Server{
		Handler: guard.Wrapper(cfg.Net.AllowPublic, netExtra(cfg.Net.ExtraAllowed))(
			guard.HostCheck(hostname, cfg.Net.HostNames)(h.buildMux(cfg, tok))),
		ReadHeaderTimeout: httpReadHeaderTimeout,
		IdleTimeout:       httpIdleTimeout,
	}
	return nil
}

// httpIdleTimeout closes idle keep-alive connections (audit R7).
const httpIdleTimeout = 2 * time.Minute

// releaseRepo is the GitHub "owner/name" this binary's releases come
// from — stamped by `make release` (-X main.releaseRepo=…); empty in a
// source build. [update] repo overrides it.
var releaseRepo = ""

// netExtra parses the configured extra CIDRs (validate() guarantees
// the entries parse).
func netExtra(cidrs []string) []netip.Prefix {
	var out []netip.Prefix
	for _, c := range cidrs {
		out = append(out, netip.MustParsePrefix(c))
	}
	return out
}

// openStore opens the store, or the smoke's pool-headroom override
// (a bubble reader must never park on the pool while the
// root-group flusher holds a conn).
// appVersion is the composed version stamp (build tag + conformance
// pin) — the single value the store rows, the API info, and the
// startup log agree on (release traceability, D-018).
func appVersion() string {
	return fmt.Sprintf("%s-prox-%s", version, proxpin.Short())
}

// tokenStoreOpen opens the token store and enforces the installer gate:
// a persisted store without an installer-role token is a lockout (token
// minting is installer-only), so run fails fast with the recovery
// command. The in-memory mode (path "") skips the gate — its tokens
// are a dev convenience, not a production surface.
func tokenStoreOpen(path string, clk func() time.Time) (*api.TokenStore, error) {
	ts, err := api.NewTokenStore(path, clk)
	if err != nil {
		return nil, err
	}
	if path != "" && !ts.HasInstaller() {
		return nil, errors.New("no installer token: the service will not start until one exists — " +
			"run `sudo -u foxess <binary> tokens create -name <name> -role installer` with the service stopped " +
			"(e.g. sudo -u foxess /var/lib/foxess-local/bin/foxess-local), then start")
	}
	return ts, nil
}

// buildService builds the gateway (the sole upstream→inverter write
// path, C-003) and the frame service; the lazy injector breaks the
// gw → svc → gw cycle (the method dereferences the service slot once
// it is built).
func (h *handle) buildService(p *prox.Prox) error {
	h.restoreSocLearned() // before the first reading
	h.restoreSocSeed(time.Now())
	budget, err := budgetOptions(h.cfg.Writes)
	if err != nil {
		return err
	}
	var svc *framesvc.Service
	// C-008: every write (API, simulator, scheduler) is put to the
	// device view first; reads (the poller, the probe) are never gated.
	// inverter wear: read before every write and skip what it already
	// holds; cap real writes per setting ([writes])
	opts := append([]gateway.Option{
		gateway.WithObserver(h.gwObs),
		gateway.WithAuthorizer(device.GatewayAuthorizer(h.st)),
		gateway.WithSkipUnchanged(),
	}, budget...)
	h.gw = gateway.New(&svcInjector{p: &svc}, h.clk, opts...)
	h.followBudgetSettings()
	h.capt = wincap.New(filepath.Join(h.storeDir(), "captures"),
		int64(h.cfg.Retention.CaptureMaxMB)*diskspace.MiB, h.clk, appVersion())
	h.fw = fwstore.New(filepath.Join(h.storeDir(), "firmware"), h.clk,
		fwstore.WithDone(func(i fwstore.Info) { h.bus.PublishSystem(firmwareFileEvent(i)) }))
	svc = framesvc.New(p.Ladder.Hooks, h.st, h.gw, h.posture, h.clk,
		framesvc.WithAdmission(admitGated(net.InterfaceAddrs)),
		framesvc.WithServePolicy(servePolicy{h: h}),
		framesvc.WithCapture(h.capt.Chunk),
		framesvc.WithObserver(h.svcObs), // publishes to the injector's slot via svc
		framesvc.WithClockTracker(h.clockTrack, h.siteZone))
	h.svc = svc
	return nil
}

// buildMux builds the HTTP mux: the self-owned API under /api/v1 (plus
// /healthz), the sim's own prefixes when the sim is enabled (C-005:
// the sim is a separate surface, not a subpath of /api/v1), and the
// web UI as the / catch-all LAST (task 11) — the Go 1.22+ pattern-
// matched mux keeps the specific routes winning over it.
func (h *handle) buildMux(cfg *config.Config, tok *api.TokenStore) http.Handler {
	h.upd = buildUpdate(cfg)
	h.useUpdateSettings()
	// an upgrade is confirmed once the inverter session is back with data
	// stored, and fails the process if it never comes (install review G2)
	h.upd.Healthy = func() bool { return h.live != nil && h.live.Online() && h.st.Err() == nil }
	h.upd.Fail = func(reason string) {
		select {
		case h.fatal <- errors.New(reason):
		default:
		}
	}
	info := api.ServerInfo{
		Version:    appVersion(),
		RawHours:   cfg.Retention.RawHours,
		BucketDays: cfg.Retention.BucketDays,
		Online:     h.onlineFunc(),
		Energy:     h.energy.energy,
		IssueURL:   issueURL(cfg),
		// a handle built without settings (tests): the config's values
		PublicReadOnly:    cfg.Access.PublicReadOnly,
		PublicAllPages:    cfg.Access.PublicAllPages,
		BatteryCapacityWh: cfg.Battery.CapacityWh,
		HostClockSynced:   siteclock.HostSynced,
	}
	if h.set != nil { // never a typed nil in the interface
		info.Settings = h.set
	}
	h.clockSync = h.clockSyncer()
	// read-only device scans (F8): operator-origin reads through the gateway
	h.scanner = scan.New(scan.GatewayReader(h.gw, scanOrigin), h.clk)
	h.notifier = notify.New(h.notifyTargets, h.clk, notify.WithOutbox(storeOutbox{h.st}), notify.WithJournal(api.NoticeJournal(h.st, h.bus)))
	apiH := api.New(h.st, h.gw, h.maint, tok, h.fwd, h.bus, h.clk, api.WithInfo(info), api.WithUpdate(h.upd), api.WithScanner(h.scanner), api.WithCaptures(h.capt), api.WithFirmware(h.fw),
		api.WithReadyChecks(h.readyChecks), api.WithHostSetupChecks(h.gateFilesLine), api.WithNoInverter(func() bool { return noInverter(gateEnvPath) }), api.WithNotifier(h.notifier), api.WithSocEstimate(&h.soc.est), api.WithSynAck(h.svc),
		api.WithClockEstimate(h.clockTrack), api.WithClockKeeping(h.clockSync.Status),
		api.WithIdentityHint(cfg.TLS.IdentityHint))
	h.apiSrv = apiH
	// the battery forecast follows a force discharge until its expected end
	fd := apiH.ForceDischargeNow
	h.soc.fd.Store(&fd)
	// …and stays quiet when a force charge comes before the breach
	fc := apiH.ForceChargeWithin
	h.soc.fc.Store(&fc)
	mux := http.NewServeMux()
	mux.Handle("/api/v1/{rest...}", apiH)
	mux.Handle("/healthz", apiH)
	mux.Handle("/readyz", apiH)
	mux.Handle("/metrics", apiH)
	// the MCP service: tools over this API, with the caller's token
	if m, err := mcp.New(apiH, apispec.OpenAPI, appVersion()); err != nil {
		slog.Error("mcp: not served", "err", err) // the embedded spec is checked by tests; a defect
	} else {
		mux.Handle("/mcp", m) // POST; other methods get its 405
	}
	if h.sim != nil {
		for _, prefix := range []string{"/op/v0", "/basic/v0", "/dew/v0"} {
			mux.Handle(prefix+"/{rest...}", h.sim.Handler())
		}
	}
	mux.Handle("/", web.Handler())
	return mux
}

// buildSim builds the sim server when enabled (nil when disabled); it
// publishes to the bus through the emit callback.
func (h *handle) buildSim(cfg *config.Config) (*sim.Server, error) {
	if !cfg.Sim.Enabled {
		return nil, nil //nolint:nilnil // nil = the sim is off (the caller checks)
	}
	return sim.New(sim.Config{
		APIKey:       cfg.Sim.APIKey,
		Plant:        sim.Plant{StationID: cfg.Sim.StationID, CapacityKW: cfg.Sim.CapacityKW},
		WebToken:     cfg.Sim.WebToken,
		MinSoc:       cfg.Sim.MinSoc,
		MinSocOnGrid: cfg.Sim.MinSocOnGrid,
		// the API server is built after the sim: looked up per write
		OverrideHeld: func() bool { return h.apiSrv != nil && h.apiSrv.OverrideHeld() },
		Audit: func(summary string, res gateway.Result, err error) {
			if h.apiSrv != nil {
				h.apiSrv.AuditSim(summary, res, err)
			}
		},
	}, h.st, h.gw, simAlert(h.bus), h.clk)
}

// simAlert publishes the sim's alerts as system alerts (the web UI and
// the notifier take them like any other).
func simAlert(bus *api.Bus) sim.Alert {
	return func(detail string) {
		bus.PublishSystem(api.SystemEvent{Type: api.SystemAlert, Detail: detail})
	}
}

// buildSched builds the forward-window scheduler when windows are
// configured (nil otherwise).
func (h *handle) buildSched(cfg *config.Config) (*forward.Scheduler, error) {
	if len(cfg.Scheduler.Windows) == 0 {
		return nil, nil //nolint:nilnil // nil = no windows configured (the caller checks)
	}
	s, err := forward.NewScheduler(h.st, h.gw, h.clk, cfg.Scheduler.ForwardWindows())
	if err != nil {
		return nil, err
	}
	s.OnAlert(func(msg string) {
		h.bus.PublishSystem(api.SystemEvent{Type: api.SystemAlert, Detail: msg})
	})
	s.OnWallClock(h.wallNow) // the inverter's time, never the host's zone
	return s, nil
}

// svcInjector breaks the gateway → service cycle: the service holds the
// gateway (the sole upstream path), the gateway holds this injector,
// and the method dereferences the service slot once it is built. It
// never calls back into the gateway (the gateway calls it under its
// lock — a callback would deadlock).
type svcInjector struct {
	p **framesvc.Service
}

func (i *svcInjector) InjectS2C(connID string, raw []byte) error {
	if i.p == nil || *i.p == nil {
		return errors.New("gateway: service not ready")
	}
	return (*i.p).InjectS2C(connID, raw)
}

// scanOrigin marks a device scan's reads in the gateway.
const scanOrigin = "device-scan"
