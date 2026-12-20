package cli

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"cncdeck/carvera"
	"cncdeck/gcode"
	"cncdeck/internal/appconfig"
	"cncdeck/studio"
	"cncdeck/z1"
)

func readProgram(name string) ([]byte, error) {
	f, e := os.Open(name)
	if e != nil {
		return nil, e
	}
	defer f.Close()
	b, e := io.ReadAll(io.LimitReader(f, gcode.MaxBytes+1))
	if len(b) > gcode.MaxBytes {
		return nil, errors.New("program exceeds 32 MiB")
	}
	return b, e
}
func (a *cli) inspect(args []string) error {
	f := a.flags("inspect")
	compare := f.Bool("z1", false, "compare Z1 Studio export time against known G1 feed moves")
	log := f.Bool("z1-log", false, "summarize playback markers from a local Z1 Studio log")
	setup := f.String("setup", "", "optional JSON setup; no machine connection is made")
	if e := parseFlags(f, args); e != nil {
		return e
	}
	if f.NArg() != 1 {
		return errors.New("usage: cncdeck inspect [--setup FILE.json] [--z1] PROGRAM.nc | PROJECT.mks | --z1-log STUDIO.txt")
	}
	if *log {
		if *compare || *setup != "" {
			return errors.New("--z1-log reads a log by itself. Omit --z1 and --setup")
		}
		return a.inspectStudioLog(f.Arg(0))
	}
	if strings.EqualFold(filepath.Ext(f.Arg(0)), ".mks") {
		if *compare {
			return errors.New("--z1 compares the time in an exported .nc file. Omit it to inspect a .mks project")
		}
		if *setup != "" {
			return errors.New("--setup applies only to G-code. Studio inspection reads the saved project metadata")
		}
		b, err := readProgram(f.Arg(0))
		if err != nil {
			return err
		}
		report, err := studio.Inspect(b)
		if err != nil {
			return err
		}
		return a.print("studio", report)
	}
	var s gcode.Setup
	if *setup != "" {
		b, e := os.ReadFile(*setup)
		if e != nil {
			return e
		}
		d := json.NewDecoder(bytes.NewReader(b))
		d.DisallowUnknownFields()
		if e = d.Decode(&s); e != nil {
			return e
		}
		if e = d.Decode(new(any)); e != io.EOF {
			return errors.New("setup must contain exactly one JSON value")
		}
	}
	b, e := readProgram(f.Arg(0))
	if e != nil {
		return e
	}
	r, e := gcode.Inspect(b, s)
	if e != nil {
		return e
	}
	if !*compare {
		return a.print("inspect", r)
	}
	timing, err := z1.Compare(b)
	if err != nil {
		return err
	}
	return a.print("inspect", struct {
		gcode.Report
		Timing z1.Timing `json:"z1"`
	}{r, timing})
}

func (a *cli) inspectStudioLog(name string) error {
	file, err := os.Open(name)
	if err != nil {
		return errors.New("cannot open the Studio log")
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > z1.MaxLogBytes {
		return errors.New("expected a local Studio log file up to 128 MiB")
	}
	report, err := z1.ReadLog(file)
	if err != nil {
		return err
	}
	return a.print("z1-log", report)
}

func setupRequest(base, method, path string, body any, out any) error {
	b, e := json.Marshal(body)
	if e != nil {
		return e
	}
	req, e := http.NewRequest(method, strings.TrimRight(base, "/")+path, bytes.NewReader(b))
	if e != nil {
		return e
	}
	req.Header.Set("Content-Type", "application/json")
	if token := appconfig.APIToken(); token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	r, e := (&http.Client{Timeout: 30 * time.Second}).Do(req)
	if e != nil {
		return e
	}
	defer r.Body.Close()
	if r.StatusCode >= 400 {
		b, _ := io.ReadAll(io.LimitReader(r.Body, 65536))
		return apiError(r.StatusCode, b)
	}
	return json.NewDecoder(r.Body).Decode(out)
}

func (a *cli) inputWizard(args []string, in io.Reader, prompts io.Writer) error {
	f := a.flags("inputs verify")
	base := f.String("url", "http://127.0.0.1:8080", "daemon URL")
	if e := parseFlags(f, args); e != nil {
		return e
	}
	if f.NArg() != 1 {
		return errors.New("usage: cncdeck inputs verify [--url URL] cover|probe|toolsetter|estop")
	}
	var r carvera.Record
	if e := setupRequest(*base, "POST", "/input-checks", map[string]string{"input": f.Arg(0)}, &r); e != nil {
		return e
	}
	var check carvera.InputVerification
	if e := json.Unmarshal(r.Result, &check); e != nil {
		return e
	}
	fmt.Fprintf(prompts, "Input check %s. This reads inputs only; it does not move, reset, or unlock the machine.\n", r.ID)
	if check.Input == "estop" {
		fmt.Fprintln(prompts, "Pressing the physical emergency stop may leave the machine in Alarm after release; this check will not unlock it.")
	}
	reader := bufio.NewReader(in)
	for _, state := range check.Steps {
		fmt.Fprintf(prompts, "Place %s in state '%s', keep it there, then press Enter (Ctrl-C cancels): ", check.Input, state)
		if _, e := reader.ReadString('\n'); e != nil {
			return fmt.Errorf("input check stopped without confirmation: %w", e)
		}
		if e := setupRequest(*base, "POST", "/input-checks/"+r.ID+"/samples", map[string]string{"state": state}, &r); e != nil {
			return e
		}
	}
	return a.print("inputs-verify", r)
}
