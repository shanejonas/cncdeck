// Package firmware finds and caches Carvera Air firmware from the two upstream
// release repositories. It never connects to a machine.
package firmware

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const MaxImageBytes = 512 * 1024

type Source string

const (
	Community Source = "community"
	Official  Source = "official"
)

func (s Source) Repository() (string, error) {
	switch s {
	case "", Community:
		return "Carvera-Community/Carvera_Community_Firmware", nil
	case Official:
		return "MakeraInc/CarveraFirmware", nil
	default:
		return "", errors.New("firmware source must be community or official")
	}
}

var versionPattern = regexp.MustCompile(`^v?([0-9]{1,4})\.([0-9]{1,4})\.([0-9]{1,4})(c?)$`)
var hashPattern = regexp.MustCompile(`^[a-f0-9]{64}$`)

func ParseVersion(s string) (Source, [3]int, error) {
	s = strings.TrimPrefix(s, "SIMULATOR-")
	m := versionPattern.FindStringSubmatch(s)
	if m == nil {
		return "", [3]int{}, fmt.Errorf("unrecognized stable firmware version %q", s)
	}
	family := Official
	if m[4] == "c" {
		family = Community
	}
	var n [3]int
	for i := range n {
		n[i], _ = strconv.Atoi(m[i+1])
	}
	return family, n, nil
}

type Release struct {
	Source     Source `json:"source"`
	Repository string `json:"repository"`
	Tag        string `json:"tag"`
	Version    string `json:"version"`
	Page       string `json:"release_url"`
	AssetID    int64  `json:"asset_id"`
	Asset      string `json:"asset"`
	URL        string `json:"download_url"`
	Bytes      int64  `json:"bytes"`
	SHA256     string `json:"sha256"`
}

type Update struct {
	Installed string  `json:"installed_version"`
	Latest    Release `json:"latest"`
	Status    string  `json:"status"` // update_available, current, newer_installed, source_change, unknown
}

func Compare(installed string, latest Release) Update {
	u := Update{Installed: installed, Latest: latest, Status: "unknown"}
	a, av, err := ParseVersion(installed)
	if err != nil {
		return u
	}
	b, bv, err := ParseVersion(latest.Version)
	if err != nil {
		return u
	}
	if a != b {
		u.Status = "source_change"
		return u
	}
	u.Status = "current"
	for i := range av {
		if av[i] < bv[i] {
			u.Status = "update_available"
			break
		}
		if av[i] > bv[i] {
			u.Status = "newer_installed"
			break
		}
	}
	return u
}

// Client permits an injected HTTP transport for tests. URLs are always derived
// from upstream release metadata, never from an API caller's arbitrary URL.
type Client struct{ HTTP *http.Client }

func allowedURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Port() != "" {
		return false
	}
	switch u.Hostname() {
	case "api.github.com", "github.com", "release-assets.githubusercontent.com", "objects.githubusercontent.com":
		return true
	}
	return false
}

func (c Client) get(ctx context.Context, raw string, limit int64) ([]byte, int, error) {
	if !allowedURL(raw) {
		return nil, 0, errors.New("release URL is outside the GitHub HTTPS hosts")
	}
	h := http.Client{Timeout: 90 * time.Second}
	if c.HTTP != nil {
		h = *c.HTTP
	}
	h.CheckRedirect = func(r *http.Request, via []*http.Request) error {
		if len(via) >= 5 || !allowedURL(r.URL.String()) {
			return errors.New("refused release download redirect")
		}
		return nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, raw, nil)
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("User-Agent", "cncdeck")
	if req.URL.Host == "api.github.com" {
		req.Header.Set("Accept", "application/vnd.github+json")
		req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	}
	r, err := h.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer r.Body.Close()
	if r.StatusCode != http.StatusOK {
		return nil, r.StatusCode, fmt.Errorf("GitHub returned HTTP %d (rate limit remaining: %s)", r.StatusCode, r.Header.Get("X-RateLimit-Remaining"))
	}
	if r.ContentLength > limit {
		return nil, r.StatusCode, errors.New("release response exceeds size limit")
	}
	b, err := io.ReadAll(io.LimitReader(r.Body, limit+1))
	if int64(len(b)) > limit {
		return nil, r.StatusCode, errors.New("release response exceeds size limit")
	}
	return b, r.StatusCode, err
}

func (c Client) Resolve(ctx context.Context, source Source, version string) (Release, error) {
	if source == "" {
		source = Community
	}
	repo, err := source.Repository()
	if err != nil {
		return Release{}, err
	}
	endpoint := "https://api.github.com/repos/" + repo + "/releases/"
	if version == "" {
		endpoint += "latest"
	} else {
		family, _, e := ParseVersion(version)
		if e != nil || family != source {
			return Release{}, errors.New("version must be a stable version in the selected firmware family")
		}
		endpoint += "tags/" + url.PathEscape(version)
	}
	b, code, err := c.get(ctx, endpoint, 2*1024*1024)
	if code == 404 && version != "" {
		alternate := "v" + strings.TrimPrefix(version, "v")
		if strings.HasPrefix(version, "v") {
			alternate = strings.TrimPrefix(version, "v")
		}
		b, _, err = c.get(ctx, "https://api.github.com/repos/"+repo+"/releases/tags/"+url.PathEscape(alternate), 2*1024*1024)
	}
	if err != nil {
		return Release{}, err
	}
	var response struct {
		Tag        string `json:"tag_name"`
		Draft      bool   `json:"draft"`
		Prerelease bool   `json:"prerelease"`
		Assets     []struct {
			ID     int64  `json:"id"`
			Name   string `json:"name"`
			Size   int64  `json:"size"`
			URL    string `json:"browser_download_url"`
			Digest string `json:"digest"`
		} `json:"assets"`
	}
	if err := json.Unmarshal(b, &response); err != nil {
		return Release{}, err
	}
	family, _, err := ParseVersion(response.Tag)
	if err != nil || response.Draft || response.Prerelease || family != source {
		return Release{}, errors.New("release is not stable firmware in the selected family")
	}
	v := strings.TrimPrefix(response.Tag, "v")
	if version != "" && v != strings.TrimPrefix(version, "v") {
		return Release{}, errors.New("release tag differs from requested version")
	}
	prefix := "firmware-"
	if source == Official {
		prefix = "carvera-firmware-"
	}
	r := Release{Source: source, Repository: repo, Tag: response.Tag, Version: v, Page: "https://github.com/" + repo + "/releases/tag/" + response.Tag}
	found := 0
	for _, a := range response.Assets {
		if a.Name != prefix+v+".bin" && a.Name != prefix+"v"+v+".bin" {
			continue
		}
		found++
		wantURL := "https://github.com/" + repo + "/releases/download/" + response.Tag + "/" + a.Name
		if a.URL != wantURL || a.Size < 32 || a.Size > MaxImageBytes || a.ID <= 0 {
			return Release{}, errors.New("invalid firmware release asset")
		}
		r.AssetID, r.Asset, r.URL, r.Bytes = a.ID, a.Name, a.URL, a.Size
		if a.Digest != "" {
			if !strings.HasPrefix(a.Digest, "sha256:") || !hashPattern.MatchString(strings.TrimPrefix(a.Digest, "sha256:")) {
				return Release{}, errors.New("unsupported release digest")
			}
			r.SHA256 = strings.TrimPrefix(a.Digest, "sha256:")
		}
	}
	if found != 1 {
		return Release{}, errors.New("release must contain exactly one matching Carvera/Air binary")
	}
	return r, nil
}

type Artifact struct {
	ID                      string    `json:"id"` // content hash, not a filename supplied by the caller
	Release                 Release   `json:"release"`
	PublisherDigestVerified bool      `json:"publisher_digest_verified"`
	DownloadedAt            time.Time `json:"downloaded_at"`
}

// ValidateImage is a basic LPC176x image check, not a signature or proof of model
// compatibility. Release repository and exact asset selection supply provenance.
func ValidateImage(b []byte) error {
	if len(b) < 32 || len(b) > MaxImageBytes {
		return errors.New("invalid firmware image size")
	}
	sp, pc := binary.LittleEndian.Uint32(b), binary.LittleEndian.Uint32(b[4:])
	if sp < 0x10000000 || sp > 0x10008000 || sp%4 != 0 || pc&1 != 1 || pc < 33 || pc >= uint32(len(b)) {
		return errors.New("invalid LPC176x stack or reset vector")
	}
	return nil
}

func (c Client) Download(ctx context.Context, dir string, source Source, version string) (Artifact, error) {
	r, err := c.Resolve(ctx, source, version)
	if err != nil {
		return Artifact{}, err
	}
	b, _, err := c.get(ctx, r.URL, MaxImageBytes)
	if err != nil {
		return Artifact{}, err
	}
	if int64(len(b)) != r.Bytes {
		return Artifact{}, errors.New("firmware download size differs from release")
	}
	if err := ValidateImage(b); err != nil {
		return Artifact{}, err
	}
	sum := fmt.Sprintf("%x", sha256.Sum256(b))
	if r.SHA256 != "" && sum != r.SHA256 {
		return Artifact{}, errors.New("firmware SHA-256 differs from release digest")
	}
	a := Artifact{ID: sum, Release: r, PublisherDigestVerified: r.SHA256 != "", DownloadedAt: time.Now().UTC()}
	if err = os.MkdirAll(dir, 0700); err != nil {
		return Artifact{}, err
	}
	if err = writeAtomic(filepath.Join(dir, sum+".bin"), b); err != nil {
		return Artifact{}, err
	}
	metadata, err := json.MarshalIndent(a, "", "  ")
	if err == nil {
		err = writeAtomic(filepath.Join(dir, sum+".json"), metadata)
	}
	return a, err
}

func Load(dir, id string) (Artifact, []byte, error) {
	var a Artifact
	if !hashPattern.MatchString(id) {
		return a, nil, errors.New("artifact ID must be a SHA-256 hash")
	}
	meta, err := readLimited(filepath.Join(dir, id+".json"), 16384)
	if err != nil {
		return a, nil, err
	}
	if err = json.Unmarshal(meta, &a); err != nil {
		return a, nil, err
	}
	b, err := readLimited(filepath.Join(dir, id+".bin"), MaxImageBytes)
	if err != nil {
		return a, nil, err
	}
	if a.ID != id || fmt.Sprintf("%x", sha256.Sum256(b)) != id || int64(len(b)) != a.Release.Bytes {
		return a, nil, errors.New("cached firmware failed integrity check")
	}
	repo, err := a.Release.Source.Repository()
	family, _, versionErr := ParseVersion(a.Release.Version)
	if err != nil || versionErr != nil || repo != a.Release.Repository || family != a.Release.Source {
		return a, nil, errors.New("invalid cached firmware provenance")
	}
	if a.PublisherDigestVerified && a.Release.SHA256 != id {
		return a, nil, errors.New("cached publisher digest differs")
	}
	if err = ValidateImage(b); err != nil {
		return a, nil, err
	}
	return a, b, nil
}

func readLimited(name string, limit int64) ([]byte, error) {
	f, err := os.Open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, limit+1))
	if int64(len(b)) > limit {
		return nil, errors.New("cached firmware file exceeds size limit")
	}
	return b, err
}

func writeAtomic(name string, b []byte) error {
	f, err := os.CreateTemp(filepath.Dir(name), ".download-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(b)
	if err == nil {
		err = f.Sync()
	}
	err = errors.Join(err, f.Close())
	if err == nil {
		err = os.Rename(f.Name(), name)
	}
	return err
}
