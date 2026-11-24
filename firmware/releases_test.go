package firmware

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type transportFunc func(*http.Request) (*http.Response, error)

func (f transportFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func fixtureImage() []byte {
	b := make([]byte, 16385)
	binary.LittleEndian.PutUint32(b, 0x10008000)
	binary.LittleEndian.PutUint32(b[4:], 65)
	return b
}

func releaseFixture(source Source, image []byte) map[string]any {
	repo, _ := source.Repository()
	tag, name := "2.2.0c", "firmware-2.2.0c.bin"
	if source == Official {
		tag, name = "v1.0.8", "carvera-firmware-1.0.8.bin"
	}
	return map[string]any{"tag_name": tag, "assets": []map[string]any{{"id": 123, "name": name, "size": len(image), "digest": fmt.Sprintf("sha256:%x", sha256.Sum256(image)), "browser_download_url": "https://github.com/" + repo + "/releases/download/" + tag + "/" + name}}}
}

func fakeClient(metadata map[string]any, image []byte, paths *[]string) Client {
	return Client{HTTP: &http.Client{Transport: transportFunc(func(r *http.Request) (*http.Response, error) {
		if paths != nil {
			*paths = append(*paths, r.URL.String())
		}
		data := image
		if r.URL.Host == "api.github.com" {
			data, _ = json.Marshal(metadata)
		}
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(bytes.NewReader(data)), ContentLength: int64(len(data)), Request: r}, nil
	})}}
}

func TestSourcesDownloadAndTamper(t *testing.T) {
	for _, source := range []Source{Community, Official} {
		t.Run(string(source), func(t *testing.T) {
			b := fixtureImage()
			var urls []string
			client := fakeClient(releaseFixture(source, b), b, &urls)
			dir := t.TempDir()
			selected := source
			if source == Community {
				selected = ""
			} // default
			a, err := client.Download(context.Background(), dir, selected, "")
			if err != nil {
				t.Fatal(err)
			}
			if !a.PublisherDigestVerified || a.Release.Source != source || !strings.Contains(urls[0], a.Release.Repository+"/releases/latest") {
				t.Fatal(a, urls)
			}
			loaded, content, err := Load(dir, a.ID)
			if err != nil || loaded.ID != a.ID || !bytes.Equal(content, b) {
				t.Fatal(loaded, err)
			}
			info, _ := os.Stat(filepath.Join(dir, a.ID+".bin"))
			if info.Mode().Perm() != 0600 {
				t.Fatal(info.Mode())
			}
			b[32] = 9
			if err := os.WriteFile(filepath.Join(dir, a.ID+".bin"), b, 0600); err != nil {
				t.Fatal(err)
			}
			if _, _, err := Load(dir, a.ID); err == nil {
				t.Fatal("accepted changed cache")
			}
		})
	}
}

func TestReleaseRejections(t *testing.T) {
	for _, test := range []string{"prerelease", "draft", "z1", "ambiguous", "wrong-url", "wrong-size", "wrong-hash", "wrong-family", "bad-digest"} {
		t.Run(test, func(t *testing.T) {
			b := fixtureImage()
			m := releaseFixture(Community, b)
			a := m["assets"].([]map[string]any)[0]
			switch test {
			case "prerelease":
				m["prerelease"] = true
			case "draft":
				m["draft"] = true
			case "z1":
				a["name"] = "firmware-z1-2.2.0c.bin"
			case "ambiguous":
				m["assets"] = []map[string]any{a, a}
			case "wrong-url":
				a["browser_download_url"] = "https://example.com/firmware.bin"
			case "wrong-size":
				a["size"] = len(b) + 1
			case "wrong-hash":
				b[100] = 1
			case "wrong-family":
				m["tag_name"] = "v1.0.8"
			case "bad-digest":
				a["digest"] = "md5:abc"
			}
			if _, err := fakeClient(m, b, nil).Download(context.Background(), t.TempDir(), Community, ""); err == nil {
				t.Fatal("accepted", test)
			}
		})
	}
}

func TestMissingDigestAndInvalidImages(t *testing.T) {
	b := fixtureImage()
	m := releaseFixture(Community, b)
	delete(m["assets"].([]map[string]any)[0], "digest")
	a, err := fakeClient(m, b, nil).Download(context.Background(), t.TempDir(), Community, "")
	if err != nil || a.PublisherDigestVerified {
		t.Fatal(a, err)
	}
	for _, b := range [][]byte{nil, make([]byte, 32), make([]byte, MaxImageBytes+1)} {
		if ValidateImage(b) == nil {
			t.Fatal("invalid image accepted")
		}
	}
}

func TestVersionComparison(t *testing.T) {
	for _, tc := range []struct{ current, latest, want string }{
		{"2.0.0c", "2.2.0c", "update_available"}, {"v2.2.0c", "2.2.0c", "current"},
		{"2.10.0c", "2.2.0c", "newer_installed"}, {"1.0.8", "2.2.0c", "source_change"},
		{"2.2.0c", "1.0.8", "source_change"}, {"2.3.0c-RC1", "2.2.0c", "unknown"},
	} {
		if got := Compare(tc.current, Release{Version: tc.latest}).Status; got != tc.want {
			t.Fatal(tc, got)
		}
	}
}

func TestTagFallbackHTTPFailuresAndRedirect(t *testing.T) {
	b := fixtureImage()
	base := fakeClient(releaseFixture(Official, b), b, nil)
	calls := 0
	baseTransport := base.HTTP.Transport
	base.HTTP.Transport = transportFunc(func(r *http.Request) (*http.Response, error) {
		calls++
		if calls == 1 {
			return &http.Response{StatusCode: 404, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
		}
		if !strings.HasSuffix(r.URL.Path, "/tags/v1.0.8") {
			t.Fatal(r.URL)
		}
		return baseTransport.RoundTrip(r)
	})
	if _, err := base.Resolve(context.Background(), Official, "1.0.8"); err != nil || calls != 2 {
		t.Fatal(err, calls)
	}
	for _, status := range []int{403, 429, 500, 302} {
		c := Client{HTTP: &http.Client{Transport: transportFunc(func(r *http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: status, Header: http.Header{"Location": []string{"http://127.0.0.1:1234/"}}, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
		})}}
		if _, err := c.Resolve(context.Background(), Community, ""); err == nil {
			t.Fatal(status)
		}
	}
}
