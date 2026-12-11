package carvera

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Only these settings can leave a private configuration backup. Unknown keys
// and credentials are not returned by the API, diff, profile, or event stream.
var publicSettings = map[string]bool{}

func init() {
	for _, key := range strings.Fields(`protocol home_on_boot stop_on_cover_open soft_endstop.enable default_feed_rate default_seek_rate alpha_max_rate beta_max_rate gamma_max_rate delta_max_rate acceleration delta_acceleration zprobe.enable zprobe.probe_pin zprobe.calibrate_pin zprobe.slow_feedrate zprobe.fast_feedrate zprobe.return_feedrate zprobe.probe_height zprobe.max_z zprobe.tool_zero_is_3axis zprobe.probe_tip_diameter zprobe.three_axis_probe_tlo_correction zprobe.calibration_safety_margin spindle.default_rpm spindle.max_rpm atc.probe.fast_rate_mm_m atc.probe.slow_rate_mm_m atc.probe.retract_mm coordinate.anchor1_x coordinate.anchor1_y coordinate.anchor_width coordinate.worksize_x coordinate.worksize_y coordinate.clearance_x coordinate.clearance_y coordinate.clearance_z coordinate.probe_mcs_x coordinate.probe_mcs_y switch.extendout.enable switch.extendout.output_pin auto_ext_out`) {
		publicSettings[key] = true
	}
	for _, axis := range []string{"x", "y", "z"} {
		publicSettings["soft_endstop."+axis+"_min"] = true
		publicSettings["soft_endstop."+axis+"_max"] = true
	}
}

func configurationCommand(op intent, name, wire string) (string, error) {
	if op == listConfiguration && (name == "/sd" || name == "/sd/.lz" || name == "/sd/gcodes/.lz") {
		if wire == "legacy" {
			return "ls -s -e " + name, nil
		}
		return "ls -s " + name, nil
	}
	if op == readConfiguration {
		for _, n := range firmwareBackupNames {
			if name == "/sd/"+n {
				return "download " + name, nil
			}
		}
	}
	return "", errors.New("configuration access permits only the fixed backup paths")
}

type Configuration struct {
	ID         string            `json:"id"`
	Identity   map[string]string `json:"identity"`
	Protocol   string            `json:"protocol"`
	Directory  string            `json:"directory"`
	CapturedAt time.Time         `json:"captured_at"`
	SHA256     string            `json:"sha256"`
	Settings   map[string]string `json:"settings"`
	Files      []firmwareBackup  `json:"files"`
	Notes      []string          `json:"notes"`
}

func configSettings(b []byte) (map[string]string, error) {
	if len(b) > 1024*1024 {
		return nil, errors.New("configuration exceeds 1 MiB")
	}
	settings := map[string]string{}
	for _, line := range strings.Split(string(b), "\n") {
		line, _, _ = strings.Cut(line, "#")
		fields := strings.Fields(line)
		if len(fields) == 0 || !publicSettings[fields[0]] {
			continue
		}
		if len(fields) != 2 || len(fields[1]) > 128 {
			return nil, fmt.Errorf("invalid value for public setting %s", fields[0])
		}
		if _, exists := settings[fields[0]]; exists {
			return nil, fmt.Errorf("duplicate setting %s; effective value is uncertain", fields[0])
		}
		settings[fields[0]] = fields[1]
	}
	return settings, nil
}

func (c *Controller) BackupConfiguration(ctx context.Context) (Configuration, error) {
	if err := c.acquire(); err != nil {
		return Configuration{}, err
	}
	defer c.release()
	identity, err := c.Identity(ctx)
	if err != nil {
		return Configuration{}, err
	}
	generation := c.session.snapshot().Generation
	if !communityProfile(identity["version"]) || !strings.HasPrefix(identity["model"], "CA1,") {
		return Configuration{}, errors.New("configuration inspection supports CA1 community 2.2.0c")
	}
	if _, err := c.firmwarePreflight(ctx, identity, generation); err != nil {
		return Configuration{}, err
	}
	var root, compressed []FileEntry
	for _, dir := range []string{"/sd", "/sd/.lz", "/sd/gcodes/.lz"} {
		var entries []FileEntry
		queryCtx, cancel := c.timeout(ctx)
		err = c.session.transaction(queryCtx, func(t *transaction) error { var e error; entries, e = c.listingAt(t, listConfiguration, dir); return e })
		cancel()
		if errors.Is(err, errDirectory) && dir != "/sd" {
			continue
		}
		if err != nil {
			return Configuration{}, err
		}
		if dir == "/sd" {
			root = entries
		} else {
			for _, e := range entries {
				e.Name = dir + "/" + e.Name
				compressed = append(compressed, e)
			}
		}
	}
	id := newID()
	dir, err := filepath.Abs(filepath.Join(c.cfg.ConfigurationDirectory, id))
	if err != nil {
		return Configuration{}, err
	}
	if err = c.backupConfigurationFiles(ctx, dir, root, compressed, identity, readConfiguration); err != nil {
		return Configuration{}, err
	}
	if _, err := c.firmwarePreflight(ctx, identity, generation); err != nil {
		return Configuration{}, err
	}
	meta, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
	if err != nil {
		return Configuration{}, err
	}
	var manifest struct {
		Files []firmwareBackup `json:"files"`
	}
	if err := json.Unmarshal(meta, &manifest); err != nil {
		return Configuration{}, err
	}
	r := Configuration{ID: id, Identity: identity, Protocol: c.wireProtocol(), Directory: dir, CapturedAt: time.Now().UTC(), Files: manifest.Files, Settings: map[string]string{}, Notes: []string{"Settings are explicit config.txt values, not a complete set of firmware defaults. Configuration is not written or restored."}}
	for _, f := range manifest.Files {
		if f.Local == "config.txt" || f.Local == "config.txt.lz" {
			r.SHA256 = f.SHA256
			if f.Encoding != "raw" {
				r.Notes = append(r.Notes, "Compressed configuration preserved; settings were not decoded.")
				continue
			}
			b, e := os.ReadFile(filepath.Join(dir, f.Local))
			if e != nil {
				return r, e
			}
			r.Settings, e = configSettings(b)
			if e != nil {
				return r, e
			}
		}
	}
	data, _ := json.Marshal(r)
	record := Record{ID: id, Kind: "configuration", State: "completed", Result: data}
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.persist(&record); err != nil {
		return r, err
	}
	if err := c.store.setSetting("current-configuration", r); err != nil {
		return r, err
	}
	var previous MachineProfile
	if c.store.setting("profile", &previous) == nil && previous.ConfigurationSHA256 != r.SHA256 {
		previous.InputChecks = map[string]string{}
		if err := c.store.setSetting("profile", previous); err != nil {
			return r, err
		}
	}
	return r, nil
}

func (c *Controller) Configuration(id string) (Configuration, error) {
	r, err := c.Record(id)
	if err != nil {
		return Configuration{}, err
	}
	if r.Kind != "configuration" || r.State != "completed" {
		return Configuration{}, errors.New("not a completed configuration backup")
	}
	var result Configuration
	err = json.Unmarshal(r.Result, &result)
	return result, err
}
func (c *Controller) Configurations() ([]Configuration, error) {
	c.mu.Lock()
	records, err := c.store.list("configuration")
	c.mu.Unlock()
	out := []Configuration{}
	if err != nil {
		return out, err
	}
	for _, r := range records {
		var v Configuration
		if err = json.Unmarshal(r.Result, &v); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CapturedAt.Before(out[j].CapturedAt) })
	return out, nil
}

type SettingChange struct {
	Key    string  `json:"key"`
	Before *string `json:"before"`
	After  *string `json:"after"`
}
type ConfigurationDiff struct {
	Before         string          `json:"before"`
	After          string          `json:"after"`
	ContentChanged bool            `json:"content_changed"`
	Settings       []SettingChange `json:"settings"`
	Notes          string          `json:"notes"`
}

func (c *Controller) CompareConfiguration(before, after string) (ConfigurationDiff, error) {
	a, err := c.Configuration(before)
	if err != nil {
		return ConfigurationDiff{}, err
	}
	b, err := c.Configuration(after)
	if err != nil {
		return ConfigurationDiff{}, err
	}
	r := ConfigurationDiff{Before: before, After: after, ContentChanged: a.SHA256 != b.SHA256, Settings: []SettingChange{}, Notes: "Diff shows only approved public settings; comments, credentials, other files and firmware defaults are not compared here."}
	keys := map[string]bool{}
	for k := range a.Settings {
		keys[k] = true
	}
	for k := range b.Settings {
		keys[k] = true
	}
	for k := range keys {
		av, aok := a.Settings[k]
		bv, bok := b.Settings[k]
		if aok == bok && av == bv {
			continue
		}
		v := SettingChange{Key: k}
		if aok {
			v.Before = &av
		}
		if bok {
			v.After = &bv
		}
		r.Settings = append(r.Settings, v)
	}
	sort.Slice(r.Settings, func(i, j int) bool { return r.Settings[i].Key < r.Settings[j].Key })
	return r, nil
}

type AxisLimits struct {
	Minimum *float64 `json:"minimum_mm"`
	Maximum *float64 `json:"maximum_mm"`
	MaxFeed *float64 `json:"max_feed_mm_min"`
}
type MachineProfile struct {
	Target              string                `json:"target"`
	Protocol            string                `json:"protocol"`
	Model               string                `json:"model"`
	Firmware            string                `json:"firmware"`
	ConfigurationID     string                `json:"configuration_id"`
	ConfigurationSHA256 string                `json:"configuration_sha256"`
	Fingerprint         string                `json:"fingerprint"`
	Axes                map[string]AxisLimits `json:"axes"`
	Settings            map[string]string     `json:"settings"`
	InputChecks         map[string]string     `json:"input_checks"`
	SavedAt             time.Time             `json:"saved_at"`
}

func (c *Controller) Profile() (MachineProfile, error) {
	var p MachineProfile
	c.mu.Lock()
	defer c.mu.Unlock()
	err := c.store.setting("profile", &p)
	return p, err
}

func (c *Controller) profileFor(identity map[string]string) (MachineProfile, error) {
	p, err := c.Profile()
	if err != nil {
		return p, err
	}
	if p.Model != identity["model"] || p.Firmware != identity["version"] || p.Protocol != c.wireProtocol() {
		return p, errors.New("profile identity or protocol differs from current machine")
	}
	c.mu.Lock()
	var latest Configuration
	err = c.store.setting("current-configuration", &latest)
	c.mu.Unlock()
	if err != nil {
		return p, err
	}
	if latest.SHA256 != p.ConfigurationSHA256 {
		return p, errors.New("profile configuration is outdated; save a profile from the latest backup")
	}
	return p, nil
}
func (c *Controller) SaveProfile(ctx context.Context, configurationID string) (MachineProfile, error) {
	if err := c.acquire(); err != nil {
		return MachineProfile{}, err
	}
	defer c.release()
	snapshot, err := c.Configuration(configurationID)
	if err != nil {
		return MachineProfile{}, err
	}
	id, err := c.Identity(ctx)
	if err != nil {
		return MachineProfile{}, err
	}
	if id["model"] != snapshot.Identity["model"] || id["version"] != snapshot.Identity["version"] || c.wireProtocol() != snapshot.Protocol {
		return MachineProfile{}, errors.New("configuration backup identity or protocol differs from current machine")
	}
	var latest Configuration
	c.mu.Lock()
	latestErr := c.store.setting("current-configuration", &latest)
	c.mu.Unlock()
	if latestErr == nil && latest.SHA256 != snapshot.SHA256 {
		return MachineProfile{}, errors.New("a newer configuration backup differs; use that backup to save the profile")
	}
	p := MachineProfile{Target: c.store.target, Protocol: c.wireProtocol(), Model: id["model"], Firmware: id["version"], ConfigurationID: configurationID, ConfigurationSHA256: snapshot.SHA256, Settings: snapshot.Settings, Axes: map[string]AxisLimits{}, InputChecks: map[string]string{}, SavedAt: time.Now().UTC()}
	parse := func(key string) *float64 {
		v, err := strconv.ParseFloat(p.Settings[key], 64)
		if err != nil || !finite(v) {
			return nil
		}
		return &v
	}
	for i, axis := range []string{"x", "y", "z"} {
		limits := AxisLimits{Minimum: parse("soft_endstop." + axis + "_min"), Maximum: parse("soft_endstop." + axis + "_max"), MaxFeed: parse([]string{"alpha_max_rate", "beta_max_rate", "gamma_max_rate"}[i])}
		if limits.Minimum != nil && limits.Maximum != nil && *limits.Minimum >= *limits.Maximum {
			return p, errors.New("configured travel minimum is not below maximum")
		}
		p.Axes[strings.ToUpper(axis)] = limits
	}
	p.Fingerprint = fmt.Sprintf("%x", sha256.Sum256([]byte(p.Target+"\n"+p.Model+"\n"+p.Firmware+"\n"+p.Protocol+"\n"+p.ConfigurationSHA256)))
	c.mu.Lock()
	defer c.mu.Unlock()
	var previous MachineProfile
	if c.store.setting("profile", &previous) == nil && previous.Fingerprint == p.Fingerprint {
		p.InputChecks = previous.InputChecks
	}
	return p, c.store.setSetting("profile", p)
}
