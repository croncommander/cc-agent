package cmd

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/croncommander/cc-agent/internal/protocol"
)

func TestFleetEnrollmentSurvivesALostResponse(t *testing.T) {
	dir := t.TempDir()
	headers := make(chan string, 2)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		headers <- r.Header.Get("X-CC-Enrollment-Secret")
		if len(headers) == 1 {
			http.Error(w, "retry", 503)
			return
		}
		_ = json.NewEncoder(w).Encode(protocol.RegisterResponse{AgentID: "host", AgentToken: "token"})
	}))
	defer srv.Close()
	newAgent := func() *daemon {
		return &daemon{serverURL: srv.URL, httpClient: newHTTPClient(), stateFile: filepath.Join(dir, "state.json"), hostname: "db"}
	}
	d := newAgent()
	if statusCode(d.register()) != 503 {
		t.Fatal("did not preserve transport status")
	}
	info, err := os.Stat(d.stateFile)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatal("pending credential must be private")
	}
	d = newAgent()
	if err := d.loadState(); err != nil {
		t.Fatal(err)
	}
	if err := d.register(); err != nil {
		t.Fatal(err)
	}
	first, second := <-headers, <-headers
	decoded, err := base64.RawURLEncoding.Strict().DecodeString(first)
	if err != nil || len(decoded) != 32 || first != second {
		t.Fatal("lost response created another enrollment")
	}
	data, err := os.ReadFile(d.stateFile)
	if err != nil || strings.Contains(string(data), first) || d.state.EnrollmentSecret != "" || d.state.AgentID != "host" {
		t.Fatal("pending secret must be replaced with final credentials")
	}
	other := newAgent()
	other.stateFile = filepath.Join(dir, "unrelated.json")
	if secret, err := other.beginEnrollment(); err != nil || secret == first {
		t.Fatal("independent installation must enroll independently")
	}
}

func TestFleetReadOnlyModeIgnoresUnexpectedManifest(t *testing.T) {
	t.Setenv("CC_USER_CRON_SOCKET", "")
	if validateExecutionMode("monitor") != nil || validateExecutionMode("montior") == nil {
		t.Fatal("unsafe mode fallback")
	}
	t.Setenv("CC_USER_CRON_SOCKET", "/run/no-access")
	if validateExecutionMode("monitor") == nil {
		t.Fatal("monitor accepted publisher")
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var p protocol.PollRequest
		if json.NewDecoder(r.Body).Decode(&p) != nil || p.ExecutionMode != "monitor" || p.TimeZone != "Europe/Madrid" || p.DriftVersion != 0 {
			t.Error("wrong monitor capabilities")
		}
		_ = json.NewEncoder(w).Encode(protocol.PollResponse{Changed: true, ManifestVersion: "unexpected", Jobs: []protocol.JobDefinition{{JobID: "x"}}})
	}))
	defer server.Close()
	d := daemon{executionMode: "monitor", serverURL: server.URL, httpClient: newHTTPClient(), driftEnabled: true, timeZone: "Europe/Madrid"}
	path := filepath.Join(t.TempDir(), "cron")
	if err := d.pollWithSystemFile(path); err != nil || d.state.ManifestVersion != "" {
		t.Fatal("accepted manifest in monitor mode")
	}
	if err := d.syncCron(path, protocol.PollResponse{}); err == nil {
		t.Fatal("unprotected cron write")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("monitor wrote to cron")
	}
}

func TestFleetSettingsAndTimeZone(t *testing.T) {
	for _, input := range []string{"capture_outpt: false", "executon_mode: monitor", "execution_mode: monitor\n---\nexecution_mode: user"} {
		if _, err := decodeConfig([]byte(input)); err == nil {
			t.Error("ignored ambiguous privacy settings")
		}
	}
	path := filepath.Join(t.TempDir(), "invalid.yaml")
	if err := os.WriteFile(path, []byte("capture_output: invalid"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := loadConfigWithPrimary(path); err == nil {
		t.Fatal("invalid config fell back to defaults")
	}
	c, err := decodeConfig([]byte("version: 2.5.0\nagent_name: db-03.eu\ncapture_output: false\nexecution_mode: monitor\n"))
	if err != nil {
		t.Fatal(err)
	}
	if s, err := agentHostname(c); err != nil || s != "db-03.eu" {
		t.Fatal("missing host alias")
	}
	for _, s := range []string{"hi\nthere", " host", "/invalid", strings.Repeat("x", 256)} {
		if _, err := agentHostname(&Config{AgentName: s}); err == nil {
			t.Fatal("invalid agent alias accepted")
		}
	}
	dir := t.TempDir()
	for _, zone := range []string{"Europe/Madrid", "UTC"} {
		loc := filepath.Join(dir, strings.ReplaceAll(zone, "/", "-"))
		if _, err := os.Stat("/usr/share/zoneinfo/" + zone); err != nil {
			t.Skip("tzdata unavailable")
		}
		if err := os.Symlink("/usr/share/zoneinfo/"+zone, loc); err != nil {
			t.Fatal(err)
		}
		if got := hostTimeZone(loc, ""); got != zone && !(zone == "UTC" && got == "Etc/UTC") {
			t.Fatalf("missing valid zone %q", got)
		}
	}
	local := filepath.Join(dir, "copy")
	data, _ := os.ReadFile("/usr/share/zoneinfo/UTC")
	if err := os.WriteFile(local, data, 0600); err != nil {
		t.Fatal(err)
	}
	for _, zone := range []string{"unknown", "Local", "Europe/Madrid", "UTC"} {
		fallback := filepath.Join(dir, "timezone")
		if err := os.WriteFile(fallback, []byte(zone), 0600); err != nil {
			t.Fatal(err)
		}
		if (hostTimeZone(local, fallback) == "UTC") != (zone == "UTC") || zone != "UTC" && hostTimeZone(local, fallback) != "" {
			t.Error("unverified zone accepted", zone)
		}
	}
}

func TestFleetTooManyRequestsDelaysRetries(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	for header, want := range map[string]time.Duration{"90": 90 * time.Second, "-1": 0, "0": 0, "invalid": 0, "7200": time.Hour, now.Add(time.Minute).Format(http.TimeFormat): time.Minute} {
		if got := retryAfter(header, now); got != want {
			t.Error(header, got)
		}
	}
	err := fmt.Errorf("wrapped: %w", &httpStatusError{status: 429, retryAfter: 90 * time.Second})
	if got := gatewayRetryDelay(err, 5*time.Second); got < 90*time.Second || got > 95*time.Second {
		t.Fatal("did not honor retry interval")
	}
	d := daemon{stop: make(chan struct{}), wake: make(chan struct{}, 1)}
	d.wake <- struct{}{}
	close(d.stop)
	if d.waitForRetry(time.Hour) {
		t.Fatal("local report overrode retry limit")
	}
}

func TestOutputSuppressionAffectsWrapperSpoolAndPendingUploads(t *testing.T) {
	c, err := decodeConfig([]byte("capture_output: false\n"))
	if err != nil {
		t.Fatal(err)
	}
	policy, err := spoolPolicyFromConfig(c)
	if err != nil || !policy.suppressOutput || defaultSpoolPolicy().suppressOutput {
		t.Fatal("capture defaults")
	}
	dir := t.TempDir()
	jobs := []protocol.JobDefinition{{JobID: "job", Command: "true", CronExpression: "0 * * * *"}}
	if !strings.Contains(string(generateCronContentWithPolicy(jobs, true, dir, policy)), " --no-output -- /bin/sh -c ") {
		t.Fatal("wrapper must discard output before capture")
	}
	r := testSpoolRecord("11111111-1111-4111-8111-111111111111", "private-standard")
	r.Payload.Stderr = "private-diagnostics"
	r.Payload.ExitCode = 7
	if err := writeSpoolRecordWithPolicy(dir, r, policy); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(dir, r.EventID+".json"))
	if err != nil || strings.Contains(string(b), "private-") {
		t.Fatal("output reached the spool")
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		var p protocol.ExecutionReportPayload
		if json.NewDecoder(req.Body).Decode(&p) != nil || p.Stdout != "" || p.Stderr != "" || p.ExitCode != 7 || p.Command != "true" {
			t.Error("bad output policy on retry")
		}
		_ = json.NewEncoder(w).Encode(protocol.ReportResponse{ExecutionID: "accepted"})
	}))
	defer server.Close()
	d := daemon{serverURL: server.URL, httpClient: newHTTPClient(), spoolPolicy: policy}
	if err := d.sendReport(r); err != nil {
		t.Fatal(err)
	}
}

func TestCapturePolicyChangeReinstallsUnchangedSchedule(t *testing.T) {
	dir := t.TempDir()
	reqs := make(chan string, 3)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req protocol.PollRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
		}
		reqs <- req.ManifestVersion
		_ = json.NewEncoder(w).Encode(protocol.PollResponse{
			ManifestVersion: "v1", Changed: req.ManifestVersion != "v1",
			Jobs: []protocol.JobDefinition{{JobID: "job", Command: "true", CronExpression: "0 * * * *"}},
		})
	}))
	defer srv.Close()
	path := filepath.Join(dir, "managed")
	d := daemon{executionMode: "system", serverURL: srv.URL, httpClient: newHTTPClient(), stateFile: filepath.Join(dir, "state.json"),
		state: agentState{AgentID: "agent", AgentToken: "token", ManifestVersion: "v1"}}
	for _, check := range []struct {
		off      bool
		expected string
	}{{true, ""}, {true, "v1"}, {false, ""}} {
		d.spoolPolicy.suppressOutput = check.off
		if err := d.pollWithSystemFile(path); err != nil {
			t.Fatal(err)
		}
		if got := <-reqs; got != check.expected {
			t.Errorf("unexpected request version %q", got)
		}
		data, err := os.ReadFile(path)
		if err != nil || strings.Contains(string(data), "--no-output") != check.off {
			t.Error("capture policy did not reach wrapper")
		}
		restored := daemon{stateFile: d.stateFile}
		if err := restored.loadState(); err != nil || restored.state.SuppressOutput != check.off {
			t.Error("wrong applied policy after restart")
		}
	}
}
