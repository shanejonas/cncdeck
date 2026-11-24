package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestHumanDefaultAndExplicitJSON(t *testing.T) {
	response := `{"target":"192.0.2.1:2222","protocol":"framed","capability":"stationary-read-only","connected":true,"stale":false,"report":{"state":"Idle","machine_position":[-2,-3,-4],"work_position":[1,2,3],"tool":[3,-20.734,-1,0],"spindle":[0],"fields":{"C":"2,1,0,1"}}}`
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprintln(w, response) }))
	defer s.Close()
	for _, args := range [][]string{{"status", "--url", s.URL}, {"--json", "status", "--url", s.URL}, {"status", "--url", s.URL, "--json"}} {
		var out, stderr bytes.Buffer
		a := &cli{Out: &out, Err: &stderr}
		if err := a.run(args); err != nil {
			t.Fatal(err)
		}
		if a.JSON {
			var result map[string]any
			if err := json.Unmarshal(out.Bytes(), &result); err != nil || result["target"] != "192.0.2.1:2222" {
				t.Fatal(out.String(), err)
			}
		} else if !strings.Contains(out.String(), "CNCdeck · Idle") || !strings.Contains(out.String(), "-20.734") || strings.Contains(out.String(), `"machine_position"`) {
			t.Fatal(out.String())
		}
	}
}

func TestHumanUnknownsErrorsAndHelp(t *testing.T) {
	for _, args := range [][]string{nil, {"--help"}, {"inputs", "--help"}, {"status", "--help"}} {
		var out, errout bytes.Buffer
		a := &cli{Out: &out, Err: &errout}
		if e := a.run(args); e != nil || out.Len()+errout.Len() == 0 {
			t.Fatal(args, e)
		}
	}
	var out, stderr bytes.Buffer
	a := &cli{Out: &out, Err: &stderr}
	if e := a.printBytes("status", []byte(`{"connected":false,"report":null}`)); e != nil {
		t.Fatal(e)
	}
	if !strings.Contains(out.String(), "Disconnected") || strings.Contains(out.String(), "RPM             0") {
		t.Fatal(out.String())
	}
	if e := a.printBytes("identity", []byte(`{} {}`)); e == nil {
		t.Fatal("trailing response accepted")
	}
	if strings.Contains(safeText("untrusted\x1b[2J\tvalue\nnext"), "\x1b") {
		t.Fatal("terminal control sequence")
	}
	err := apiError(403, []byte(`{"error":"physical motion is disabled","result":null}`))
	if err.Error() != "physical motion is disabled (HTTP 403)" {
		t.Fatal(err)
	}
}

func TestOutputFlagsAndExportedProfile(t *testing.T) {
	var received string
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		received = r.URL.RequestURI()
		fmt.Fprint(w, `{"target":"example:2222","protocol":"framed","model":"CA1","firmware":"2.2.0c"}`)
	}))
	defer s.Close()
	var out, stderr bytes.Buffer
	a := &cli{Out: &out, Err: &stderr}
	file := filepath.Join(t.TempDir(), "profile.json")
	if e := a.run([]string{"profile", "save", "backup-id", "--url", s.URL, "--out", file}); e != nil {
		t.Fatal(e)
	}
	b, e := os.ReadFile(file)
	if e != nil || !json.Valid(b) || !strings.Contains(out.String(), "Saved JSON profile") || received != "/profile" {
		t.Fatal(string(b), out.String(), e)
	}
	args := []string{"inputs", "show", "--", "--json"}
	out.Reset()
	a = &cli{Out: &out, Err: &stderr}
	f := a.flags("test")
	if e := parseFlags(f, args[2:]); e != nil || a.JSON || f.Arg(0) != "--json" {
		t.Fatal(f.Args(), e)
	}
}

func TestEventOutputFormats(t *testing.T) {
	stream := `data: {"id":1,"at":"now","kind":"wire_rx","data":{"data":"sensitive-bytes"}}

data: {"id":2,"at":"now","kind":"status","data":{"report":{"state":"Idle","machine_position":[1,2,3]}}}

data: {"id":3,"at":"later","kind":"status","data":{"report":{"state":"Idle","machine_position":[1,2,3]}}}

`
	var out bytes.Buffer
	a := &cli{Out: &out}
	if e := a.streamEvents(strings.NewReader(stream)); e != nil {
		t.Fatal(e)
	}
	if strings.Count(out.String(), "Idle") != 1 || strings.Contains(out.String(), "sensitive") {
		t.Fatal(out.String())
	}
	out.Reset()
	a.JSON = true
	if e := a.streamEvents(strings.NewReader(stream)); e != nil {
		t.Fatal(e)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 3 {
		t.Fatal(out.String())
	}
	for _, line := range lines {
		if !json.Valid([]byte(line)) {
			t.Fatal(line)
		}
	}
}
