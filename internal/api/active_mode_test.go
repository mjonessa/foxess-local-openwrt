package api

import (
	"testing"
)

// TestStateInverterLimits: /state reports every limit the Inverter page
// draws — the grid pair, the inverter's load / generation limits (41200 /
// 41201), the battery current limits (41007 / 41008), the power limit %
// (41016) and the EPS output mode (41015).
func TestStateInverterLimits(t *testing.T) {
	h := newHarness(t)
	block := make([]uint16, 40)
	block[0], block[1] = 450, 450 // 41007 / 41008: 45.0 A
	block[41015-41007] = 3        // UPS mode
	block[41016-41007] = 100      // power limit %
	h.st.RecordRegisters(testBase, 41007, block)
	h.st.RecordRegisters(testBase, 41200, []uint16{10000, 7000, 0})
	h.st.RecordRegisters(testBase, 40000, []uint16{2026, 11, 8, 23, 0, 0}) // the inverter's clock
	var st struct {
		Limits struct {
			LoadW       *int     `json:"load_limit_w"`
			GenerationW *int     `json:"generation_limit_w"`
			ChargeA     *float64 `json:"max_charge_current_a"`
			DischargeA  *float64 `json:"max_discharge_current_a"`
			PowerPct    *int     `json:"power_limit_pct"`
		} `json:"limits"`
		EpsMode    string `json:"eps_mode"`
		ActiveMode *struct {
			Mode   string `json:"mode"`
			Source string `json:"source"`
		} `json:"active_mode"`
	}
	decodeJSON(t, h.do(t, "GET", "/api/v1/state", RoleReadOnly, nil), &st)
	l := st.Limits
	if l.LoadW == nil || *l.LoadW != 10000 || l.GenerationW == nil || *l.GenerationW != 7000 ||
		l.ChargeA == nil || *l.ChargeA != 45 || l.DischargeA == nil || *l.DischargeA != 45 ||
		l.PowerPct == nil || *l.PowerPct != 100 {
		t.Fatalf("limits %+v", l)
	}
	if st.EpsMode != "ups" || st.ActiveMode == nil || st.ActiveMode.Mode == "" {
		t.Fatalf("eps_mode %q active %+v", st.EpsMode, st.ActiveMode)
	}
}
