package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"cncdeck/internal/appconfig"
	"cncdeck/workspace"
)

func (a *cli) workspaceCommand(args []string) error {
	if len(args) > 0 && args[0] == "jaws" {
		return a.jawCommand(args[1:])
	}
	command := "show"
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		command, args = args[0], args[1:]
	}
	f := a.flags("workspace " + command)
	base := f.String("url", "http://127.0.0.1:8080", "daemon URL")
	out := f.String("out", "", "write JSON response to file")
	revision := f.Int("revision", -1, "expected setup revision; default reads current revision")
	clearance := f.Float64("clearance", 10, "preview clearance above setup in mm")
	search := f.Float64("search", 8, "contact search distance in mm")
	feed := f.Float64("feed", 60, "simulated probing feed in mm/min")
	fault := f.String("fault", "", "simulation fault: no-contact, stuck, disconnect")
	dx := f.Float64("dx", 0, "simulated stock X displacement (mm)")
	dy := f.Float64("dy", 0, "simulated stock Y displacement (mm)")
	dz := f.Float64("dz", 0, "simulated stock Z displacement (mm)")
	yaw := f.Float64("yaw", 0, "simulated stock angle difference (degrees)")
	f.Usage = func() {
		fmt.Fprintln(a.Err, "Usage: cncdeck workspace [show|save FILE|catalog|models|download CATALOG|import FILE|plan top/corner/rectangle|simulate PLAN_ID|measurements|history|preflight FILE] [options]\nAll workspace operations are local software operations; no machine commands are sent.")
		f.PrintDefaults()
	}
	if e := parseFlags(f, args); e != nil {
		return e
	}
	one := func() (string, error) {
		if f.NArg() != 1 {
			return "", errors.New("this workspace command requires one argument")
		}
		return f.Arg(0), nil
	}
	method, path := "GET", "/workspace"
	var body any
	var raw []byte
	switch command {
	case "show", "catalog", "models", "measurements", "history":
		if f.NArg() != 0 {
			return errors.New("unexpected workspace arguments")
		}
		if command != "show" {
			path += "/" + command
		}
	case "save":
		name, e := one()
		if e != nil {
			return e
		}
		b, e := os.ReadFile(name)
		if e != nil {
			return e
		}
		var s workspace.Setup
		d := json.NewDecoder(bytes.NewReader(b))
		d.DisallowUnknownFields()
		if e = d.Decode(&s); e != nil {
			return e
		}
		if e = d.Decode(new(any)); e != io.EOF {
			return errors.New("expected one setup JSON object")
		}
		method, body = "PUT", s
	case "download":
		id, e := one()
		if e != nil {
			return e
		}
		method, path, body = "POST", "/workspace/models/download", map[string]string{"catalog_id": id}
	case "import":
		name, e := one()
		if e != nil {
			return e
		}
		file, e := os.Open(name)
		if e != nil {
			return e
		}
		defer file.Close()
		raw, e = io.ReadAll(io.LimitReader(file, workspace.MaxModelBytes+1))
		if e != nil {
			return e
		}
		if len(raw) > workspace.MaxModelBytes {
			return errors.New("model exceeds 32 MiB")
		}
		method, path = "POST", "/workspace/models/import?name="+url.QueryEscape(filepath.Base(name))
	case "plan", "preflight":
		arg, e := one()
		if e != nil {
			return e
		}
		rev := *revision
		if rev < 0 {
			var s workspace.Setup
			if e = setupRequest(*base, "GET", "/workspace", nil, &s); e != nil {
				return e
			}
			rev = s.Revision
		}
		method = "POST"
		if command == "plan" {
			path = "/workspace/plans"
			body = workspace.PlanRequest{Revision: rev, Kind: arg, Clearance: *clearance, Search: *search, Feed: *feed}
		} else {
			data, e := readProgram(arg)
			if e != nil {
				return e
			}
			path = "/workspace/preflight"
			body = map[string]any{"revision": rev, "program": string(data)}
		}
	case "simulate":
		id, e := one()
		if e != nil {
			return e
		}
		method, path, body = "POST", "/workspace/measurements/simulate", workspace.SimulationRequest{PlanID: id, Offset: workspace.Vec3{*dx, *dy, *dz}, YawDelta: *yaw, Fault: *fault}
	default:
		return errors.New("unknown workspace command; use 'cncdeck workspace --help'")
	}
	var e error
	if raw == nil && body != nil {
		raw, e = json.Marshal(body)
		if e != nil {
			return e
		}
	}
	req, e := http.NewRequest(method, strings.TrimRight(*base, "/")+path, bytes.NewReader(raw))
	if e != nil {
		return e
	}
	req.Header.Set("Content-Type", "application/json")
	if command == "import" {
		req.Header.Set("Content-Type", "application/octet-stream")
	}
	if token := appconfig.APIToken(); token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	res, e := (&http.Client{Timeout: 60 * time.Second}).Do(req)
	if e != nil {
		return e
	}
	defer res.Body.Close()
	b, e := io.ReadAll(io.LimitReader(res.Body, 8<<20))
	if e != nil {
		return e
	}
	if res.StatusCode >= 400 {
		return apiError(res.StatusCode, b)
	}
	if *out != "" {
		if e = os.WriteFile(*out, b, 0600); e != nil {
			return e
		}
	}
	return a.printBytes("workspace-"+command, b)
}
