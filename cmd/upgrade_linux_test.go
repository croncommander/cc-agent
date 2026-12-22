package cmd

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

type roundTripUpgrade func(*http.Request) (*http.Response, error)

func (f roundTripUpgrade) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestUpgradeRejectsUnexpectedVersionsAndOrigins(t *testing.T) {
	for _, v := range []string{"", "dev", "2.5", "v2.6.1", "2.05.2", "2.5.1", "1.9.9", "3.0.0", "2.6.0-rc.1", "../../bin", "2.5.2\n", "2.5.9999999"} {
		if _, err := releaseAsset("2.5.1", v); err == nil {
			t.Errorf("accepted target %q", v)
		}
	}
	if _, err := releaseAsset("dev", "2.6.0"); err == nil {
		t.Fatal("accepted development binary")
	}
	asset, err := releaseAsset("2.9.20", "2.10.0")
	if err != nil || asset != "cc-agent-2-10-0-linux-"+runtime.GOARCH {
		t.Fatal("wrong platform or version")
	}
	for _, tc := range []struct {
		url     string
		allowed bool
	}{
		{"https://release-assets.githubusercontent.com/github-production/a", true},
		{"https://objects.githubusercontent.com/asset", true},
		{"https://objects.githubusercontent.com.evil.example", false},
		{"http://release-assets.githubusercontent.com/other", false},
		{"https://user@release-assets.githubusercontent.com/", false},
		{"https://127.0.0.1/", false},
		{"https://objects.githubusercontent.com:8443/", false},
	} {
		parsed, _ := url.Parse(tc.url)
		req := &http.Request{URL: parsed}
		if (releaseRedirect(req, nil) == nil) != tc.allowed || releaseRedirect(req, make([]*http.Request, 3)) == nil {
			t.Errorf("redirect %s", tc.url)
		}
	}
	if trustedRootFile("relative") || trustedRootFile("/usr/../bin/gh") {
		t.Fatal("accepted noncanonical path")
	}
}

func TestUpgradeDownloadsAreBoundedAndNeverReuseAFile(t *testing.T) {
	client := &http.Client{}
	data := `{"tag_name":"v2.6.0"}`
	code := 200
	client.Transport = roundTripUpgrade(func(req *http.Request) (*http.Response, error) {
		if req.Header.Get("Authorization") != "" || req.Header.Get("Cookie") != "" {
			t.Fatal("forwarded auth")
		}
		return &http.Response{StatusCode: code, ContentLength: -1, Body: io.NopCloser(strings.NewReader(data))}, nil
	})
	if v, err := latestVersion(client); err != nil || v != "2.6.0" {
		t.Fatal("did not parse stable metadata")
	}
	for _, data = range []string{`{"tag_name": "v2.6.0","draft":true}`, `{"tag_name":"v2.6.0","prerelease":true}`, `{"tag_name":"v2.6.0/../"}`, "{}", "broken"} {
		if _, err := latestVersion(client); err == nil {
			t.Fatal("accepted invalid metadata")
		}
	}
	var sink bytes.Buffer
	for _, data = range []string{"", strings.Repeat("a", 1024)} {
		if downloadAsset(client, "https://github.com/x", &sink, 8) == nil || sink.Len() > 9 {
			t.Fatal("download cap ignored")
		}
	}
	code = 404
	data = "error"
	if downloadAsset(client, "https://github.com/x", io.Discard, 8) == nil {
		t.Fatal("accepted 404")
	}
	code = 200
	data = "signed"
	path := filepath.Join(t.TempDir(), "candidate")
	if fetchFile(client, "https://github.com/", path, 8) != nil {
		t.Fatal("staging failed")
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatal("unverified file is executable or exposed")
	}
	if fetchFile(client, "https://github.com/", path, 8) == nil {
		t.Fatal("replaced existing staging file")
	}
}

func TestUpgradeRequiresReleaseWorkflowAndExactTag(t *testing.T) {
	args := strings.Join(attestationArgs("/release/agent", "/release/provenance.json", "2.7.4"), " ")
	for _, part := range []string{"--bundle /release/provenance.json", "--repo croncommander/cc-agent", "--signer-workflow croncommander/cc-agent/.github/workflows/release.yml", "--source-ref refs/tags/v2.7.4", "--deny-self-hosted-runners", "--hostname github.com", "--predicate-type https://slsa.dev/provenance/v1"} {
		if !strings.Contains(args, part) {
			t.Fatal("missing verification constraint", part)
		}
	}
	workflow, err := os.ReadFile("../.github/workflows/release.yml")
	if err != nil || !bytes.Contains(workflow, []byte("bin/provenance.json")) || bytes.Contains(workflow, []byte("--clobber")) {
		t.Fatal("release workflow must publish the attestation without replacing older artifacts")
	}
}

func TestUpgradeRestartRollbackAndPreservedIdentity(t *testing.T) {
	for _, scenario := range []string{"ok", "fail", "fail-both", "existing", "missing"} {
		t.Run(scenario, func(t *testing.T) {
			dir := t.TempDir()
			installed, candidate := filepath.Join(dir, "cc-agent"), filepath.Join(dir, "candidate")
			put := func(path, value string) {
				if err := os.WriteFile(path, []byte(value), 0700); err != nil {
					t.Fatal(err)
				}
			}
			read := func(path string) string {
				b, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				return string(b)
			}
			put(installed, "old")
			if scenario != "missing" {
				put(candidate, "new")
			}
			if scenario == "existing" {
				put(installed+".previous", "earlier")
			}
			for _, p := range []string{"agent-state.json", "config.yaml", "spool"} {
				put(filepath.Join(dir, p), "unchanged")
			}
			starts := 0
			err := activateAgent(installed, candidate, func(path string) bool {
				starts++
				if starts == 1 && read(path) != "new" || starts == 2 && read(path) != "old" {
					t.Fatal("wrong restart order")
				}
				return scenario == "ok" || starts == 2 && scenario != "fail-both"
			})
			if (err == nil) != (scenario == "ok") {
				t.Fatal("unexpected success or failure", err)
			}
			want := "old"
			if scenario == "ok" {
				want = "new"
			}
			if read(installed) != want || starts != map[string]int{"ok": 1, "fail": 2, "fail-both": 2}[scenario] {
				t.Fatal("unexpected state after upgrade", scenario)
			}
			if scenario == "existing" {
				if read(installed+".previous") != "earlier" {
					t.Fatal("lost prior recovery file")
				}
			} else if _, err := os.Stat(installed + ".previous"); !os.IsNotExist(err) {
				t.Fatal("rollback link remains")
			}
			for _, p := range []string{"agent-state.json", "config.yaml", "spool"} {
				if read(filepath.Join(dir, p)) != "unchanged" {
					t.Fatal("touched customer state")
				}
			}
		})
	}
}

func TestStartedPIDAllowsForkExecGapOnlyForTheOriginalMainProcess(t *testing.T) {
	type observation struct {
		pid   int
		match bool
	}
	for _, tc := range []struct {
		name    string
		samples []observation
		want    int
	}{
		{"already started", []observation{{55, true}}, 55},
		{"same child finishes exec", []observation{{55, false}, {55, false}, {55, true}}, 55},
		{"respawn", []observation{{55, false}, {56, true}}, 0},
		{"initial exit", []observation{{0, false}}, 0},
		{"child exit", []observation{{55, false}, {0, false}}, 0},
		{"reserved pid", []observation{{1, true}}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			read := 0
			pid, ok := startedPID(context.Background(), func() (int, bool) {
				if read >= len(tc.samples) {
					t.Fatal("unexpected additional sample")
				}
				v := tc.samples[read]
				read++
				return v.pid, v.match
			}, 0)
			if ok != (tc.want != 0) || pid != tc.want || read != len(tc.samples) {
				t.Fatal("unexpected start result", pid, ok, read)
			}
		})
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, ok := startedPID(ctx, func() (int, bool) { return 55, false }, time.Hour); ok {
		t.Fatal("expired start accepted")
	}
	if _, ok := startedPID(ctx, func() (int, bool) { return 55, true }, 0); ok {
		t.Fatal("expired match accepted")
	}
}
