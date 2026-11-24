package gcode

import (
	"errors"
	"fmt"
	"math"
	"strings"
)

// SingleToolProgram retains the cutting program and replaces a standalone
// M6 Tn with a tool declaration. CNCdeck loads and measures the cutter
// before playback, so the player must not run a second tool-change cycle.
func SingleToolProgram(data []byte) ([]byte, error) {
	lines := strings.Split(string(data), "\n")
	ended := false
	for i, line := range lines {
		ws, err := words(line)
		if err != nil {
			return nil, fmt.Errorf("line %d: %w", i+1, err)
		}
		if ended && len(ws) != 0 {
			return nil, fmt.Errorf("line %d: commands after program end", i+1)
		}
		change, tool, other := 0, 0, false
		mCodes := 0
		for _, w := range ws {
			if w.letter == 'M' {
				mCodes++
			}
			switch {
			case w.letter == 'M' && (w.value == 2 || w.value == 30):
				ended = true
				other = true
			case w.letter == 'M' && w.value == 6:
				change++
			case w.letter == 'T' && w.value >= 1 && w.value <= 99 && math.Trunc(w.value) == w.value && tool == 0:
				tool = int(w.value)
			case w.letter == 'N':
			default:
				other = true
			}
		}
		if mCodes > 1 {
			return nil, fmt.Errorf("line %d: use one M code per line", i+1)
		}
		if change == 0 {
			continue
		}
		if change != 1 || tool == 0 || other {
			return nil, errors.New("put each tool change on its own M6 Tn line, with one cutter for the whole program")
		}
		lines[i] = fmt.Sprintf("T%d", tool)
	}
	return []byte(strings.Join(lines, "\n")), nil
}
