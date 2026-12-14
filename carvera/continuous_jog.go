package carvera

import (
	"context"
	"errors"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"cncdeck/protocol"
)

const (
	MaxContinuousXYFeedMMMin = 1800.0
	MaxContinuousZFeedMMMin  = 600.0

	continuousJogMinStartXY = 120.0
	continuousJogMinStartZ  = 60.0

	continuousJogAccelXYPerSec = 3600.0
	continuousJogDecelXYPerSec = 7200.0
	continuousJogAccelZPerSec  = 1500.0
	continuousJogDecelZPerSec  = 3000.0

	continuousJogMaxLookahead = 120 * time.Millisecond

	// Carvera Air config.txt sets soft_endstop.*_min (-302/-212/-121) without
	// soft_endstop.*_max; physical home switches sit at 0.0 (tripping near -1.5 mm)
	// and $H pulls off to -2.0 mm. Keep jogs inside [-min+1, -2] when maximum is unset.
	implicitHomeRetractMaxMM = -2.0
	implicitMinSoftBufferMM  = 1.0
)

var (
	continuousJogTick       = 50 * time.Millisecond
	continuousJogWatchdog   = 450 * time.Millisecond
	continuousJogCmdTimeout = 5 * time.Second
	continuousJogStopGrace  = 500 * time.Millisecond
	continuousJogSyntax     = regexp.MustCompile(`^G53 G1(?: X-?[0-9]{1,3}\.[0-9]{4})?(?: Y-?[0-9]{1,3}\.[0-9]{4})?(?: Z-?[0-9]{1,3}\.[0-9]{4})? F[0-9]{1,4}\.[0-9]{4}$`)
)

func validContinuousJogCommand(cmd string) bool {
	if !continuousJogSyntax.MatchString(cmd) {
		return false
	}
	return strings.Contains(cmd, " X") || strings.Contains(cmd, " Y") || strings.Contains(cmd, " Z")
}

// ContinuousJogRequest updates or starts a streaming continuous jog session.
// Velocities are in mm/min along machine X, Y, Z. Sending all zeros stops the
// active continuous jog cleanly.
type ContinuousJogRequest struct {
	Confirmed bool    `json:"confirmed"`
	VX        float64 `json:"vx_mm_min"`
	VY        float64 `json:"vy_mm_min"`
	VZ        float64 `json:"vz_mm_min"`
}

// ContinuousJogStatus reports the current state of the continuous jog stream.
type ContinuousJogStatus struct {
	Active      bool       `json:"active"`
	SessionID   string     `json:"session_id,omitempty"`
	Commanded   [3]float64 `json:"commanded_mm_min"`
	Applied     [3]float64 `json:"applied_mm_min"`
	FeedMMMin   float64    `json:"feed_mm_min"`
	TargetPos   [3]float64 `json:"target_position_mm"`
	ClampedAxes []string   `json:"clamped_axes,omitempty"`
	Segments    int        `json:"segments_sent"`
	StopReason  string     `json:"stop_reason,omitempty"`
}

type continuousJogSession struct {
	id        string
	limits    [3][2]float64
	rawLimits [3][2]float64
	maxFeed   [3]float64

	mu          sync.Mutex
	active      bool
	stopping    bool
	cmdVel      [3]float64
	appliedVel  [3]float64
	feedMMMin   float64
	targetPos   [3]float64
	clampedAxes []string
	segments    int
	lastBeat    time.Time
	stopReason  string

	stopOnce sync.Once
	stopCh   chan struct{}
	done     chan struct{}
}

func (s *continuousJogSession) requestStop(reason string) {
	s.mu.Lock()
	s.stopping = true
	if s.stopReason == "" && reason != "" {
		s.stopReason = reason
	}
	s.cmdVel = [3]float64{}
	s.mu.Unlock()
	s.stopOnce.Do(func() { close(s.stopCh) })
}

func (s *continuousJogSession) snapshot() ContinuousJogStatus {
	s.mu.Lock()
	defer s.mu.Unlock()
	var clamped []string
	if len(s.clampedAxes) > 0 {
		clamped = append([]string(nil), s.clampedAxes...)
	}
	return ContinuousJogStatus{
		Active:      s.active,
		SessionID:   s.id,
		Commanded:   s.cmdVel,
		Applied:     s.appliedVel,
		FeedMMMin:   s.feedMMMin,
		TargetPos:   s.targetPos,
		ClampedAxes: clamped,
		Segments:    s.segments,
		StopReason:  s.stopReason,
	}
}

func clampContinuousVelocity(vx, vy, vz float64, maxFeed [3]float64) [3]float64 {
	raw := [3]float64{vx, vy, vz}
	for i := range 3 {
		if math.Abs(raw[i]) < 0.5 {
			raw[i] = 0
			continue
		}
		if raw[i] > maxFeed[i] {
			raw[i] = maxFeed[i]
		} else if raw[i] < -maxFeed[i] {
			raw[i] = -maxFeed[i]
		}
	}
	// Preserve diagonal XY ratio if vector magnitude exceeds the XY feed limit.
	xyMag := math.Hypot(raw[0], raw[1])
	xyCap := math.Min(maxFeed[0], maxFeed[1])
	if xyMag > xyCap && xyMag > 0 {
		scale := xyCap / xyMag
		raw[0] *= scale
		raw[1] *= scale
	}
	return raw
}

func slewAxisVelocity(current, target, dtSec, accelPerSec, decelPerSec, minStart float64) float64 {
	if target == 0 {
		step := decelPerSec * dtSec
		if math.Abs(current) <= step {
			return 0
		}
		if current > 0 {
			return current - step
		}
		return current + step
	}
	// If starting from rest, jump immediately to minStart (capped by |target|) so
	// entering continuous mode responds without sluggishness.
	if current == 0 {
		start := math.Min(math.Abs(target), minStart)
		if target < 0 {
			return -start
		}
		return start
	}
	// Reversing direction uses deceleration rate first.
	reversing := (current > 0 && target < 0) || (current < 0 && target > 0)
	rate := accelPerSec
	if reversing || math.Abs(target) < math.Abs(current) {
		rate = decelPerSec
	}
	maxDelta := rate * dtSec
	diff := target - current
	if math.Abs(diff) <= maxDelta {
		return target
	}
	if diff > 0 {
		return current + maxDelta
	}
	return current - maxDelta
}

func jogAxisRange(name string, travel AxisLimits) (safeMin, safeMax, rawMin, rawMax float64, err error) {
	if travel.Minimum == nil || !finite(*travel.Minimum) {
		return 0, 0, 0, 0, fmt.Errorf("machine profile is missing %s minimum travel limit", name)
	}
	rawMin = *travel.Minimum
	if travel.Maximum != nil {
		rawMax = *travel.Maximum
		if !finite(rawMax) || rawMin >= rawMax {
			return 0, 0, 0, 0, fmt.Errorf("machine profile has invalid %s travel limits", name)
		}
		return rawMin, rawMax, rawMin, rawMax, nil
	}
	// Negative-quadrant Carvera profile with no explicit soft_endstop.*_max:
	// stay clear of the physical home switches (tripping around -1.5 mm) and
	// leave a 1 mm cushion inside soft_endstop.*_min.
	rawMax = 0.0
	if rawMin >= rawMax {
		return 0, 0, 0, 0, fmt.Errorf("machine profile has invalid %s travel limits", name)
	}
	safeMax = rawMax
	if rawMin < implicitHomeRetractMaxMM-implicitMinSoftBufferMM {
		safeMax = implicitHomeRetractMaxMM
		safeMin = rawMin + implicitMinSoftBufferMM
	} else {
		safeMin = rawMin
	}
	return safeMin, safeMax, rawMin, rawMax, nil
}

func continuousJogAxisLimits(profile MachineProfile) (safe [3][2]float64, raw [3][2]float64, maxFeed [3]float64, err error) {
	maxFeed = [3]float64{MaxContinuousXYFeedMMMin, MaxContinuousXYFeedMMMin, MaxContinuousZFeedMMMin}
	names := [3]string{"X", "Y", "Z"}
	for i, name := range names {
		travel := profile.Axes[name]
		sMin, sMax, rMin, rMax, e := jogAxisRange(name, travel)
		if e != nil {
			return safe, raw, maxFeed, e
		}
		safe[i] = [2]float64{sMin, sMax}
		raw[i] = [2]float64{rMin, rMax}
		if travel.MaxFeed != nil && finite(*travel.MaxFeed) && *travel.MaxFeed > 0 {
			maxFeed[i] = math.Min(maxFeed[i], *travel.MaxFeed)
		}
	}
	return safe, raw, maxFeed, nil
}

// ContinuousJog starts or updates a streaming continuous jog session.
// Callers must refresh at least every 300 ms while holding the deadman; if
// heartbeats stop, the daemon stops motion and waits for the planner to finish.
func (c *Controller) ContinuousJog(ctx context.Context, q ContinuousJogRequest) (ContinuousJogStatus, error) {
	if c.cfg.Capability != Machining && c.cfg.Capability != Simulation {
		return ContinuousJogStatus{}, ErrForbidden
	}
	if !q.Confirmed {
		return ContinuousJogStatus{}, errors.New("confirm the machine action")
	}
	if !finite(q.VX) || !finite(q.VY) || !finite(q.VZ) {
		return ContinuousJogStatus{}, errors.New("velocity values must be finite numbers")
	}

	// Fast path: update or stop an already active session without re-running preflight.
	for {
		c.mu.Lock()
		existing := c.contJog
		c.mu.Unlock()
		if existing == nil {
			break
		}
		existing.mu.Lock()
		stopping := existing.stopping
		if !stopping {
			if math.Abs(q.VX) < 0.5 && math.Abs(q.VY) < 0.5 && math.Abs(q.VZ) < 0.5 {
				existing.mu.Unlock()
				return c.StopContinuousJog(ctx), nil
			}
			existing.cmdVel = clampContinuousVelocity(q.VX, q.VY, q.VZ, existing.maxFeed)
			existing.lastBeat = time.Now()
			existing.mu.Unlock()
			return existing.snapshot(), nil
		}
		existing.mu.Unlock()
		// An earlier session is finishing M400 teardown; wait briefly so rapid
		// release-and-reengage transitions do not bounce ErrBusy.
		select {
		case <-existing.done:
		case <-ctx.Done():
			return ContinuousJogStatus{}, ctx.Err()
		}
	}

	if math.Abs(q.VX) < 0.5 && math.Abs(q.VY) < 0.5 && math.Abs(q.VZ) < 0.5 {
		return ContinuousJogStatus{Active: false, StopReason: "idle"}, nil
	}

	if err := c.acquire(); err != nil {
		return ContinuousJogStatus{}, err
	}
	owned := true
	defer func() {
		if owned {
			c.release()
		}
	}()

	r, err := c.readiness(ctx)
	if err != nil {
		return ContinuousJogStatus{}, err
	}
	profile, err := c.profileFor(r.Identity)
	if err != nil {
		if c.cfg.Capability == Simulation {
			xMin, yMin, zMin := -302.0, -212.0, -121.0
			xMax, yMax, zMax := 0.0, 0.0, 20.0
			profile = MachineProfile{
				Axes: map[string]AxisLimits{
					"X": {Minimum: &xMin, Maximum: &xMax},
					"Y": {Minimum: &yMin, Maximum: &yMax},
					"Z": {Minimum: &zMin, Maximum: &zMax},
				},
			}
		} else {
			return ContinuousJogStatus{}, err
		}
	}
	if err = checkManualState(r, "jog"); err != nil {
		return ContinuousJogStatus{}, err
	}
	if r.Homed == nil || !*r.Homed {
		return ContinuousJogStatus{}, errors.New("home XYZ before jogging")
	}
	if err = jawModes(r.Status.Report); err != nil {
		return ContinuousJogStatus{}, err
	}
	if r.Status.Report == nil || len(r.Status.Report.Machine) < 3 {
		return ContinuousJogStatus{}, errors.New("fresh XYZ machine coordinates are required")
	}
	fields := strings.Split(r.Status.Report.Fields["C"], ",")
	if len(fields) < 3 || fields[2] != "0" {
		return ContinuousJogStatus{}, errors.New("status coordinates must be confirmed in millimeters")
	}

	limits, rawLimits, maxFeed, err := continuousJogAxisLimits(profile)
	if err != nil {
		return ContinuousJogStatus{}, err
	}
	var startPos [3]float64
	for i := range 3 {
		pos := r.Status.Report.Machine[i]
		if !finite(pos) || pos < rawLimits[i][0]-0.5 || pos > rawLimits[i][1]+0.5 {
			return ContinuousJogStatus{}, errors.New("current machine position is outside the configured travel limits")
		}
		if pos < rawLimits[i][0] {
			pos = rawLimits[i][0]
		} else if pos > rawLimits[i][1] {
			pos = rawLimits[i][1]
		}
		startPos[i] = math.Round(pos*10000) / 10000
	}

	cmdVel := clampContinuousVelocity(q.VX, q.VY, q.VZ, maxFeed)
	session := &continuousJogSession{
		id:        newID(),
		limits:    limits,
		rawLimits: rawLimits,
		maxFeed:   maxFeed,
		active:    true,
		cmdVel:    cmdVel,
		targetPos: startPos,
		lastBeat:  time.Now(),
		stopCh:    make(chan struct{}),
		done:      make(chan struct{}),
	}

	c.mu.Lock()
	c.contJog = session
	c.mu.Unlock()

	epoch := c.haltEpoch.Load()
	owned = false
	c.wg.Add(1)
	go func() {
		defer c.wg.Done()
		defer close(session.done)
		defer c.release()
		defer func() {
			c.mu.Lock()
			if c.contJog == session {
				c.contJog = nil
			}
			c.mu.Unlock()
		}()
		c.runContinuousJog(session, r, epoch)
	}()

	return session.snapshot(), nil
}

// StopContinuousJog cleanly stops any active continuous jog session, waiting
// for buffered motion to finish and the controller lock to be released.
func (c *Controller) StopContinuousJog(ctx context.Context) ContinuousJogStatus {
	c.mu.Lock()
	s := c.contJog
	c.mu.Unlock()
	if s == nil {
		return ContinuousJogStatus{Active: false, StopReason: "idle"}
	}
	s.requestStop("stopped")
	select {
	case <-s.done:
	case <-ctx.Done():
	}
	return s.snapshot()
}

// ContinuousJogStatus returns the live continuous jog state, if active.
func (c *Controller) ContinuousJogState() ContinuousJogStatus {
	c.mu.Lock()
	s := c.contJog
	c.mu.Unlock()
	if s == nil {
		return ContinuousJogStatus{Active: false}
	}
	return s.snapshot()
}

func withContinuousJogStepTimeout(t *transaction, stopCh <-chan struct{}, limit time.Duration, fn func(stepTx *transaction) error) error {
	if limit <= 0 {
		limit = 5 * time.Second
	}
	stepCtx, cancel := context.WithTimeout(t.ctx, limit)
	defer cancel()
	if stopCh != nil {
		grace := continuousJogStopGrace
		if grace <= 0 || grace > limit {
			grace = limit
		}
		go func() {
			select {
			case <-stopCh:
				timer := time.NewTimer(grace)
				defer timer.Stop()
				select {
				case <-timer.C:
					cancel()
				case <-stepCtx.Done():
				}
			case <-stepCtx.Done():
			}
		}()
	}
	return fn(t.withContext(stepCtx))
}

func (c *Controller) runContinuousJog(s *continuousJogSession, before Readiness, epoch uint64) {
	generation := before.Status.Generation
	tickPeriod := continuousJogTick
	if tickPeriod <= 0 {
		tickPeriod = 50 * time.Millisecond
	}
	watchdog := continuousJogWatchdog
	if watchdog <= 0 {
		watchdog = 300 * time.Millisecond
	}
	cmdTimeout := continuousJogCmdTimeout
	if cmdTimeout <= 0 {
		cmdTimeout = 5 * time.Second
	}

	defer func() {
		s.mu.Lock()
		s.active = false
		s.appliedVel = [3]float64{}
		s.feedMMMin = 0
		if s.stopReason == "" {
			s.stopReason = "stopped"
		}
		s.mu.Unlock()
	}()

	txErr := c.session.transaction(c.ctx, func(t *transaction) error {
		c.trackHalt(t)
		if t.generation != generation || t.haltEpoch != epoch {
			return ErrDisconnected
		}
		if err := withContinuousJogStepTimeout(t, s.stopCh, cmdTimeout, func(stepTx *transaction) error {
			return c.fresh(stepTx)
		}); err != nil {
			return err
		}
		nowReport := c.session.snapshot().Report
		if nowReport == nil || !slices.Equal(nowReport.Machine, before.Status.Report.Machine) {
			return errors.New("machine position changed before continuous jog started")
		}
		if err := jawModes(nowReport); err != nil {
			return err
		}

		ticker := time.NewTicker(tickPeriod)
		defer ticker.Stop()

		var plannedEnd time.Time
		tickCount := 0
		dtSec := tickPeriod.Seconds()
		axisNames := [3]string{"X", "Y", "Z"}
		accel := [3]float64{continuousJogAccelXYPerSec, continuousJogAccelXYPerSec, continuousJogAccelZPerSec}
		decel := [3]float64{continuousJogDecelXYPerSec, continuousJogDecelXYPerSec, continuousJogDecelZPerSec}
		minStart := [3]float64{continuousJogMinStartXY, continuousJogMinStartXY, continuousJogMinStartZ}

		var loopErr error
	loop:
		for {
			select {
			case <-t.stop:
				loopErr = ErrHalted
				break loop
			case <-c.ctx.Done():
				loopErr = c.ctx.Err()
				break loop
			case <-s.stopCh:
				break loop
			case now := <-ticker.C:
				tickCount++
				s.mu.Lock()
				cmdVel := s.cmdVel
				lastBeat := s.lastBeat
				stopping := s.stopping
				applied := s.appliedVel
				targetPos := s.targetPos
				s.mu.Unlock()

				if stopping {
					break loop
				}
				if now.Sub(lastBeat) > watchdog {
					s.mu.Lock()
					if s.stopReason == "" {
						s.stopReason = "watchdog"
					}
					s.stopping = true
					s.mu.Unlock()
					break loop
				}

				for i := range 3 {
					applied[i] = slewAxisVelocity(applied[i], cmdVel[i], dtSec, accel[i], decel[i], minStart[i])
				}

				var nextPos [3]float64
				var step [3]float64
				var clamped []string
				for i := range 3 {
					delta := (applied[i] / 60.0) * dtSec
					candidate := targetPos[i] + delta
					if applied[i] < 0 {
						floor := s.limits[i][0]
						if targetPos[i] <= floor {
							candidate = targetPos[i]
							applied[i] = 0
							clamped = append(clamped, axisNames[i])
						} else if candidate < floor {
							candidate = floor
							applied[i] = 0
							clamped = append(clamped, axisNames[i])
						}
					} else if applied[i] > 0 {
						ceiling := s.limits[i][1]
						if targetPos[i] >= ceiling {
							candidate = targetPos[i]
							applied[i] = 0
							clamped = append(clamped, axisNames[i])
						} else if candidate > ceiling {
							candidate = ceiling
							applied[i] = 0
							clamped = append(clamped, axisNames[i])
						}
					}
					nextPos[i] = math.Round(candidate*10000) / 10000
					step[i] = nextPos[i] - targetPos[i]
				}

				dist := math.Sqrt(step[0]*step[0] + step[1]*step[1] + step[2]*step[2])
				if dist >= 0.001 && plannedEnd.Sub(now) <= continuousJogMaxLookahead {
					feed := (dist / dtSec) * 60.0
					maxVec := math.Max(s.maxFeed[0], math.Max(s.maxFeed[1], s.maxFeed[2]))
					if feed < 1.0 {
						feed = 1.0
					} else if feed > maxVec {
						feed = maxVec
					}
					var b strings.Builder
					b.WriteString("G53 G1")
					for i := range 3 {
						if math.Abs(step[i]) >= 0.0001 {
							fmt.Fprintf(&b, " %s%.4f", axisNames[i], nextPos[i])
						}
					}
					fmt.Fprintf(&b, " F%.4f", feed)
					cmd := b.String()
					if err := withContinuousJogStepTimeout(t, s.stopCh, cmdTimeout, func(stepTx *transaction) error {
						return c.ack(stepTx, continuousJogCommand, cmd)
					}); err != nil {
						loopErr = err
						break loop
					}
					segDur := time.Duration((dist / (feed / 60.0)) * float64(time.Second))
					if plannedEnd.Before(now) {
						plannedEnd = now.Add(segDur)
					} else {
						plannedEnd = plannedEnd.Add(segDur)
					}
					s.mu.Lock()
					s.targetPos = nextPos
					s.appliedVel = applied
					s.feedMMMin = math.Round(feed*10) / 10
					s.clampedAxes = clamped
					s.segments++
					s.mu.Unlock()
				} else {
					s.mu.Lock()
					s.appliedVel = applied
					s.feedMMMin = math.Round(math.Sqrt(applied[0]*applied[0]+applied[1]*applied[1]+applied[2]*applied[2])*10) / 10
					s.clampedAxes = clamped
					s.mu.Unlock()
				}

				// Poll status every 3rd tick (~150 ms) so live DRO coordinates stream smoothly
				// and any firmware alarm or spindle anomaly aborts continuous jog immediately.
				if tickCount%3 == 0 {
					if err := withContinuousJogStepTimeout(t, s.stopCh, cmdTimeout, func(stepTx *transaction) error {
						return c.pollContinuousJogStatus(stepTx)
					}); err != nil {
						loopErr = err
						break loop
					}
				}
			}
		}

		if loopErr != nil {
			return loopErr
		}

		s.mu.Lock()
		sent := s.segments
		s.mu.Unlock()
		if sent > 0 && c.haltEpoch.Load() == epoch && c.ctx.Err() == nil {
			drainTimeout := max(15*time.Second, cmdTimeout)
			if err := withContinuousJogStepTimeout(t, nil, drainTimeout, func(stepTx *transaction) error {
				stepTx.pollWhileWaiting = func() error { return c.dispatch(stepTx.ctx, stepTx, queryStatus, "") }
				return c.ack(stepTx, jawWait, "")
			}); err != nil {
				return err
			}
			if err := withContinuousJogStepTimeout(t, nil, cmdTimeout, func(stepTx *transaction) error {
				return c.fresh(stepTx)
			}); err != nil {
				return err
			}
		}
		return nil
	})

	if txErr != nil {
		s.mu.Lock()
		if s.stopReason == "" || s.stopReason == "stopped" {
			s.stopReason = txErr.Error()
		}
		s.mu.Unlock()
	}
}

func (c *Controller) pollContinuousJogStatus(t *transaction) error {
	if err := c.dispatch(t.ctx, t, queryStatus, ""); err != nil {
		return err
	}
	for {
		f, err := t.next()
		if err != nil {
			return err
		}
		if f.Type != protocol.Status {
			continue
		}
		r, err := protocol.ParseReport(string(f.Data))
		if err != nil {
			return err
		}
		if r.State != "Idle" && r.State != "Run" {
			return fmt.Errorf("continuous jog stopped: machine state %s", r.State)
		}
		if c.cfg.Capability != Simulation && len(r.Spindle) > 0 && r.Spindle[0] != 0 {
			return errors.New("continuous jog stopped: spindle is spinning")
		}
		return nil
	}
}
