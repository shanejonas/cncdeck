package simulator

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"cncdeck/protocol"
)

func boolInt(v bool) int {
	if v {
		return 1
	}
	return 0
}

func (p *peer) diagnostic() {
	f := p.s.fault()
	p.s.mu.Lock()
	p.s.advanceSpindleIdleLocked(time.Now())
	rpm, ext := p.s.spindleRPM, p.s.extOn
	spindleOn := rpm > 0
	if p.s.useSpindlePhysicsLocked() {
		spindleOn = p.s.spindle.driven || p.s.spindle.trueRPM > 0
	}
	p.s.mu.Unlock()
	_ = p.send(protocol.Diagnostic, []byte(fmt.Sprintf("{S:%d,10000|L:0,0|G:1,0,0,%d,0|E:0,0,0,0,0,%d|P:%d,%d|I:%d}\n", boolInt(spindleOn), boolInt(ext), boolInt(!f.OpenCover), boolInt(f.ProbeInput), boolInt(f.CalibrationInput), boolInt(f.EmergencyStop))))
}

// This models acceptance, pipelined G53 G1 lookahead, deferred completion and interruption, not physics.
func (p *peer) move(command string) {
	p.s.mu.Lock()
	p.s.advanceSpindleIdleLocked(time.Now())
	home := command == "$H"
	chained := !home && !p.s.playing && p.s.state == "Run" && strings.HasPrefix(command, "G53 G1 ")
	spindleRunning := p.s.spindleRPM != 0
	if p.s.useSpindlePhysicsLocked() {
		spindleRunning = p.s.spindle.driven || p.s.spindle.trueRPM > 0
	}
	if (p.s.state != "Idle" && !chained) || spindleRunning {
		p.s.mu.Unlock()
		p.text("ERROR: motion refused\n")
		return
	}
	if !home && !p.s.homed {
		p.s.mu.Unlock()
		p.text("ERROR: home required\n")
		return
	}
	pos := p.s.position
	if chained {
		pos = p.plannedPos
	}
	offset := p.s.wcsOffsets[p.s.activeWCS]
	tlo := 0.0
	if p.s.faults.ToolOffset != nil {
		tlo = *p.s.faults.ToolOffset
	}
	if home {
		pos = [3]float64{0, 0, 0}
	} else {
		machineCoords := strings.HasPrefix(command, "G53 ")
		for _, word := range strings.Fields(command)[1:] {
			if len(word) < 2 {
				continue
			}
			axis := strings.IndexByte("XYZ", word[0])
			if axis < 0 {
				continue
			}
			value, err := strconv.ParseFloat(word[1:], 64)
			if err != nil {
				p.s.mu.Unlock()
				p.text("ERROR: invalid move\n")
				return
			}
			if machineCoords {
				pos[axis] = value
			} else if p.absolute {
				pos[axis] = offset[axis] + value
				if axis == 2 {
					pos[axis] += tlo
				}
			} else {
				pos[axis] += value
			}
		}
	}
	if !chained {
		p.s.jobEpoch++
	}
	epoch := p.s.jobEpoch
	p.s.state = "Run"
	if home {
		p.s.state = "Home"
	}
	p.plannedPos = pos
	prevDone := p.motionDone
	done := make(chan struct{})
	p.motionDone = done
	p.s.mu.Unlock()
	p.text("ok\n")
	p.status()
	p.tasks.Add(1)
	go func() {
		defer p.tasks.Done()
		defer close(done)
		if chained && prevDone != nil {
			select {
			case <-prevDone:
			case <-p.ctx.Done():
				return
			}
		}
		select {
		case <-p.ctx.Done():
			return
		case <-time.After(max(20*time.Millisecond, p.s.fault().MotionDelay)):
		}
		p.s.mu.Lock()
		if epoch != p.s.jobEpoch {
			p.s.mu.Unlock()
			return
		}
		p.s.position = pos
		p.s.homed = true
		if p.motionDone == done {
			p.s.state = "Idle"
		}
		p.s.mu.Unlock()
		p.status()
	}()
}

func (p *peer) barrier() {
	p.s.mu.Lock()
	done := p.motionDone
	p.s.mu.Unlock()
	p.tasks.Add(1)
	go func() {
		defer p.tasks.Done()
		if done != nil {
			select {
			case <-done:
			case <-p.ctx.Done():
				return
			}
		}
		p.s.mu.Lock()
		alarm := p.s.state == "Alarm"
		drop := p.s.faults.DropNextBarrierReply
		p.s.faults.DropNextBarrierReply = false
		p.s.mu.Unlock()
		if drop {
			p.c.Close()
			return
		}
		if alarm {
			p.text("ERROR: halted\n")
		} else {
			p.text("ok\n")
		}
	}()
}
