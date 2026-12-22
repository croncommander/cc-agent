package cmd

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/croncommander/cc-agent/internal/protocol"
)

func TestUserDriftNegotiationRequiresSeparateConsentAndPublisher(t *testing.T) {
	conf, err := decodeConfig([]byte("user_drift_enabled: true\n"))
	if err != nil || !conf.UserDriftEnabled || conf.DriftEnabled || conf.LocalCheck {
		t.Fatal("user checks must be independent")
	}
	d := daemon{executionMode: "user", driftEnabled: true, localCheck: true}
	t.Setenv("CC_USER_CRON_SOCKET", userCronSocket)
	if d.observationProtocol() != 0 {
		t.Fatal("v1 or a local check granted v2")
	}
	d.userDriftEnabled = true
	if d.observationProtocol() != 2 {
		t.Fatal("missing dedicated publisher capability")
	}
	d.isRoot = true
	if d.observationProtocol() != 0 {
		t.Fatal("root user mode")
	}
	d.isRoot = false
	for _, mode := range []string{"monitor", "system", ""} {
		d.executionMode = mode
		if d.observationProtocol() != 0 {
			t.Fatal("wrong execution mode")
		}
	}
	d.executionMode = "user"
	for _, sock := range []string{"", "/tmp/cc-agent-cron.sock"} {
		t.Setenv("CC_USER_CRON_SOCKET", sock)
		if d.observationProtocol() != 0 {
			t.Fatal("shared crontab accepted")
		}
	}
}

func TestUserDriftComparisonUsesPublishedReferenceAndOmitsContents(t *testing.T) {
	t.Setenv("CC_USER_CRON_SOCKET", userCronSocket)
	manifest := protocol.PollResponse{ManifestVersion: strings.Repeat("a", 64), Jobs: []protocol.JobDefinition{
		{JobID: testJobID, CronExpression: "0 2 * * *", Command: "echo private-command"},
	}}
	published := generateCronContentWithPolicy(manifest.Jobs, false, userCronSpool, spoolPolicy{})
	reference := newDriftBaseline(testAgentID, manifest, published, "user")
	if reference == nil || reference.Reason != "" || len(reference.Expected) != 1 || reference.Renderer != 2 || reference.Mode != "user" {
		t.Fatal("invalid baseline")
	}
	d := daemon{executionMode: "user", userDriftEnabled: true, state: agentState{AgentID: testAgentID, ManifestVersion: manifest.ManifestVersion, DriftBaseline: reference}}
	check := func(body []byte, err error) protocol.DriftReport {
		t.Helper()
		report := d.readDrift("unavailable-system-file", manifest.ManifestVersion, false, time.Now(), func(path string) ([]byte, error) {
			if path != userCronSocket {
				t.Fatal("unexpected socket")
			}
			return body, err
		})
		if report.Mode != "user" || report.Version != 2 {
			t.Fatal("wrong mode or version")
		}
		wire, _ := json.Marshal(report)
		for _, private := range []string{"private-command", "cc-agent", "private-error", "0 2 *", userCronSpool} {
			if bytes.Contains(wire, []byte(private)) {
				t.Fatal("exposed contents")
			}
		}
		return report
	}
	for _, tc := range []struct {
		name    string
		content []byte
		count   int
		match   bool
	}{
		{"intact", published, 1, true},
		{"edited", bytes.Replace(published, []byte("0 2 *"), []byte("0 4 *"), 1), 1, false},
		{"removed", nil, 0, false},
		{"duplicated", bytes.Repeat(published, 2), 2, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := bytes.Clone(tc.content)
			report := check(tc.content, nil)
			if report.Result != "COMPLETE" || report.Entries == nil || len(*report.Entries) != 1 || *report.UnexpectedCount != 0 {
				t.Fatal("incomplete report")
			}
			row := (*report.Entries)[0]
			if len(row.Observed) != tc.count || row.JobID != testJobID || row.Expected != reference.Expected[testJobID] || (len(row.Observed) == 1 && row.Expected == row.Observed[0]) != tc.match || !bytes.Equal(before, tc.content) {
				t.Fatal("wrong observation")
			}
		})
	}
	requireUnknown(t, check(nil, errors.New("private-error")), "READ_FAILED")
	requireUnknown(t, check(generateCronContent(manifest.Jobs, true), nil), "AMBIGUOUS")
	requireUnknown(t, check([]byte("* * * * * /opt/local.sh\n"), nil), "AMBIGUOUS")
	d.state.DriftBaseline = newDriftBaseline(testAgentID, manifest, generateCronContent(manifest.Jobs, true), "system")
	requireUnknown(t, check(published, nil), "NO_BASELINE")
	d.state.DriftBaseline = reference
	t.Setenv("CC_USER_CRON_SOCKET", "")
	requireUnknown(t, check(published, nil), "UNSAFE_SOURCE")
}

func TestDedicatedUserPollNeverAnswersV1AndDoesNotInventABaseline(t *testing.T) {
	t.Setenv("CC_USER_CRON_SOCKET", userCronSocket)
	var negotiated, reports atomic.Int32
	manifest := strings.Repeat("a", 64)
	d := daemon{executionMode: "user", stateFile: filepath.Join(t.TempDir(), "private", "state.json"),
		httpClient: newHTTPClient(), userDriftEnabled: true, state: agentState{AgentID: testAgentID, AgentToken: "local-only", ManifestVersion: manifest}}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/poll") {
			var request protocol.PollRequest
			if json.NewDecoder(r.Body).Decode(&request) != nil || request.DriftVersion != 2 || request.ManifestVersion != manifest {
				t.Error("wrong protocol")
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"manifestVersion": manifest, "changed": false, "jobs": []string{},
				"drift": protocol.DriftChallenge{Version: int(negotiated.Add(1)), ObservationID: testObservationID, ExpiresAt: time.Now().UTC().Add(4 * time.Minute).Format(time.RFC3339)}})
			return
		}
		reports.Add(1)
		var report protocol.DriftReport
		if !strings.HasSuffix(r.URL.Path, "/drift-reports") || r.Header.Get("Idempotency-Key") != testObservationID ||
			json.NewDecoder(r.Body).Decode(&report) != nil || report.Reason != "NO_BASELINE" || report.Mode != "user" || report.Version != 2 || report.Result != "UNKNOWN" {
			t.Error("unexpected receipt")
		}
		_ = json.NewEncoder(w).Encode(protocol.DriftReceipt{ObservationID: testObservationID})
	}))
	defer server.Close()
	d.serverURL = server.URL
	for _, count := range []int32{0, 1} {
		if err := d.pollWithSystemFile(""); err != nil || reports.Load() != count || d.state.PendingDrift != nil {
			t.Fatal("wrong delivery", err)
		}
	}
	if _, err := os.Stat(d.stateFile); err != nil {
		t.Fatal("receipt not saved")
	}
}
