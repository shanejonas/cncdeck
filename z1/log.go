package z1

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"strconv"
	"strings"
	"time"
)

// MaxLogBytes limits how much log data ReadLog accepts, including GUI warnings.
const MaxLogBytes = 128 << 20

// LogReport deliberately omits names, timestamps, serials and raw messages.
type LogReport struct {
	Machine string   `json:"machine"`
	Plays   []Play   `json:"plays"`
	Notes   []string `json:"notes"`
}

// Play describes messages after Studio asks the controller to play a file.
// Times are measured on Studio's local clock. Missing markers stay absent.
type Play struct {
	ProgramBytes      int64    `json:"program_bytes,omitempty"`
	ToolConfirmations int      `json:"tool_confirmations"`
	ProbeSeconds      *float64 `json:"first_probe_seconds,omitempty"`
	ClearanceSeconds  *float64 `json:"first_clearance_seconds,omitempty"`
}

type logReader struct {
	identified bool
	start      time.Time
	last       time.Time
	plays      []Play
}

// ReadLog streams a local Studio debug log. The file can contain private device
// information. Never copy a line from it into the report or a parse error.
func ReadLog(r io.Reader) (LogReport, error) {
	limit := &io.LimitedReader{R: r, N: MaxLogBytes + 1}
	lines := bufio.NewScanner(limit)
	var log logReader
	for lines.Scan() {
		prefix, text, found := bytes.Cut(lines.Bytes(), []byte(`"[INFO]`))
		if !found {
			continue
		}
		if err := log.read(string(prefix), string(text)); err != nil {
			return LogReport{}, err
		}
	}
	if limit.N == 0 {
		return LogReport{}, errors.New("Studio log exceeds 128 MiB")
	}
	if lines.Err() != nil {
		return LogReport{}, errors.New("cannot read Studio log or a line exceeds 64 KiB")
	}
	if len(log.plays) == 0 {
		return LogReport{}, errors.New("expected a Studio log with a Z1 model message followed by a file play request")
	}
	return LogReport{
		Machine: "Z1", Plays: log.plays,
		Notes: []string{
			"Elapsed times start at Play and include waits. A missing marker gives no time.",
			"The first clearance message does not prove the program finished. Check the file and cycle separately.",
		},
	}, nil
}

// Studio prefixes each message with the local date, then logs the time to
// milliseconds inside the message. Keep the date so midnight is unambiguous.
func logTime(prefix, clock string) (time.Time, error) {
	_, date, _ := strings.Cut(prefix, "| ")
	date, _, _ = strings.Cut(date, " ")
	return time.Parse("2006-01-02 15:04:05.000", date+" "+clock)
}

func (l *logReader) identify(z1 bool) {
	l.identified = z1
	l.start = time.Time{}
}

func (l *logReader) read(prefix, text string) error {
	text, closed := strings.CutSuffix(text, `"`)
	clock, msg, ok := strings.Cut(text, " - ")
	if !closed || !ok {
		return nil
	}
	msg = strings.TrimSuffix(strings.TrimSuffix(msg, `\n`), `\r`)
	msg = strings.TrimSpace(msg)
	if model, ok := strings.CutPrefix(msg, "Normal info: model = "); ok {
		id, _, _ := strings.Cut(model, ",")
		l.identify(id == "Z1")
		return nil
	}
	if !l.identified {
		return nil
	}
	file, play := strings.CutPrefix(msg, "Playing file: ")
	if !play && strings.Contains(strings.ToLower(msg), "disconnected") {
		l.identify(false)
		return nil
	}
	if !play && l.start.IsZero() {
		return nil
	}
	at, err := logTime(prefix, clock)
	if err != nil || at.Before(l.last) {
		return errors.New("invalid or reversed Studio clock during playback")
	}
	l.last = at
	if play {
		return l.begin(at, file)
	}
	return l.record(msg, at.Sub(l.start).Seconds())
}

func (l *logReader) begin(at time.Time, file string) error {
	if strings.TrimSpace(file) == "" || len(l.plays) >= 1000 {
		return errors.New("expected a named program and at most 1000 play requests")
	}
	l.start = at
	l.plays = append(l.plays, Play{})
	return nil
}

func (l *logReader) record(msg string, seconds float64) error {
	p := &l.plays[len(l.plays)-1]
	if msg == "Tool change confirmed by user." {
		p.ToolConfirmations++
		return nil
	}
	body, ok := strings.CutPrefix(msg, "Normal info:")
	if !ok {
		return nil
	}
	msg = strings.TrimSpace(body)
	switch {
	case strings.HasPrefix(msg, "File size "):
		return p.recordSize(strings.TrimPrefix(msg, "File size "))
	case msg == "Probe completed." && p.ProbeSeconds == nil:
		p.ProbeSeconds = &seconds
	case msg == "G28 means goto clearance position on CARVERA":
		// This is the literal firmware message observed after a Z1 model
		// response. It does not identify the controller or prove completion.
		p.ClearanceSeconds = &seconds
		l.start = time.Time{}
	case strings.HasPrefix(msg, "ALARM:"), strings.HasPrefix(msg, "error:"):
		l.start = time.Time{}
	}
	return nil
}

func (p *Play) recordSize(field string) error {
	size, err := strconv.ParseInt(field, 10, 64)
	if err != nil || size <= 0 || (p.ProgramBytes != 0 && p.ProgramBytes != size) {
		return errors.New("invalid or conflicting program size in Studio log")
	}
	p.ProgramBytes = size
	return nil
}
