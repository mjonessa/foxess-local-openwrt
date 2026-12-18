// Command devui serves the web UI and the real API over a throwaway store
// seeded with a plausible KH10 day — for UI work and screenshots without
// an inverter, the egress gate or root. It never touches the network
// beyond its listen address and never writes outside its temp directory.
//
//	go run ./tools/devui [-addr 127.0.0.1:18999] [-model KH10] [-master 1.73]
//
// It prints an installer token; the UI's sign-in takes it.
//
// Load tests and profiling: -db serves an existing database (e.g. one
// built by tools/synthdb) instead of seeding a temporary one, and -pprof
// serves the Go profiler on a second (loopback) address:
//
//	go run ./tools/devui -db /tmp/synth.db -pprof 127.0.0.1:6060
package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"flag"
	"fmt"
	"log"
	"math"
	"net/http"
	"net/http/pprof"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/nicois/prox/pkg/capture"

	apispec "foxesslocal/api"
	"foxesslocal/internal/api"
	"foxesslocal/internal/config"
	"foxesslocal/internal/forward"
	"foxesslocal/internal/frame"
	"foxesslocal/internal/framesvc"
	"foxesslocal/internal/fwstore"
	"foxesslocal/internal/gateway"
	"foxesslocal/internal/mcp"
	"foxesslocal/internal/notify"
	"foxesslocal/internal/policy"
	"foxesslocal/internal/settings"
	"foxesslocal/internal/siteclock"
	"foxesslocal/internal/socest"
	"foxesslocal/internal/store"
	"foxesslocal/internal/web"
	"foxesslocal/internal/wincap"
)

// dropInjector swallows command frames: there is no inverter.
type dropInjector struct{}

func (dropInjector) InjectS2C(string, []byte) error { return nil }

func main() {
	addr := flag.String("addr", "127.0.0.1:18999", "listen address")
	model := flag.String("model", "KH10", "model string to seed")
	master := flag.Uint("master", 0x173, "master firmware register value (0x173 = 1.73)")
	allPages := flag.Bool("public-all-pages", false, "tokenless sessions may open every page ([access] public_all_pages)")
	capacity := flag.Int("capacity", 0, "battery capacity, Wh, as the config file would set it (0 = unset: the setup wizard asks)")
	dbPath := flag.String("db", "", "serve this existing database instead of a seeded temporary one")
	pprofAddr := flag.String("pprof", "", "serve the Go profiler on this address (e.g. 127.0.0.1:6060)")
	eps := flag.Int("eps", 0, "simulated EPS (backup) port load, W")
	version := flag.String("version", "devui", "the version /config reports (a restart with another one exercises the UI's reload into an update)")
	freeFirst := flag.Bool("free-group1", false, "seed the schedule with group 1 off and the windows one slot down (the override convention, D-029)")
	stateDir := flag.String("dir", "", "keep the token store (and a seeded database) in this directory instead of a temporary one: a restart keeps the browser's token valid (pass -db DIR/devui.db then)")
	flag.Parse()
	simulate(*eps, *meter2Flag, *noPVFlag)

	dir := devDir(*stateDir)
	st := openStore(*dbPath, dir, *model, uint16(*master), *freeFirst) //nolint:gosec // G115: flag is a register value
	if *pprofAddr != "" {
		go servePprof(*pprofAddr)
	}

	set, fwd := devSettings(st, *allPages, *capacity)
	gw := devGateway(set)
	maint := forward.NewMaintenance(st, time.Now, func() policy.ForwardMode { m, _, _ := fwd.Get(); return m }, func(string, string) {})
	tok, err := api.NewTokenStore(filepath.Join(dir, "tokens.json"), time.Now)
	if err != nil {
		log.Fatal(err)
	}
	plain := devToken(tok, *stateDir != "")
	bus := api.NewBus()
	// notifications go to the targets set in Settings, as in the service
	notifier := notify.New(func() notify.Targets {
		v := set.Get()
		return notify.Targets{WebhookURL: v.NotifyWebhook, NtfyURL: v.NotifyNtfy}
	}, time.Now, notify.WithJournal(api.NoticeJournal(st, bus)))
	go notifier.Run(context.Background())
	var est socest.Estimator
	apiH := api.New(st, gw, maint, tok, fwd, bus, time.Now, api.WithSocEstimate(&est), api.WithInfo(api.ServerInfo{
		Version: *version, RawHours: 72, BucketDays: 365, Settings: set,
	}), api.WithNotifier(notifier),
		api.WithCaptures(wincap.New(filepath.Join(dir, "captures"), 256<<20, time.Now, "devui")),
		api.WithSynAck(&demoSynAck{}),
		api.WithFirmware(demoFirmware(filepath.Join(dir, "firmware"))),
		api.WithClockEstimate(demoClock(time.Now())), api.WithClockKeeping(demoClockKeeping(time.Now())))
	runServerLoops(context.Background(), apiH)
	go live(st, bus, &est, func() int { return set.Get().CapacityWh })
	mux := http.NewServeMux()
	mux.Handle("/api/v1/{rest...}", apiH)
	if m, err := mcp.New(apiH, apispec.OpenAPI, "devui"); err == nil {
		mux.Handle("/mcp", m)
	}
	mux.Handle("/", web.Handler())
	fmt.Printf("devui: http://%s  (store %s)\ninstaller token: %s\n", *addr, dir, plain)
	srv := &http.Server{Addr: *addr, Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	log.Fatal(srv.ListenAndServe())
}

// devSettings are live settings, as in the service (the setup wizard
// and Settings); capacity seeds the battery capacity as a config value
// would.
func devSettings(st *store.Store, allPages bool, capacity int) (*settings.Settings, *forward.State) {
	cfg := &config.Config{}
	cfg.Access.PublicReadOnly = true
	cfg.Access.PublicAllPages = allPages
	cfg.Battery.CapacityWh = capacity
	cfg.Forward.Mode = policy.ModeOff
	set, err := settings.New(st, cfg, time.Now)
	if err != nil {
		log.Fatal(err)
	}
	fwd := forward.New(st, time.Now, set.Get().ForwardMode)
	fwd.OnChange(func(m policy.ForwardMode, _ string) error { return set.Persist(settings.KeyForwardMode, string(m)) })
	return set, fwd
}

// devGateway is the gateway (nothing reaches an inverter), its write
// budget following the settings as in the service.
func devGateway(set *settings.Settings) *gateway.Gateway {
	gw := gateway.New(dropInjector{}, time.Now)
	gw.SetBudgetRate(gateway.HourlyRate(set.Get().WriteBurst, set.Get().WriteRechargePerHour))
	set.OnChange(func(v settings.Values) { gw.SetBudgetRate(gateway.HourlyRate(v.WriteBurst, v.WriteRechargePerHour)) })
	return gw
}

// devDir is the directory for the token store (and a seeded database):
// the -dir flag's, or a new temporary one.
func devDir(stateDir string) string {
	if stateDir != "" {
		return stateDir
	}
	dir, err := os.MkdirTemp("", "foxess-devui-")
	if err != nil {
		log.Fatal(err)
	}
	return dir
}

// devToken creates this run's installer token. A kept store (-dir)
// already holds the earlier runs' tokens, still valid, so the name is
// made unique.
func devToken(tok *api.TokenStore, kept bool) string {
	name := "devui"
	if kept {
		name = fmt.Sprintf("devui-%d", time.Now().Unix())
	}
	_, plain, err := tok.Create(name, api.RoleInstaller)
	if err != nil {
		log.Fatal(err)
	}
	return plain
}

// openStore opens dbPath (an existing database, e.g. from tools/synthdb)
// or a seeded temporary one in dir.
func openStore(dbPath, dir, model string, master uint16, freeFirst bool) *store.Store {
	path := dbPath
	if path == "" {
		path = filepath.Join(dir, "devui.db")
	}
	t0 := time.Now()
	st, err := store.Open(path, "devui")
	if err != nil {
		log.Fatal(err)
	}
	if dbPath == "" {
		seed(st, time.Now(), model, master, freeFirst)
	} else {
		fmt.Printf("devui: opened %s in %v\n", path, time.Since(t0).Round(time.Millisecond))
	}
	return st
}

// servePprof serves the Go profiler on its own mux.
func servePprof(addr string) {
	mux := http.NewServeMux()
	mux.HandleFunc("/debug/pprof/", pprof.Index)
	mux.HandleFunc("/debug/pprof/profile", pprof.Profile)
	mux.HandleFunc("/debug/pprof/symbol", pprof.Symbol)
	mux.HandleFunc("/debug/pprof/trace", pprof.Trace)
	fmt.Printf("devui: pprof on http://%s/debug/pprof/\n", addr)
	srv := &http.Server{Addr: addr, Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	log.Print(srv.ListenAndServe())
}

// socAt is the demo's true state of charge at t, % (the inverter
// reports it in whole percent; the stored history has it to 0.01 %).
func socAt(t time.Time) float64 {
	h := float64(t.Hour()) + float64(t.Minute())/60
	return 40 + 50*math.Max(0, math.Sin((h-6)/13*math.Pi))
}

// tele is a plausible operating point at time t (a sunny day).
// It models the KH's measured balance (2026-11-17): a ~3 % conversion
// loss; the EPS (backup) port load (-eps) is part of both the AC output
// and the household load; home = AC output + grid − meter 2 (the second
// CT, −meter2 = AC-coupled solar into the switchboard, issue #2).
func tele(t time.Time) frame.Tele {
	h := float64(t.Hour()) + float64(t.Minute())/60
	sun := math.Max(0, math.Sin((h-6)/13*math.Pi))
	pv := int32(float64(pvPeak) * sun)
	m2 := -int32(float64(meter2Peak) * sun)
	load := int32(600+400*math.Sin(h/3)) + epsW
	batt := (pv - m2 - load) / 2
	ac := int32(float64(pv-batt) * 0.97)
	if pv == 0 {
		ac = -batt // charging from the AC side
	}
	grid := load - ac + m2
	soc := socAt(t)
	var meter2 *int32
	if meter2Peak > 0 {
		meter2 = &m2
	}
	return frame.Tele{
		Sol: pv, Grid: grid, Haus: load, Acport: ac, Batt: batt, Eps: epsW, Meter2: meter2, Soc: byte(soc),
		Temps: &frame.Temps{
			BattDeciC: int(220 + 60*sun), InvDeciC: int(280 + 150*sun), AmbDeciC: int(180 + 90*sun),
			BMSChargeDeciA: int(500 - 3*soc), // the limit tapers as the battery fills
		},
	}
}

// maybeSnap61 records the battery snapshot the inverter pushes about
// every 5 minutes, with the BMS's lowest / highest cell temperature
// (tag 1874, 0.1 °C LE) trailing the day's warmth.
func maybeSnap61(st *store.Store, t time.Time, stepS int64) {
	if t.Unix()%300 >= stepS {
		return
	}
	h := float64(t.Hour()) + float64(t.Minute())/60
	warm := math.Max(0, math.Sin((h-8)/14*math.Pi))
	p := make([]byte, 626)
	copy(p, "DEVUI0000000001")
	p[64], p[65] = 0x18, 0x74
	binary.LittleEndian.PutUint16(p[66:], uint16(200+50*warm)) // highest cell
	binary.LittleEndian.PutUint16(p[68:], uint16(160+40*warm)) // lowest cell
	st.RecordFrame(store.FrameRecord{
		ConnID: devuiConn, Seq: int(t.Unix()), Dir: capture.DirC2S, TS: t,
		Class: frame.KindSnap61, Plen: len(p), Payload: p, Decision: store.DecisionForwarded,
	})
}

// devuiConn is the demo store's one connection.
const devuiConn = "devui-1"

// seedActivity seeds the Activity page: two operator actions, a
// blocked firmware upgrade task and the cloud's usual traffic.
func seedActivity(st *store.Store, seq int, now time.Time) {
	seedFirmwareTask(st, seq, now)
	seedCloudTraffic(st, seq+1, now)
	st.RecordAudit(now.Add(-40*time.Minute), "forward-mode", "→ off by installer")
	st.RecordAudit(now.Add(-20*time.Minute), "write-override", "revoked by installer")
	ck := demoClockKeeping(now)()
	st.RecordAudit(ck.Last.At, api.AuditKindClock, api.ClockAuditDetail(*ck.Last))
}

// seedFirmwareTask records a cloud firmware upgrade task, blocked outside
// a maintenance window (profile §6; placeholder address), for the
// Messages and Activity pages.
func seedFirmwareTask(st *store.Store, seq int, now time.Time) {
	task := frame.JSONMsg(0x17, []byte(`{"task_type":"upgrade","data":{"mcu_type":"A","notify_url":"https://example.invalid/status","url":"https://example.invalid/private/firmware/00000000-0000-0000-0000-000000000000?taskId=1","filename":"10-300-11057-37_K10_Manager_V1.71.bin","crc":59102,"size":764904}}`))
	st.RecordFrame(store.FrameRecord{
		ConnID: devuiConn, Seq: seq, Dir: capture.DirS2C, TS: now.Add(-30 * time.Second),
		Class: frame.KindOther, Plen: len(task), Payload: task, Decision: store.DecisionDropped,
		Reason: "mode:telemetry_only deny:kind=other", Decoded: frame.DescribeOther(task),
	})
}

// seedCloudTraffic records what the cloud sends in telemetry_only: a
// clock read (allowed), a clock write and a handshake reply (blocked).
func seedCloudTraffic(st *store.Store, seq int, now time.Time) {
	clk := now.Add(-2 * time.Minute)
	y, mo, d := clk.Date()
	write := []byte{0x01, 0x10, 0x9C, 0x40, 0x00, 0x06, 0x0C}
	for _, v := range []int{y, int(mo), d, clk.Hour(), clk.Minute(), clk.Second()} {
		write = append(write, byte(v>>8), byte(v)) //nolint:gosec // G115: date fields fit 16 bits
	}
	for i, f := range []struct {
		age      time.Duration
		class    frame.Kind
		p        []byte
		decision store.Decision
		reason   string
	}{
		{5 * time.Minute, frame.KindBootstrapResp, []byte{0x00, 0x01, 0x02}, store.DecisionDropped, "mode:telemetry_only deny:kind=bootstrapresp"},
		{4 * time.Minute, frame.KindMbread, []byte{0x01, 0x03, 0x9C, 0x40, 0x00, 0x06}, store.DecisionForwarded, "mode:telemetry_only read:kind=mbread fn=0x03 addr=40000 count=6"},
		{2 * time.Minute, frame.KindMbWrite, write, store.DecisionDropped, "mode:telemetry_only deny:kind=mbwrite fn=0x10 addr=40000 count=6"},
	} {
		st.RecordFrame(store.FrameRecord{
			ConnID: devuiConn, Seq: seq + i, Dir: capture.DirS2C, TS: now.Add(-f.age),
			Class: f.class, Plen: len(f.p), Payload: f.p, Decision: f.decision, Reason: f.reason,
		})
	}
}

// epsW is the simulated EPS (backup) port load (-eps).
var epsW int32

// The simulated site's optional sources (issue #2).
var (
	meter2Flag = flag.Int("meter2", 0, "simulated AC-coupled solar on the second CT (meter 2) at noon, W (0 = no second CT)")
	noPVFlag   = flag.Bool("no-pv", false, "no DC solar (an AC-coupled-only site: the PV strings read 0)")
)

// vppFlag seeds group 1 as Amber's force discharge (work mode 9, issue 1)
// running all day, the other windows one slot down.
var vppFlag = flag.Bool("vpp-group1", false, "seed schedule group 1 as a VPP force discharge (work mode 9, as Amber writes it), the windows one slot down")

// simulate sets the simulated site from the flags.
func simulate(eps, meter2 int, noPV bool) {
	epsW = int32(eps)          //nolint:gosec // G115: a small wattage flag
	meter2Peak = int32(meter2) //nolint:gosec // G115: a small wattage flag
	pvPeak = 9000
	if noPV {
		pvPeak = 0
	}
}

// meter2Peak is the simulated second CT's noon generation (-meter2), and
// pvPeak the DC solar's (0 with -no-pv).
var meter2Peak, pvPeak int32

// live appends a telemetry row every 5 s (the poller's cadence) and
// publishes the snapshot event the UI's live view runs on (the app's
// seedClock records the inverter's clock reading Melbourne wall time (no
// site zone is set, so Setup asks for one).
// demoClock is two hours of clock readings, each aimed as the service
// aims them (siteclock.NextRead), from an inverter clock 2.4 s fast that
// gains 1.8 s a day: the Site page's measured offset.
func demoClock(now time.Time) *siteclock.Tracker {
	tr := &siteclock.Tracker{}
	mel, err := time.LoadLocation("Australia/Melbourne")
	if err != nil {
		return tr
	}
	t0 := now.Add(-2 * time.Hour)
	off := func(t time.Time) time.Duration {
		return 2400*time.Millisecond + time.Duration(1.8*float64(time.Second)*t.Sub(t0).Hours()/24)
	}
	for i := range 24 {
		e, ok := tr.Estimate(mel)
		sent := siteclock.NextRead(e, ok, t0.Add(time.Duration(i)*siteclock.ReadPeriod), float64(i%7)/7)
		at := sent.Add(15 * time.Millisecond)
		tr.Add(siteclock.Sample{RTC: siteclock.Wall(mel, at.Add(off(at)).Truncate(time.Second)), Sent: sent, Answered: sent.Add(31 * time.Millisecond)})
	}
	return tr
}

func seedClock(st *store.Store, now time.Time) {
	mel, err := time.LoadLocation("Australia/Melbourne")
	if err != nil {
		return
	}
	w := now.In(mel)
	//nolint:gosec // G115: calendar fields fit uint16
	st.RecordRegisters(now, 0x9C40, []uint16{
		uint16(w.Year()), uint16(w.Month()), uint16(w.Day()),
		uint16(w.Hour()), uint16(w.Minute()), uint16(w.Second()),
	})
}

// shape: api.SnapshotEvent, as cmd/foxess-local publishes it).
func live(st *store.Store, bus *api.Bus, est *socest.Estimator, capWh func() int) {
	for t := range time.Tick(5 * time.Second) {
		maybeSnap61(st, t, 5)
		tl := tele(t)
		st.RecordTelemetry(devuiConn, t, tl)
		e := estimate(est, t, tl, capWh())
		if e != nil {
			st.RecordSocEstimate(devuiConn, t, int(math.Round(*e*100)))
		}
		state := "idle"
		switch {
		case tl.Batt > 0:
			state = "charging"
		case tl.Batt < 0:
			state = "discharging"
		}
		bus.PublishSnapshot(api.SnapshotEvent{
			TS: t,
			Power: api.Power{
				PVW: int(tl.Sol), GridW: int(tl.Grid), LoadW: int(tl.Haus),
				AcPortW: int(tl.Acport), BatteryW: int(tl.Batt), EpsW: int(tl.Eps),
				Meter2W: meter2W(tl.Meter2),
			},
			SocPct: int(tl.Soc), SocEstimatePct: e, BatteryState: state,
		})
	}
}

// estimate feeds the SoC estimate as the service does (D-028).
func estimate(est *socest.Estimator, t time.Time, tl frame.Tele, capWh int) *float64 {
	v := est.Observe(t, int(tl.Soc), int(tl.Batt), capWh)
	if capWh <= 0 {
		return nil
	}
	v = api.RoundPct(v)
	return &v
}

// seedTelemetry stores two hours of samples, with their SoC estimates.
func seedTelemetry(st *store.Store, now time.Time) {
	for t := now.Add(-2 * time.Hour); t.Before(now); t = t.Add(30 * time.Second) {
		maybeSnap61(st, t, 30)
		st.RecordTelemetry(devuiConn, t, tele(t))
		st.RecordSocEstimate(devuiConn, t, int(math.Round(socAt(t)*100)))
	}
}

// seed fills a fresh store. freeFirst leaves schedule group 1 off and
// puts each window (and its parameter block) one slot down, as the
// override convention has it (D-029).
func seed(st *store.Store, now time.Time, model string, master uint16, freeFirst bool) {
	seedTelemetry(st, now)
	regs := make([]uint16, 15)
	padded := model + "               "
	for i := range 15 {
		regs[i] = uint16(padded[i])
	}
	st.RecordRegisters(now, 30000, regs)
	st.RecordRegisters(now, 30016, []uint16{master, 0x103, 0x171})
	seedClock(st, now)
	st.RecordRegisters(now, 41000, []uint16{0})
	block := make([]uint16, 40)
	for a, v := range map[int]uint16{
		41007: 450, 41008: 450, 41010: 100, 41011: 11, 41012: 100, 41015: 3, 41016: 100,
		41022: 12500, 41024: 5000, 41027: 560, 41028: 400, 41029: 0xFFCD, 41032: 100,
	} {
		block[a-41007] = v
	}
	st.RecordRegisters(now, 41007, block)
	st.RecordRegisters(now, 41200, []uint16{10000, 7000, 0}) // load / generation limits
	st.RecordRegisters(now, 48000, []uint16{1, 0, 0, 0, 0, 0, 0, 0, 0, 0})
	seedSchedule(st, now, freeFirst)
	snap := make([]byte, 141)
	copy(snap, "DEVUI0000000001")
	copy(snap[33:], "1.73")
	copy(snap[39:], "1.03")
	copy(snap[45:], "1.71")
	copy(snap[93:], model)
	frames := []struct {
		class frame.Kind
		dir   capture.Dir
		p     []byte
	}{
		{frame.KindSnap01, capture.DirC2S, snap},
		{frame.KindKeepalive, capture.DirC2S, []byte("K12104DEVUI0000000001")},
		{frame.KindMbread, capture.DirS2C, []byte{0x01, 0x03, 0xA0, 0x28, 0x00, 0x01}},
		{frame.KindCfg91, capture.DirC2S, []byte{0x01, 0x03, 0x02, 0x00, 0x00}},
	}
	for i, f := range frames {
		st.RecordFrame(store.FrameRecord{
			ConnID: devuiConn, Seq: i, Dir: f.dir, TS: now.Add(time.Duration(i-len(frames)) * time.Minute),
			Class: f.class, Plen: len(f.p), Payload: f.p, Decision: store.DecisionForwarded,
		})
	}
	seedActivity(st, len(frames), now)
	st.Flush()
}

// seedSchedule seeds the schedule table and its groups' parameter blocks
// (freeFirst: group 1 off, every window one slot down — D-029's
// convention).
func seedSchedule(st *store.Store, now time.Time, freeFirst bool) {
	table := make([]uint16, 80)
	groups := [][]uint16{
		{1, 0x0B02, 0x0D3A, 6, 0x640A, 99, 9948, 0, 1, 2},
		{1, 0x1132, 0x1400, 7, 0x640A, 50, 10500, 0, 3, 2},
		{1, 0x0000, 0x173B, 1, 0x640B, 10, 0, 0, 1, 2},
	}
	params := [][]uint16{
		{2, 0, 35000, 1, 34464, 0, 20000},
		{2, 1, 34464, 0, 10000, 0, 0},
		{2, 1, 34464, 1, 34464, 0, 20000},
	}
	switch {
	case *vppFlag:
		groups = append([][]uint16{{1, 0x0000, 0x173A, 9, 0x640A, 10, 10000, 0, 1, 2}}, groups...)
		params = append([][]uint16{{2, 1, 34464, 0, 0, 0, 10000}}, params...)
	case freeFirst:
		groups = append([][]uint16{{0, 0, 0, 1, 0x640A, 10, 0, 0, 0, 2}}, groups...)
		params = append([][]uint16{{2, 1, 34464, 1, 34464, 0, 20000}}, params...)
	}
	for k := range 8 {
		g := []uint16{0, 0, 0, 1, 0x640A, 10, 0, 0, 0, 2}
		if k < len(groups) {
			g = groups[k]
		}
		copy(table[10*k:], g)
	}
	st.RecordRegisters(now, 48010, table)
	// the groups' parameter blocks as the owner's 2026-11-18 session left
	// them: force charge import ≤ 35 kW with solar, force discharge export
	// ≤ 10 kW without solar (r1:r2 / r3:r4 U32, r6 from-PV power)
	for k, p := range params {
		blk := make([]uint16, 50)
		copy(blk, p)
		st.RecordRegisters(now, 57000+50*k, blk)
	}
}

// meter2W is a sample's second-CT reading as the API's value.
func meter2W(m *int32) *int {
	if m == nil {
		return nil
	}
	v := int(*m)
	return &v
}

// demoFirmware is a firmware store holding a saved file and a failed
// download (the fetcher serves the first and fails the second).
func demoFirmware(dir string) *fwstore.Store {
	img := bytes.Repeat([]byte{0xe9, 0x05, 0x02, 0x20}, 4096)
	fs := fwstore.New(dir, time.Now, fwstore.WithFetch(func(_ context.Context, u string, _ int64) ([]byte, error) {
		if strings.Contains(u, "gone") {
			return nil, errors.New("fwstore: HTTP 403 Forbidden")
		}
		return img, nil
	}))
	go fs.Run(context.Background())
	fs.Enqueue(frame.FwTask{
		MCU: "M", Filename: "10-300-11056-39_K10_Master_V1.73.bin",
		URL: "https://example.invalid/firmware?taskId=1", Size: len(img), CRC: int(frame.CRC16(img)),
	})
	fs.Enqueue(frame.FwTask{
		MCU: "X", Filename: "app_dlesp32_v1_12_EXAMPLE.bin",
		URL: "https://example.invalid/gone?taskId=2", Size: 1858400, CRC: 30417,
	})
	return fs
}

// runServerLoops starts the API server's background loops.
func runServerLoops(ctx context.Context, h *api.Server) {
	go h.RunOverrides(ctx)
	go h.RunActiveMode(ctx)
	go h.RunCaptureSweep(ctx)
}

// demoSynAck is the minimal synthetic-ack window for the demo server:
// the production seam lives in framesvc; devui only needs the UI surface
// to open, count down and close. Duration rules mirror framesvc: positive
// and within the 15-minute cap, and rejections carry the same sentinels so
// the API handlers map them to 400/409 instead of 500.
type demoSynAck struct {
	mu        sync.Mutex
	opened    bool
	openedAt  time.Time
	expiresAt time.Time
}

func (d *demoSynAck) Open(dur time.Duration, _ string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if dur <= 0 {
		return errors.New("devui: synthetic-ack duration must be positive")
	}
	if dur > 15*time.Minute {
		return framesvc.ErrSynAckTooLong
	}
	d.opened = true
	d.openedAt = time.Now()
	d.expiresAt = d.openedAt.Add(dur)
	return nil
}

func (d *demoSynAck) Close(string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if !d.opened || !time.Now().Before(d.expiresAt) {
		return framesvc.ErrSynAckNotActive
	}
	d.opened = false
	return nil
}

func (d *demoSynAck) Active() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.opened && time.Now().Before(d.expiresAt)
}

func (d *demoSynAck) OpenedAt() time.Time {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.openedAt
}

func (d *demoSynAck) ExpiresAt() time.Time {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.expiresAt
}

// demoClockKeeping is a clock syncer that corrected 52 s of drift an
// hour after starting.
func demoClockKeeping(now time.Time) func() siteclock.Status {
	at := now.Add(-25 * time.Minute)
	return func() siteclock.Status {
		return siteclock.Status{Since: at.Add(-time.Hour), Last: &siteclock.Event{
			At: at, Kind: siteclock.EventCorrected,
			Summary: "the inverter's clock was 52 s ahead of Australia/Melbourne time (drift); set to " + at.In(time.FixedZone("AEDT", 11*3600)).Format("2006-01-02 15:04:05"),
		}}
	}
}
