package cli

import (
	"cncdeck/workspace"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"
)

// These commands use workspace endpoints only. --save changes local records,
// never hardware. Search and candidate commit keep installed geometry separate.
func (a *cli) jawCommand(args []string) error {
	command := "show"
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		command, args = args[0], args[1:]
	}
	f := a.flags("workspace jaws " + command)
	base := f.String("url", "http://127.0.0.1:8080", "daemon URL")
	id := f.String("vise", "vise-1", "jaw pair ID")
	kind := f.String("jaw", "fixed", "fixed or adjustable")
	hole := f.String("hole", "", "left bolt hole identity")
	rotation := f.Float64("rotation", 0, "nominal XY angle")
	slot := f.Float64("slot", 0, "adjustable slot offset mm (−10 to +10)")
	save := f.Bool("save", false, "persist the software setup/result; default is preview")
	out := f.String("out", "", "write complete JSON to file")
	mode := f.String("mode", "adjustable", "search adjustable only or both jaws")
	sx := f.Float64("stock-x", 0, "planned rough-stock length mm")
	sy := f.Float64("stock-y", 0, "planned rough-stock width mm")
	sz := f.Float64("stock-z", 0, "planned rough-stock height mm")
	height := f.Float64("support", 25.4, "support/parallels height above plate mm")
	along := f.Float64("along", 0, "stock along-face offset mm")
	offset := f.Float64("error-mm", 0, "simulated normal face error")
	angle := f.Float64("error-degrees", 0, "simulated face alignment error")
	candidateFile := f.String("candidates", "", "search-result JSON file for commit")
	index := f.Int("index", 1, "candidate number, starting at 1")
	reported := f.Bool("operator-reported", false, "confirm an existing physical clamp/release observation; sends no command")
	f.Usage = func() {
		fmt.Fprintln(a.Err, "Usage: cncdeck workspace jaws [show|mount|rotate-setup|smooth-inserts|fit-adjustable|place-stock|plan-face|simulate-face|simulate-clamp|search|commit|report-clamped|report-released] [options]\nSimulation/local records only. Face indication measures error; it never mechanically aligns a jaw.")
		f.PrintDefaults()
	}
	if e := parseFlags(f, args); e != nil {
		return e
	}
	if f.NArg() != 0 {
		return errors.New("unexpected jaw arguments")
	}
	var s workspace.Setup
	if e := setupRequest(*base, "GET", "/workspace", nil, &s); e != nil {
		return e
	}
	var value any
	path := "/workspace/jaws/preview"
	q := workspace.JawRequest{Setup: s, ViseID: *id}
	var result workspace.JawPreview
	switch command {
	case "show":
	case "mount":
		q.Action = "mount"
		q.Kind = *kind
		q.Anchor = *hole
	case "rotate-setup", "smooth-inserts":
		q.Action = command
	case "fit-adjustable":
		q.Action = command
	case "place-stock":
		q.Action = command
		q.SupportHeight = height
		q.AlongFace = along
	case "simulate-clamp":
		q.Action = command
	case "plan-face", "simulate-face":
		fq := workspace.FaceRequest{Setup: s, ViseID: *id, Search: 8, Clearance: 10, Offset: *offset, Angle: *angle}
		if command == "plan-face" {
			var p workspace.FacePlan
			if e := setupRequest(*base, "POST", "/workspace/jaws/indication/plan", fq, &p); e != nil {
				return e
			}
			value = p
		} else {
			var r workspace.FaceResult
			if e := setupRequest(*base, "POST", "/workspace/jaws/indication/simulate", fq, &r); e != nil {
				return e
			}
			if *save && r.State == "simulated" {
				if e := setupRequest(*base, "PUT", "/workspace", r.Setup, &r.Setup); e != nil {
					return e
				}
			}
			value = r
		}
		return a.jawOutput(command, value, *out)
	case "search":
		size := s.Stock.Size
		for i, p := range []*float64{sx, sy, sz} {
			if *p != 0 {
				size[i] = *p
			}
		}
		var r workspace.JawAlternatives
		if e := setupRequest(*base, "POST", "/workspace/jaws/search", workspace.JawSearch{Setup: s, ViseID: *id, Mode: *mode, StockSize: size}, &r); e != nil {
			return e
		}
		return a.jawOutput(command, r, *out)
	case "commit":
		if *candidateFile == "" {
			return errors.New("commit requires --candidates search-result.json --index N")
		}
		b, e := os.ReadFile(*candidateFile)
		if e != nil {
			return e
		}
		var r workspace.JawAlternatives
		if e = json.Unmarshal(b, &r); e != nil {
			return e
		}
		if *index < 1 || *index > len(r.Candidates) {
			return errors.New("candidate index out of range")
		}
		var next workspace.Setup
		if e = setupRequest(*base, "POST", "/workspace/jaws/commit", map[string]any{"revision": s.Revision, "candidate": r.Candidates[*index-1]}, &next); e != nil {
			return e
		}
		return a.jawOutput(command, next, *out)
	case "report-clamped", "report-released":
		var next workspace.Setup
		if e := setupRequest(*base, "POST", "/workspace/jaws/clamp-report", map[string]any{"revision": s.Revision, "vise_id": *id, "action": command, "operator_reported": *reported}, &next); e != nil {
			return e
		}
		return a.jawOutput(command, next, *out)
	default:
		return errors.New("unknown jaw command; use 'cncdeck workspace jaws --help'")
	}
	if command == "mount" || command == "rotate-setup" {
		f.Visit(func(p *flag.Flag) {
			if p.Name == "rotation" {
				q.Rotation = rotation
			}
			if p.Name == "slot" {
				q.SlotOffset = slot
			}
		})
	}
	if e := setupRequest(*base, "POST", path, q, &result); e != nil {
		return e
	}
	if *save {
		if e := setupRequest(*base, "PUT", "/workspace", result.Setup, &result.Setup); e != nil {
			return e
		}
	}
	return a.jawOutput(command, result, *out)
}
func (a *cli) jawOutput(command string, value any, out string) error {
	b, e := json.Marshal(value)
	if e != nil {
		return e
	}
	if out != "" {
		if e = os.WriteFile(out, append(b, '\n'), 0600); e != nil {
			return e
		}
	}
	return a.printBytes("workspace-jaws-"+command, b)
}
