package api

import (
	"context"
	"net/http/httptest"
	"os"
	"os/exec"
	"testing"
	"time"

	"cncdeck/carvera"
	"cncdeck/simulator"
	"cncdeck/workspace"
)

func TestJawIndicationBrowser(t *testing.T) {
	if os.Getenv("CNCDECK_TEST_BROWSER") == "" {
		t.Skip("set CNCDECK_TEST_BROWSER to run in Chrome")
	}
	tool, target, tlo := 999990, -1, 48.402
	sim, e := simulator.Start(simulator.Faults{DropNextBarrierReply: true, ProbeDelay: 500 * time.Millisecond, Version: "2.2.0c", TargetTool: &target, ToolNumber: &tool, ToolOffset: &tlo, JawStart: &[3]float64{-2, -2, -3}, JawFixture: &simulator.JawFixture{TopXY: [2]float64{-169.765, -64.8941}, TopZ: -15, FaceAxis: 1, FaceSign: 1, FaceCenter: -72.0}, ConfigText: "coordinate.clearance_z -3\ncoordinate.anchor1_x -287.765\ncoordinate.anchor1_y -202.14\ncoordinate.anchor_width 15\nsoft_endstop.x_min -302\nsoft_endstop.y_min -212\nsoft_endstop.z_min -121\n"})
	if e != nil {
		t.Fatal(e)
	}
	defer sim.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	c, e := carvera.Open(ctx, carvera.Config{Target: sim.Address(), Capability: carvera.JawIndication, ExpectedModel: "CA1, 2, 0, 0", ExpectedFirmware: "2.2.0c", Database: t.TempDir() + "/test.db", ConfigurationDirectory: t.TempDir()})
	if e != nil {
		t.Fatal(e)
	}
	defer c.Close()
	cfg, e := c.BackupConfiguration(ctx)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = c.SaveProfile(ctx, cfg.ID); e != nil {
		t.Fatal(e)
	}
	s := workspace.Default()
	j, e := workspace.PreviewJaws(workspace.JawRequest{Setup: s, ViseID: "vise-1", Action: "mount", Kind: "fixed", Anchor: "M6-X073-Y171"})
	if e != nil {
		t.Fatal(e)
	}
	if _, e = c.SaveWorkspace(j.Setup); e != nil {
		t.Fatal(e)
	}
	http := httptest.NewServer((Server{Machine: c}).Handler())
	defer http.Close()
	out, e := exec.CommandContext(ctx, "node", "../tests/jaw_indication_smoke.cjs", http.URL).CombinedOutput()
	if e != nil {
		t.Fatalf("%s: %v", out, e)
	}
}
