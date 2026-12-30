package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Schedule profiles (D-041): named copies of the schedule, defined in the
// web UI or by a client and applied by id. Defining one never writes to
// the inverter. Applying one replaces the whole table through the gateway
// like PUT /schedule, always over the table it was planned on (D-039), so
// it is never queued.

// profilesKey is the store key of the profiles (a JSON list).
const profilesKey = "schedule_profiles"

// Profile bounds.
const (
	profilesMax           = 20
	profileNameMax        = 40
	profileDescriptionMax = 500
	// paramGroupsSeen is how many groups' parameter blocks the cloud was
	// seen to write; an inverter may refuse the others' (6–8).
	paramGroupsSeen = 5
)

// ScheduleProfile is the spec's ScheduleProfile. A stored one is never
// changed in place: readers share it.
type ScheduleProfile struct {
	ID          string             `json:"id"`
	Name        string             `json:"name"`
	Description string             `json:"description,omitempty"`
	Groups      []scheduleGroupReq `json:"groups"`
}

// ProfileRef names a profile (State.schedule_profile).
type ProfileRef struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// profileRequest is the body of POST /schedule/profiles and PUT
// /schedule/profiles/{id}.
type profileRequest struct {
	// ID is taken, and ignored, so that a profile can be sent back as read.
	ID          string             `json:"id"`
	Name        string             `json:"name"`
	Description string             `json:"description"`
	Groups      []scheduleGroupReq `json:"groups"`
}

func (s *Server) profileRoutes(mux *http.ServeMux) {
	s.handle(mux, "GET /api/v1/schedule/profiles", s.protectDashboard(s.handleProfileList))
	s.handle(mux, "POST /api/v1/schedule/profiles", s.protect(RoleStandard, s.handleProfileCreate))
	s.handle(mux, "PUT /api/v1/schedule/profiles/{id}", s.protect(RoleStandard, s.handleProfileReplace))
	s.handle(mux, "DELETE /api/v1/schedule/profiles/{id}", s.protect(RoleStandard, s.handleProfileDelete))
	s.handle(mux, "POST /api/v1/schedule/profiles/{id}/apply", s.protect(RoleStandard, s.handleProfileApply))
}

// ---------- the stored list ----------

// loadProfiles is the stored list, read once: only this process writes it.
func (s *Server) loadProfiles() ([]ScheduleProfile, error) {
	s.profMu.Lock()
	defer s.profMu.Unlock()
	return s.loadProfilesLocked()
}

func (s *Server) loadProfilesLocked() ([]ScheduleProfile, error) {
	if s.profLoaded {
		return s.profiles, nil
	}
	v, ok, err := s.st.Setting(profilesKey)
	if err != nil {
		return nil, err
	}
	var list []ScheduleProfile
	if ok {
		if err := json.Unmarshal([]byte(v), &list); err != nil {
			return nil, fmt.Errorf("schedule profiles: stored list: %w", err)
		}
	}
	s.profiles, s.profLoaded = list, true
	return list, nil
}

// saveProfilesLocked stores a new list (never the old one changed).
func (s *Server) saveProfilesLocked(list []ScheduleProfile) error {
	b, err := json.Marshal(list)
	if err != nil {
		return err
	}
	if err := s.st.SetSetting(profilesKey, string(b)); err != nil {
		return err
	}
	s.profiles = list
	return nil
}

// profileIndex is where the profile with the id is (-1: nowhere).
func profileIndex(list []ScheduleProfile, id string) int {
	return slices.IndexFunc(list, func(p ScheduleProfile) bool { return p.ID == id })
}

// profileID makes a new profile's id from its name: lower-case ASCII
// letters and digits, dashes between; numbered when taken.
func profileID(name string, list []ScheduleProfile) string {
	base := strings.Join(strings.FieldsFunc(strings.ToLower(name), func(r rune) bool {
		return (r < 'a' || r > 'z') && (r < '0' || r > '9')
	}), "-")
	if base == "" {
		base = "profile"
	}
	id := base
	for n := 2; profileIndex(list, id) >= 0; n++ {
		id = fmt.Sprintf("%s-%d", base, n)
	}
	return id
}

// ---------- checking a definition ----------

// checkProfileName is the trimmed name, or why it is not one. self is the
// profile being replaced ("": a new one).
func checkProfileName(name, self string, list []ScheduleProfile) (string, *problem) {
	name = strings.TrimSpace(name)
	if n := utf8.RuneCountInString(name); n < 1 || n > profileNameMax || strings.ContainsFunc(name, unicode.IsControl) {
		return "", badFieldPtr("name", fmt.Sprintf("must be 1..%d characters, on one line", profileNameMax))
	}
	for _, p := range list {
		if p.ID != self && strings.EqualFold(p.Name, name) {
			return "", badFieldPtr("name", "another profile has this name")
		}
	}
	return name, nil
}

// checkProfileGroups is a definition's groups as they are stored: valid
// for this inverter, every window in use with all of its settings, the
// others as unused groups, and the running override's window left out.
func (s *Server) checkProfileGroups(in []scheduleGroupReq) ([]scheduleGroupReq, *problem, error) {
	if len(in) != scheduleGroups {
		return nil, badFieldPtr("groups", fmt.Sprintf("exactly %d groups are required", scheduleGroups)), nil
	}
	ov, err := s.loadOverride()
	if err != nil {
		return nil, nil, err
	}
	power, err := s.schedulePower()
	if err != nil {
		return nil, nil, err
	}
	out := make([]scheduleGroupReq, scheduleGroups)
	for i, g := range in {
		if !g.Enabled || ov.wrote(i+1, g) {
			out[i] = clearedGroup(i + 1)
			out[i].ExportLimitW = nil // applying leaves its parameter block
			continue
		}
		g.Index, g.Default = i+1, nil
		if !isForceMode(g.WorkMode) {
			g.PV = nil // /state shows one; no write takes it
		}
		if p := s.checkProfileWindow(g); p != nil {
			return nil, p, nil
		}
		out[i] = g
	}
	if power != nil {
		if p := overSchedulePower(out, nil, power.MaxW); p != nil {
			return nil, p, nil
		}
	}
	if _, _, p := validateSchedule(scheduleRequest{Enabled: true, Groups: out}); p != nil {
		return nil, p, nil
	}
	return out, nil, nil
}

// wrote reports whether g, sent as group k, is the override's window.
func (o *schedOverride) wrote(k int, g scheduleGroupReq) bool {
	return o != nil && k == o.Group && g.Start == o.Start && g.End == o.End && g.WorkMode == o.Mode
}

// checkProfileWindow refuses Amber's mode, which foxess-local keeps but
// never creates, and a window in use that leaves a setting out: on PUT
// /schedule that keeps what the inverter holds, here it would keep what
// the last profile left. The settings in a parameter block the inverter
// does not serve may be left out.
func (s *Server) checkProfileWindow(g scheduleGroupReq) *problem {
	if g.WorkMode == workModeVPPDischarge {
		return badFieldPtr(fmt.Sprintf("groups[%d].work_mode", g.Index-1),
			"vpp-discharge cannot be kept in a profile: foxess-local cannot create it")
	}
	force := isForceMode(g.WorkMode)
	block := g.Index <= paramGroupsSeen || s.holdsParams(g.Index)
	for _, f := range []struct {
		name    string
		missing bool
	}{
		{"import_limit_w", block && g.ImportLimitW == nil},
		{"export_limit_w", block && g.ExportLimitW == nil},
		{"pv", block && force && g.PV == nil},
		{"after_cutoff", force && g.AfterCutoff == nil},
	} {
		if f.missing {
			return badFieldPtr(fmt.Sprintf("groups[%d].%s", g.Index-1, f.name), "required in a profile")
		}
	}
	return nil
}

// holdsParams reports whether group k's parameter block has been read.
func (s *Server) holdsParams(k int) bool {
	_, _, ok, err := s.st.RegisterRead(groupParamBase + groupParamStride*(k-1) + gpImportHi)
	return ok && err == nil
}

// ---------- the profile the inverter holds ----------

// runningProfile is the profile whose windows the inverter holds, the
// override's window left out (nil: none, the scheduler is off, or the
// table is not known).
func (s *Server) runningProfile(held Schedule) *ProfileRef {
	if !held.Enabled || held.Revision == "" {
		return nil
	}
	list, err := s.loadProfiles()
	if err != nil {
		slog.Error("schedule profiles: unreadable", "err", err)
		return nil
	}
	if len(list) == 0 {
		return nil
	}
	ov, err := s.loadOverride()
	if err != nil {
		slog.Error("schedule profiles: the override is unreadable", "err", err)
		return nil
	}
	for _, p := range list {
		if p.heldBy(held, ov) {
			return &ProfileRef{ID: p.ID, Name: p.Name}
		}
	}
	return nil
}

// heldBy reports whether the table holds the profile's windows. An off
// group's fields are placeholders.
func (p ScheduleProfile) heldBy(held Schedule, ov *schedOverride) bool {
	if len(p.Groups) != len(held.Groups) {
		return false
	}
	for i, g := range p.Groups {
		h := held.Groups[i]
		on := h.Enabled && (ov == nil || ov.Group != i+1 || h.Start != ov.Start || h.WorkMode != ov.Mode)
		if g.Enabled != on || g.Enabled && !g.sameAs(h) {
			return false
		}
	}
	return true
}

// ---------- handlers ----------

// handleProfileList is GET /schedule/profiles (spec listScheduleProfiles).
func (s *Server) handleProfileList(w http.ResponseWriter, _ *http.Request, _ Token) {
	list, err := s.loadProfiles()
	if err != nil {
		s.internal(w, err)
		return
	}
	if list == nil {
		list = []ScheduleProfile{}
	}
	writeJSON(w, http.StatusOK, struct {
		Items []ScheduleProfile `json:"items"`
	}{list})
}

// handleProfileCreate is POST /schedule/profiles (spec createScheduleProfile).
func (s *Server) handleProfileCreate(w http.ResponseWriter, r *http.Request, tk Token) {
	s.putProfile(w, r, tk, "")
}

// handleProfileReplace is PUT /schedule/profiles/{id} (spec replaceScheduleProfile).
func (s *Server) handleProfileReplace(w http.ResponseWriter, r *http.Request, tk Token) {
	s.putProfile(w, r, tk, r.PathValue("id"))
}

// putProfile stores a definition: a new profile (id ""), or in place of
// the one with the id. Nothing is written to the inverter.
func (s *Server) putProfile(w http.ResponseWriter, r *http.Request, tk Token, id string) {
	var req profileRequest
	if err := readBody(r, &req); err != nil {
		writeProblem(w, http.StatusBadRequest, badField("body", err.Error()))
		return
	}
	groups, p, err := s.checkProfileGroups(req.Groups)
	if err != nil {
		s.internal(w, err)
		return
	}
	var prof ScheduleProfile
	if p == nil {
		prof, p, err = s.storeProfile(id, req.Name, req.Description, groups)
	}
	switch {
	case errors.Is(err, errNoProfile):
		writeNotFound(w, "no schedule profile "+id)
		return
	case err != nil:
		s.internal(w, err)
		return
	case p != nil:
		writeProblem(w, http.StatusBadRequest, *p)
		return
	}
	status, did := http.StatusOK, "updated"
	if id == "" {
		status, did = http.StatusCreated, "created"
	}
	s.auditCommand(tk, fmt.Sprintf("schedule profile %q %s", prof.Name, did), confirmedNotApplicable)
	s.publishState(SectionScheduleProfiles)
	writeJSON(w, status, prof)
}

// errNoProfile: no profile has the id.
var errNoProfile = errors.New("no such schedule profile")

// checkProfileDescription is the trimmed description, or why it is not one.
// A replacement without it clears it: a profile is a whole definition.
func checkProfileDescription(d string) (string, *problem) {
	d = strings.TrimSpace(d)
	if n := utf8.RuneCountInString(d); n > profileDescriptionMax || strings.ContainsFunc(d, func(r rune) bool {
		return unicode.IsControl(r) && r != '\n' && r != '\t'
	}) {
		return "", badFieldPtr("description", fmt.Sprintf("at most %d characters, on one line or several", profileDescriptionMax))
	}
	return d, nil
}

// storeProfile adds a profile (id "") or replaces the one with the id.
func (s *Server) storeProfile(id, name, description string, groups []scheduleGroupReq) (ScheduleProfile, *problem, error) {
	s.profMu.Lock()
	defer s.profMu.Unlock()
	list, err := s.loadProfilesLocked()
	if err != nil {
		return ScheduleProfile{}, nil, err
	}
	at := profileIndex(list, id)
	switch {
	case id != "" && at < 0:
		return ScheduleProfile{}, nil, errNoProfile
	case id == "" && len(list) >= profilesMax:
		return ScheduleProfile{}, badFieldPtr("name", fmt.Sprintf("there are %d profiles already; delete one first", profilesMax)), nil
	}
	name, p := checkProfileName(name, id, list)
	if p == nil {
		description, p = checkProfileDescription(description)
	}
	if p != nil {
		return ScheduleProfile{}, p, nil
	}
	next := slices.Clone(list)
	if id == "" {
		id, at = profileID(name, list), len(list)
		next = append(next, ScheduleProfile{})
	}
	next[at] = ScheduleProfile{ID: id, Name: name, Description: description, Groups: groups}
	return next[at], nil, s.saveProfilesLocked(next)
}

// handleProfileDelete is DELETE /schedule/profiles/{id} (spec
// deleteScheduleProfile). The inverter keeps its schedule.
func (s *Server) handleProfileDelete(w http.ResponseWriter, r *http.Request, tk Token) {
	id := r.PathValue("id")
	name, err := s.dropProfile(id)
	if errors.Is(err, errNoProfile) {
		writeNotFound(w, "no schedule profile "+id)
		return
	}
	if err != nil {
		s.internal(w, err)
		return
	}
	s.auditCommand(tk, fmt.Sprintf("schedule profile %q deleted", name), confirmedNotApplicable)
	s.publishState(SectionScheduleProfiles)
	w.WriteHeader(http.StatusNoContent)
}

// dropProfile removes a profile and returns its name.
func (s *Server) dropProfile(id string) (string, error) {
	s.profMu.Lock()
	defer s.profMu.Unlock()
	list, err := s.loadProfilesLocked()
	if err != nil {
		return "", err
	}
	at := profileIndex(list, id)
	if at < 0 {
		return "", errNoProfile
	}
	return list[at].Name, s.saveProfilesLocked(slices.Delete(slices.Clone(list), at, at+1))
}

// handleProfileApply is POST /schedule/profiles/{id}/apply (spec
// applyScheduleProfile).
func (s *Server) handleProfileApply(w http.ResponseWriter, r *http.Request, tk Token) {
	list, err := s.loadProfiles()
	if err != nil {
		s.internal(w, err)
		return
	}
	at := profileIndex(list, r.PathValue("id"))
	if at < 0 {
		writeNotFound(w, "no schedule profile "+r.PathValue("id"))
		return
	}
	// held through the write: no override may start or end meanwhile
	s.ovMu.Lock()
	defer s.ovMu.Unlock()
	ov, err := s.loadOverride()
	if err != nil {
		s.internal(w, err)
		return
	}
	if ov != nil {
		until := ov.Until.UTC()
		writeProblem(w, http.StatusConflict, problem{
			Title: "Schedule override running", Code: "override_active", Applied: confirmedNo, Until: &until,
			Detail: fmt.Sprintf("%q holds a schedule override until %s; nothing was written", ov.Holder, until.Format(time.RFC3339)),
		})
		return
	}
	resp := s.applyProfile(r.Context(), tk, list[at])
	if resp.conflict {
		// the table had changed since the last poll; the store has it now
		resp = s.applyProfile(r.Context(), tk, list[at])
	}
	s.writeCommand(w, resp)
}

// applyProfile writes the profile over the table as the store knows it
// (ovMu is held); a conflict when the inverter's table is another.
func (s *Server) applyProfile(ctx context.Context, tk Token, prof ScheduleProfile) commandResponse {
	held, _, err := s.storedSchedule()
	if err != nil {
		return scheduleUnreadable(err)
	}
	if held.Revision == "" {
		// without one the write could be queued (D-039)
		return commandResponse{status: http.StatusServiceUnavailable, body: problem{
			Title: "Schedule unknown", Code: "schedule_unknown", Applied: confirmedNo,
			Detail: "the inverter's schedule has not been read yet; retry once the settings are read",
		}}
	}
	s.groupParams(held.Groups)
	power, err := s.schedulePower()
	if err != nil {
		return scheduleUnreadable(err)
	}
	if power != nil {
		if p := overSchedulePower(prof.Groups, held.Groups, power.MaxW); p != nil {
			return commandResponse{status: http.StatusBadRequest, body: *p}
		}
	}
	req := scheduleRequest{Enabled: true, Groups: prof.Groups, Revision: &held.Revision}
	_, next, p := validateSchedule(req)
	if p != nil {
		return commandResponse{status: http.StatusBadRequest, body: *p}
	}
	summary := fmt.Sprintf("schedule profile %q applied", prof.Name)
	if d := scheduleChangeSummary(held, next, req.Groups); d != "" {
		summary += ": " + d
	}
	resp, _ := s.pushTable(ctx, tk, req, summary)
	return resp
}
