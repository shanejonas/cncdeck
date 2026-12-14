package gcode

import (
	"errors"
	"fmt"
	"math"
	"strings"
)

// ProgramToolPlan describes the ordered tool sequence and remaining M6
// manual tool-change pauses in a prepared multi-tool program.
type ProgramToolPlan struct {
	Tools       []int `json:"tools"`
	ToolChanges int   `json:"tool_changes"`
	InitialTool int   `json:"initial_tool,omitempty"`
}

// PrepareMultiToolProgram validates a single- or multi-tool program for
// Carvera Air execution and returns the prepared bytes along with its tool
// plan. Every M6 must appear on its own M6 Tn / Tn M6 line (tool 1–99),
// spindle M5 must appear before every M6 after an M3/M4 start and after the
// last spindle start, and no words may follow M2/M30. Any standalone M6 Tn
// whose tool already matches the active tool (either the initially loaded tool
// when loadedTool == tool, or a consecutive section repeating the same tool)
// is rewritten to Tn and not counted as an extra physical tool change; all
// tool changes to a different tool remain intact as M6 Tn for firmware
// tool-change pauses and M490.2 tool-setter probing.
func PrepareMultiToolProgram(data []byte, loadedTool int) ([]byte, ProgramToolPlan, error) {
	if len(data) == 0 || len(data) > MaxBytes {
		return nil, ProgramToolPlan{}, errors.New("program must contain 1–33554432 bytes")
	}
	if loadedTool < 0 || loadedTool > 99 {
		return nil, ProgramToolPlan{}, errors.New("loaded tool must be 0 or 1–99")
	}

	lines := strings.Split(string(data), "\n")
	plan := ProgramToolPlan{Tools: []int{}}
	activeTool := loadedTool
	ended := false
	spindleRunning := false
	spindleStartLine := 0

	for i, line := range lines {
		lineNum := i + 1
		ws, err := words(line)
		if err != nil {
			return nil, ProgramToolPlan{}, fmt.Errorf("line %d: %w", lineNum, err)
		}
		if ended && len(ws) != 0 {
			return nil, ProgramToolPlan{}, fmt.Errorf("line %d: commands after program end", lineNum)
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
			case w.letter == 'M' && (w.value == 3 || w.value == 4):
				spindleRunning = true
				spindleStartLine = lineNum
				other = true
			case w.letter == 'M' && w.value == 5:
				spindleRunning = false
				other = true
			case w.letter == 'M' && (w.value == 801 || w.value == 802 || w.value == 851 || w.value == 852):
				// EXT output (M851/M852) and internal vacuum (M801/M802) are valid
				// alongside cutting code, but must not share a line with M6.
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
			return nil, ProgramToolPlan{}, fmt.Errorf("line %d: use one M code per line", lineNum)
		}
		if change == 0 {
			if tool > 0 {
				if len(plan.Tools) == 0 {
					plan.InitialTool = tool
					// A standalone T<n> does not load a tool, and if the program's
					// initial tool differs from loadedTool, loadedTool must not
					// collapse a later M6 for a different tool.
					if activeTool > 0 && activeTool != tool {
						activeTool = 0
					}
				}
				if len(plan.Tools) == 0 || plan.Tools[len(plan.Tools)-1] != tool {
					plan.Tools = append(plan.Tools, tool)
				}
			}
			continue
		}
		if change != 1 || tool == 0 || other {
			return nil, ProgramToolPlan{}, fmt.Errorf("line %d: put each tool change on its own M6 Tn line with tool 1–99", lineNum)
		}
		if spindleRunning {
			return nil, ProgramToolPlan{}, fmt.Errorf("line %d: stop spindle with M5 before M6 tool change (spindle started on line %d)", lineNum, spindleStartLine)
		}

		if len(plan.Tools) == 0 {
			plan.InitialTool = tool
		}
		if len(plan.Tools) == 0 || plan.Tools[len(plan.Tools)-1] != tool {
			plan.Tools = append(plan.Tools, tool)
		}
		if activeTool > 0 && tool == activeTool {
			lines[i] = fmt.Sprintf("T%d", tool)
		} else {
			activeTool = tool
			plan.ToolChanges++
		}
	}

	if spindleRunning {
		return nil, ProgramToolPlan{}, fmt.Errorf("spindle started on line %d is not stopped with M5 before program end", spindleStartLine)
	}

	return []byte(strings.Join(lines, "\n")), plan, nil
}
