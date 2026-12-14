package carvera

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"cncdeck/simulator"
	"cncdeck/workspace"
)

func stagedJaw(t *testing.T, fault string) (*Controller, workspace.Setup, simulator.Faults) {
	t.Helper()
	tool, tlo := 999990, 48.402
	f := simulator.Faults{JawStart: &[3]float64{-160, -110, -60}, ToolNumber: &tool, ToolOffset: &tlo, Probe: fault}
	c := setupMachine(t, "framed", f)
	setupProfile(t, c)
	s := workspace.Default()
	s.Stock.Removed = true
	s.Probe.Kind = "xyz"
	j, e := workspace.PreviewJaws(workspace.JawRequest{Setup: s, ViseID: "vise-1", Action: "mount", Kind: "fixed", Anchor: "M6-X073-Y171"})
	if e != nil {
		t.Fatal(e)
	}
	s, e = c.SaveWorkspace(j.Setup)
	if e != nil {
		t.Fatal(e)
	}
	return c, s, f
}
func TestStagedJawSweep(t *testing.T) {
	ctx := context.Background()
	for _, fault := range []string{"", "no-contact", "malformed", "disconnect"} {
		t.Run("probe_"+fault, func(t *testing.T) {
			c, s, _ := stagedJaw(t, fault)
			p, e := c.PreviewJawSweep(ctx, s.Revision, "vise-1")
			if e != nil || p.ID == "" || len(p.Problems) > 0 {
				t.Fatal(p.Problems, e)
			}
			if slices.ContainsFunc(c.sim.Commands(), func(s string) bool { return strings.HasPrefix(s, "G38.") || strings.HasPrefix(s, "G53 ") }) {
				t.Fatal("preview moved")
			}
			if _, e = c.RunJawSweep(ctx, p.ID, false); e == nil {
				t.Fatal("unconfirmed sweep")
			}
			r, e := c.RunJawSweep(ctx, p.ID, true)
			if e != nil {
				t.Fatal(e)
			}
			var got JawReading
			if err := json.Unmarshal(r.Result, &got); err != nil {
				t.Fatal(err)
			}
			if _, e = c.RunJawSweep(ctx, p.ID, true); e == nil {
				t.Fatal("replayed physical sweep")
			}
			seeks, moves := 0, 0
			for _, cmd := range c.sim.Commands() {
				if strings.HasPrefix(cmd, "G38.") {
					seeks++
				}
				if strings.HasPrefix(cmd, "G53 ") {
					moves++
				}
			}
			if fault != "" {
				if r.State == "completed" || got.Fit != nil || seeks != 1 || moves != 0 {
					t.Fatal(r.State, seeks, moves, got.Fit)
				}
				return
			}
			if r.State != "completed" || len(got.Centers) != 5 || got.Fit == nil || math.Abs(got.Fit.Across-.06) > .001 || math.Abs(got.Fit.Angle-.0572958) > .0001 || seeks != 5 || moves != 9 || got.Plan.Source != "simulator" {
				t.Fatal(r.State, r.Error, seeks, moves, got)
			}
			res, e := c.LatestJawReading("vise-1")
			if e != nil || res["matches_fixed_setup"] != true {
				t.Fatal(res, e)
			}
			s.Stock.Size[0]++
			s, e = c.SaveWorkspace(s)
			if e != nil {
				t.Fatal(e)
			}
			res, _ = c.LatestJawReading("vise-1")
			if res["matches_fixed_setup"] != true {
				t.Fatal("stock invalidated fixed jaw")
			}
			s.Vises[0].Jaws.Fixed.MountRevision++
			if _, e = c.SaveWorkspace(s); e != nil {
				t.Fatal(e)
			}
			res, _ = c.LatestJawReading("vise-1")
			if res["matches_fixed_setup"] != false {
				t.Fatal("remount retained current indication")
			}
		})
	}
}
func TestJawSweepRechecksInputsAndSetup(t *testing.T) {
	ctx := context.Background()
	c, s, f := stagedJaw(t, "")
	preview := func() JawSweep {
		p, e := c.PreviewJawSweep(ctx, s.Revision, "vise-1")
		if e != nil || p.ID == "" {
			t.Fatal(e, p.Problems)
		}
		return p
	}
	p := preview()
	f.ProbeInput = true
	c.sim.SetFaults(f)
	if _, e := c.RunJawSweep(ctx, p.ID, true); e == nil {
		t.Fatal("triggered probe allowed")
	}
	f.ProbeInput = false
	c.sim.SetFaults(f)
	p = preview()
	old := s.Revision
	s.Stock.Size[0]++
	s, _ = c.SaveWorkspace(s)
	if s.Revision == old {
		t.Fatal("setup change failed")
	}
	if _, e := c.RunJawSweep(ctx, p.ID, true); e == nil {
		t.Fatal("stale revision")
	}
	p = preview()
	c.haltEpoch.Add(1)
	if _, e := c.RunJawSweep(ctx, p.ID, true); e == nil {
		t.Fatal("sweep survived halt")
	}
	p = preview()
	if err := c.Reconnect(ctx); err != nil {
		t.Fatal(err)
	}
	if _, e := c.RunJawSweep(ctx, p.ID, true); e == nil {
		t.Fatal("sweep survived reconnect")
	}
	for _, cmd := range c.sim.Commands() {
		if strings.HasPrefix(cmd, "G38.") || strings.HasPrefix(cmd, "G53 ") {
			t.Fatal("sent motion", cmd)
		}
	}
}
func TestJawAccessIsSeparate(t *testing.T) {
	c := Controller{cfg: Config{Capability: JawIndication}}
	for _, op := range []intent{homeAxes, moveAxis, probeCommand, rawCommand, playJob, resumeControl, holdControl, resetFirmware, uploadFile} {
		if c.authorize(op) == nil {
			t.Fatal(op)
		}
	}
	for _, cap := range []Capability{ReadOnly, Storage, FirmwareMaintenance} {
		c.cfg.Capability = cap
		for _, op := range []intent{jawSeek, jawPosition, jawWait, jawApproachMove, jawApproachProbe} {
			if c.authorize(op) == nil {
				t.Fatal(cap, op)
			}
		}
	}
}

func TestHaltDuringJawSearch(t *testing.T) {
	c, s, f := stagedJaw(t, "")
	f.ProbeDelay = 2 * time.Second
	c.sim.SetFaults(f)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	p, e := c.PreviewJawSweep(ctx, s.Revision, "vise-1")
	if e != nil || p.ID == "" {
		t.Fatal(e, p.Problems)
	}
	result := make(chan Record, 1)
	go func() { r, _ := c.RunJawSweep(ctx, p.ID, true); result <- r }()
	for !slices.ContainsFunc(c.sim.Commands(), func(cmd string) bool { return strings.HasPrefix(cmd, "G38.") }) {
		select {
		case <-ctx.Done():
			t.Fatal("probe never started")
		case <-time.After(5 * time.Millisecond):
		}
	}
	if _, e = c.Control(ctx, "halt"); e != nil {
		t.Fatal(e)
	}
	r := <-result
	if r.State != "unknown" || slices.ContainsFunc(c.sim.Commands(), func(cmd string) bool { return strings.HasPrefix(cmd, "G53 ") }) {
		t.Fatal("sequence continued after halt", r.State, c.sim.Commands())
	}
}

func TestJawDirectionAndFit(t *testing.T) {
	for _, tc := range []struct {
		axis          int
		search, along float64
	}{{1, 1, 1}, {0, -1, 1}, {1, -1, -1}, {0, 1, -1}} {
		q := JawSweep{SearchAxis: tc.axis, SearchSign: tc.search, TraverseSign: tc.along, Span: 60, Probe: workspace.ProbeProfile{TipDiameter: 2}}
		r := JawReading{Plan: q}
		for i := 0; i < 5; i++ {
			pt := workspace.Vec3{-100, -100, -60}
			x := float64(i-2) * 15
			pt[1-tc.axis] += x * tc.along
			pt[tc.axis] += .002 * x * tc.search
			r.Centers = append(r.Centers, pt)
		}
		f := fitJawLine(r)
		if math.Abs(f.Across-.12) > 1e-6 || f.RMS > 1e-6 || math.Abs(f.FaceMidXY[tc.axis]-(-100+tc.search/math.Hypot(1, .002))) > 1e-6 {
			t.Fatal(q, f)
		}
	}
}

func automaticJaw(t *testing.T, fault string) (*Controller, workspace.Setup, simulator.Faults) {
	t.Helper()
	tool, target, tlo := 999990, -1, 48.402
	f := simulator.Faults{
		JawStart: &[3]float64{-2, -2, -3}, ToolNumber: &tool, TargetTool: &target, ToolOffset: &tlo, Probe: fault,
		JawFixture: &simulator.JawFixture{TopXY: [2]float64{-169.765, -64.8941}, TopZ: -15, FaceAxis: 1, FaceSign: 1, FaceCenter: -72},
		ConfigText: "coordinate.clearance_z -3\ncoordinate.anchor1_x -287.765\ncoordinate.anchor1_y -202.14\ncoordinate.anchor_width 15\nsoft_endstop.x_min -302\nsoft_endstop.y_min -212\nsoft_endstop.z_min -121\n",
	}
	c := setupMachine(t, "framed", f)
	setupProfile(t, c)
	s := workspace.Default()
	s.Stock.Removed = true
	s.Probe.Kind = "xyz"
	j, err := workspace.PreviewJaws(workspace.JawRequest{Setup: s, ViseID: "vise-1", Action: "mount", Kind: "fixed", Anchor: "M6-X073-Y171"})
	if err != nil {
		t.Fatal(err)
	}
	s, err = c.SaveWorkspace(j.Setup)
	if err != nil {
		t.Fatal(err)
	}
	return c, s, f
}

func jawMotion(commands []string) []string {
	var moves []string
	for _, cmd := range commands {
		if strings.HasPrefix(cmd, "G53 ") || strings.HasPrefix(cmd, "G38.") {
			moves = append(moves, cmd)
		}
	}
	return moves
}

func TestAutomaticJawRejectsChangedSetupAndTool(t *testing.T) {
	ctx := context.Background()
	c, s, f := automaticJaw(t, "")
	review := func(mode string) JawSweep {
		p, err := c.ReviewJaw(ctx, s.Revision, "vise-1", mode, 0)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	if p := review("find"); p.ID != "" || !strings.Contains(strings.Join(p.Problems, " "), "center of the fixed insert") {
		t.Fatal("descent offered from park", p)
	}
	p := review("overhead")
	if p.ID == "" || p.Approach == nil || math.Abs(p.Approach.Overhead[0]+169.765) > .001 || math.Abs(p.Approach.Overhead[1]+64.8941) > .001 {
		t.Fatal("nominal anchor transform", p)
	}
	c.mu.Lock()
	c.jawPreview.Expires = time.Now().Add(-time.Second)
	c.mu.Unlock()
	if _, err := c.RunJawSweep(ctx, p.ID, true); err == nil {
		t.Fatal("expired review")
	}
	p = review("overhead")
	other := 3
	f.TargetTool = &other
	c.sim.SetFaults(f)
	if _, err := c.RunJawSweep(ctx, p.ID, true); err == nil {
		t.Fatal("accepted pending change away from probe")
	}
	home := -1
	f.TargetTool, f.ToolNumber = &home, &other
	c.sim.SetFaults(f)
	if review("overhead").ID != "" {
		t.Fatal("non-probe tool accepted")
	}
	tool := 999990
	f.ToolNumber = &tool
	c.sim.SetFaults(f)
	s.MachineFromPlate = &workspace.Pose{Position: workspace.Vec3{100, 0, 0}}
	var err error
	s, err = c.SaveWorkspace(s)
	if err != nil {
		t.Fatal(err)
	}
	if p := review("overhead"); p.ID != "" || !strings.Contains(strings.Join(p.Problems, " "), "X path exceeds") {
		t.Fatal(p)
	}
	if got := jawMotion(c.sim.Commands()); len(got) != 0 {
		t.Fatal("dispatched after rejected review", got)
	}
}

func TestAutomaticJawStopsOnAcquisitionFault(t *testing.T) {
	for _, tc := range []struct {
		fault        string
		estimatedGap float64
		wantMoves    int
	}{
		{"no-contact", 0, 1}, {"malformed", 0, 1}, {"blocked-descent", 0, 4}, {"", 14, 1}, {"miss-side", 0, 5},
	} {
		t.Run(tc.fault+fmt.Sprint(tc.estimatedGap), func(t *testing.T) {
			ctx := context.Background()
			c, s, f := automaticJaw(t, tc.fault)
			p, err := c.ReviewJaw(ctx, s.Revision, "vise-1", "overhead", 0)
			if err != nil || p.ID == "" {
				t.Fatal(err, p.Problems)
			}
			r, err := c.RunJawSweep(ctx, p.ID, true)
			if err != nil || r.State != "completed" || r.Kind != "jaw-position" {
				t.Fatal(err, r)
			}
			if got := jawMotion(c.sim.Commands()); !slices.Equal(got, []string{"G53 G1 X-169.765 Y-64.894 F600"}) {
				t.Fatal(got)
			}
			if _, err := c.RunJawSweep(ctx, p.ID, true); err == nil {
				t.Fatal("replayed overhead move")
			}
			if tc.fault == "miss-side" {
				j := *f.JawFixture
				j.FaceCenter += 10
				f.JawFixture = &j
				c.sim.SetFaults(f)
			}
			p, err = c.ReviewJaw(ctx, s.Revision, "vise-1", "find", tc.estimatedGap)
			if err != nil || p.ID == "" {
				t.Fatal(err, p.Problems)
			}
			r, err = c.RunJawSweep(ctx, p.ID, true)
			if err != nil || r.State == "completed" || r.Error == "" {
				t.Fatal(err, r)
			}
			if got := jawMotion(c.sim.Commands())[1:]; len(got) != tc.wantMoves || !strings.HasPrefix(got[len(got)-1], "G38.") {
				t.Fatal("continued after fault", got)
			}
			var reading JawReading
			if err := json.Unmarshal(r.Result, &reading); err != nil || reading.Fit != nil || len(reading.Centers) != 0 {
				t.Fatal(err, reading)
			}
		})
	}
}

func TestLongJawMoveMaintainsWiFiConnection(t *testing.T) {
	c, s, f := automaticJaw(t, "")
	f.MotionDelay = 11 * time.Second
	c.sim.SetFaults(f)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	p, err := c.ReviewJaw(ctx, s.Revision, "vise-1", "overhead", 0)
	if err != nil || p.ID == "" {
		t.Fatal(err, p.Problems)
	}
	inspection, err := c.InspectJawPosition(s.Revision, "vise-1")
	if err != nil || inspection.AtOverhead {
		t.Fatal(err, inspection)
	}
	record, err := c.RunJawSweep(ctx, p.ID, true)
	if err != nil || record.State != "completed" {
		t.Fatal(err, record.Error)
	}
	cmds := c.sim.Commands()
	barrier := slices.Index(cmds, "M400")
	if barrier < 0 || slices.Index(cmds[barrier+1:], "realtime:3f") < 0 {
		t.Fatal("missing status queries while waiting", cmds)
	}
	polls := 0
	for _, cmd := range cmds[barrier+1:] {
		if cmd == "realtime:3f" {
			polls++
		}
	}
	if polls < 5 || len(jawMotion(cmds)) != 1 {
		t.Fatalf("%d polls, motions %v", polls, jawMotion(cmds))
	}
	inspection, err = c.InspectJawPosition(s.Revision, "vise-1")
	if err != nil || !inspection.AtOverhead {
		t.Fatal(err, inspection)
	}
}

func TestHardwareJawSweepUpdatesWorkspaceAndDecouplesProbeLabel(t *testing.T) {
	ctx := context.Background()
	tool, target, tlo := 999990, -1, 48.402
	f := simulator.Faults{
		Version:     "2.2.0c",
		JawStart:    &[3]float64{-160, -110, -60},
		ToolNumber:  &tool,
		TargetTool:  &target,
		ToolOffset:  &tlo,
		ProbeDelay:  5 * time.Millisecond,
		MotionDelay: 5 * time.Millisecond,
		ConfigText:  "coordinate.clearance_z -3\ncoordinate.anchor1_x -287.765\ncoordinate.anchor1_y -202.14\ncoordinate.anchor_width 15\nsoft_endstop.x_min -302\nsoft_endstop.y_min -212\nsoft_endstop.z_min -121\n",
	}
	c, sim := openMachiningController(t, f)
	setupProfile(t, c)

	s := workspace.Default()
	s.Stock.Removed = true
	s.Probe.Kind = "xyz"
	j, err := workspace.PreviewJaws(workspace.JawRequest{Setup: s, ViseID: "vise-1", Action: "mount", Kind: "fixed", Anchor: "M6-X073-Y171"})
	if err != nil {
		t.Fatal(err)
	}
	s, err = c.SaveWorkspace(j.Setup)
	if err != nil {
		t.Fatal(err)
	}
	if !s.Vises[0].Jaws.Fixed.NeedsReposition {
		t.Fatal("expected NeedsReposition=true before hardware indication")
	}

	// Verify E-Stop casing and sentence-cased jawInputs problem in ReviewJaw.
	f.EmergencyStop = true
	sim.SetFaults(f)
	pEstop, err := c.PreviewJawSweep(ctx, s.Revision, "vise-1")
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(pEstop.Problems, " ")
	if !strings.Contains(joined, "Spindle, laser, E-Stop and setter inputs must be known and inactive.") {
		t.Fatalf("expected sentence-cased E-Stop problem, got %v", pEstop.Problems)
	}
	f.EmergencyStop = false
	sim.SetFaults(f)

	p, err := c.PreviewJawSweep(ctx, s.Revision, "vise-1")
	if err != nil || p.ID == "" || len(p.Problems) > 0 {
		t.Fatalf("PreviewJawSweep: id=%q probs=%v err=%v", p.ID, p.Problems, err)
	}
	rec, err := c.RunJawSweep(ctx, p.ID, true)
	if err != nil || rec.State != "completed" {
		t.Fatalf("RunJawSweep: state=%s err=%v detail=%s", rec.State, err, rec.Error)
	}

	// Reload workspace: NeedsReposition must be cleared and hardware FaceRegistration persisted.
	after, err := c.Workspace()
	if err != nil {
		t.Fatal(err)
	}
	if after.Vises[0].Jaws.Fixed.NeedsReposition {
		t.Fatal("expected fixed.NeedsReposition to be cleared after completed hardware jaw sweep")
	}
	reg := after.Vises[0].Jaws.Registration
	if reg == nil || reg.Source != "machine" || reg.State != "indicated" || !reg.HardwareVerified {
		t.Fatalf("expected hardware-verified machine FaceRegistration, got %+v", reg)
	}
	if err := after.Validate(); err != nil {
		t.Fatalf("workspace with persisted hardware registration failed validation: %v", err)
	}
	placed, err := workspace.PreviewJaws(workspace.JawRequest{Setup: after, ViseID: "vise-1", Action: "place-stock"})
	if err != nil {
		t.Fatal(err)
	}
	if placed.Setup.Stock.Holding.Basis != "measured-registration" {
		t.Fatalf("expected measured-registration basis after PlaceStock, got %q", placed.Setup.Stock.Holding.Basis)
	}

	// Cosmetic Probe.Label edit must NOT invalidate LatestJawReading matching.
	after.Probe.Label = "Renamed 3D Probe"
	after, err = c.SaveWorkspace(after)
	if err != nil {
		t.Fatal(err)
	}
	latest, err := c.LatestJawReading("vise-1")
	if err != nil || latest["matches_fixed_setup"] != true {
		t.Fatalf("cosmetic Probe.Label edit invalidated LatestJawReading: %+v err=%v", latest, err)
	}

	// Changing TipDiameter MUST invalidate LatestJawReading matching.
	after.Probe.TipDiameter = 3.0
	after, err = c.SaveWorkspace(after)
	if err != nil {
		t.Fatal(err)
	}
	latest, err = c.LatestJawReading("vise-1")
	if err != nil || latest["matches_fixed_setup"] != false {
		t.Fatalf("TipDiameter edit retained LatestJawReading match: %+v err=%v", latest, err)
	}
}
