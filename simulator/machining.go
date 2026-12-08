package simulator

import (
	"fmt"
	"strings"
	"time"
)

// StockFixture defines ball-center trigger coordinates for test stock.
type StockFixture struct {
	Min, Max [2]float64
	Top      float64
}

func (p *peer) stockProbe(cmd string, stock StockFixture) {
	var code string
	var axis byte
	var travel float64
	if _, err := fmt.Sscanf(cmd, "%s %c%f", &code, &axis, &travel); err != nil {
		return
	}
	i := strings.IndexByte("XYZ", axis)
	if i < 0 {
		return
	}
	p.s.mu.Lock()
	start := p.s.position
	end := start
	end[i] += travel
	inside := func(axis int) bool {
		return start[axis] > stock.Min[axis] && start[axis] < stock.Max[axis]
	}
	at, hit := stock.Top, inside(0) && inside(1)
	if i != 2 {
		at, hit = stock.Min[i], inside(1-i) && start[2] < stock.Top
		if travel < 0 {
			at = stock.Max[i]
		}
	}
	hit = hit && (at-start[i])/travel >= 0 && (at-start[i])/travel <= 1
	if hit {
		end[i] = at
	}
	p.s.position = end
	p.s.mu.Unlock()
	p.text(fmt.Sprintf("[PRB:%.3f,%.3f,%.3f:%d]\n", end[0], end[1], end[2], boolInt(hit)))
}

func (p *peer) toolLength(cmd string) {
	p.s.mu.Lock()
	tool := -1
	if cmd == "M490.2" && p.s.state == "Tool" && p.s.faults.TargetTool != nil {
		tool = *p.s.faults.TargetTool
	}
	if cmd == "M491" && p.s.state == "Idle" && p.s.faults.ToolNumber != nil {
		tool = *p.s.faults.ToolNumber
	}
	if tool < 0 {
		p.s.mu.Unlock()
		p.text("error: no tool selected\n")
		return
	}
	midJob := cmd == "M490.2" && p.s.playing
	if !midJob {
		p.s.jobEpoch++
	}
	epoch := p.s.jobEpoch
	p.s.measuringTool = true
	p.s.state = "Run"
	p.s.mu.Unlock()
	p.text("ok\n")
	p.status()
	p.tasks.Add(1)
	go func() {
		defer p.tasks.Done()
		select {
		case <-p.ctx.Done():
			return
		case <-time.After(500 * time.Millisecond):
		}
		p.s.mu.Lock()
		if p.s.jobEpoch != epoch {
			p.s.measuringTool = false
			p.s.mu.Unlock()
			return
		}
		tlo, target := 34.230, -1
		p.s.faults.ToolNumber = &tool
		p.s.faults.ToolOffset = &tlo
		p.s.faults.TargetTool = &target
		p.s.measuringTool = false
		if midJob && p.s.playing {
			p.s.state = "Run"
		} else {
			p.s.state = "Idle"
		}
		p.s.mu.Unlock()
		p.status()
	}()
}
