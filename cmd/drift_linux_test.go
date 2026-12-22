package cmd

import (
	"bytes"
	"encoding/json"
	"io"
	"log"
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

const (
	testAgentID       = "11111111-1111-4111-8111-111111111111"
	testJobID         = "22222222-2222-4222-8222-222222222222"
	testObservationID = "33333333-3333-4333-8333-333333333333"
)

func driftFixture(t *testing.T) (*daemon, string, protocol.PollResponse) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "croncommander")
	d := &daemon{
		stateFile: filepath.Join(dir, "private", "agent-state.json"), spoolDir: filepath.Join(dir, "spool"),
		executionMode: "system", isRoot: true, driftEnabled: true, httpClient: newHTTPClient(),
		state: agentState{AgentID: testAgentID, AgentToken: "private-token"},
	}
	manifest := protocol.PollResponse{
		Changed: true, ManifestVersion: strings.Repeat("a", 64),
		Jobs: []protocol.JobDefinition{{JobID: testJobID, CronExpression: "0 * * * *", Command: "echo 'private-command'"}},
	}
	if err := d.syncCron(path, manifest); err != nil {
		t.Fatal(err)
	}
	d.state.ManifestVersion = manifest.ManifestVersion
	manifest.Changed = false
	manifest.Jobs = nil
	manifest.Drift = driftChallenge(t, testObservationID, time.Now().Add(5*time.Minute))
	return d, path, manifest
}

func driftChallenge(t *testing.T, id string, expires time.Time) json.RawMessage {
	t.Helper()
	data, err := json.Marshal(protocol.DriftChallenge{Version: 1, ObservationID: id, ExpiresAt: expires.UTC().Format(time.RFC3339)})
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func readFixture(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestDriftObservedWrappers(t *testing.T) {
	d, path, poll := driftFixture(t)
	original := string(readFixture(t, path))
	line := strings.SplitAfter(strings.SplitN(original, "\n\n", 2)[1], "\n")[0]
	other := "44444444-4444-4444-8444-444444444444"
	for _, tc := range []struct {
		name, content, reason string
		occurrences, extras   int
		changed               bool
	}{
		{"expected", original, "", 1, 0, false},
		{"commented", strings.Replace(original, line, "# "+line, 1), "", 0, 0, false},
		{"missing", "", "", 0, 0, false},
		{"changed command", strings.Replace(original, "private-command", "else", 1), "", 1, 0, true},
		{"changed schedule", strings.Replace(original, "0 *", "1 *", 1), "", 1, 0, true},
		{"spool arguments", strings.Replace(original, "--spool-max-bytes ", "--spool-max-bytes 1", 1), "", 1, 0, true},
		{"changed identity", strings.Replace(original, " root ", " nobody ", 1), "", 1, 0, true},
		{"identical duplicate", original + line, "", 2, 0, false},
		{"unknown wrapper", original + strings.Replace(line, testJobID, other, 1), "", 1, 1, false},
		{"changed id", strings.Replace(original, testJobID, other, 1), "", 0, 1, false},
		{"unrecognized", original + "* * * * * root echo cc-agent exec --job-id '" + testJobID + "'\n", "AMBIGUOUS", 0, 0, false},
		{"truncated", strings.TrimSuffix(original, "\n"), "AMBIGUOUS", 0, 0, false},
		{"nul", original + "\x00\n", "AMBIGUOUS", 0, 0, false},
		{"oversized line", strings.Repeat("#", maxCronLineSize+1) + "\n", "LIMIT", 0, 0, false},
		{"oversized file", strings.Repeat("#", maxCronFileSize+1), "LIMIT", 0, 0, false},
		{"too many occurrences", strings.Repeat(line, maxDriftEntries+1), "LIMIT", 0, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := os.WriteFile(path, []byte(tc.content), 0600); err != nil {
				t.Fatal(err)
			}
			report := d.driftReport(path, poll.ManifestVersion, false, time.Now())
			if tc.reason != "" {
				requireUnknown(t, report, tc.reason)
				return
			}
			if report.Result != "COMPLETE" || report.UnexpectedCount == nil || *report.UnexpectedCount != tc.extras ||
				report.Entries == nil || len(*report.Entries) != 1 {
				t.Fatalf("Unexpected observation %+v", report)
			}
			entry := (*report.Entries)[0]
			if entry.JobID != testJobID || len(entry.Expected) != 64 || entry.Observed == nil ||
				len(entry.Observed) != tc.occurrences {
				t.Fatalf("Invalid entry %+v", entry)
			}
			for _, fingerprint := range entry.Observed {
				if (entry.Expected != fingerprint) != tc.changed || len(fingerprint) != 64 {
					t.Fatal("Incorrect comparison")
				}
			}
			data, _ := json.Marshal(report)
			for _, secret := range []string{"private-command", "private-token", other, d.spoolDir, "cc-agent", "root"} {
				if bytes.Contains(data, []byte(secret)) {
					t.Fatal("Observation exposed host data")
				}
			}
		})
	}
}

func requireUnknown(t *testing.T, report protocol.DriftReport, reason string) {
	t.Helper()
	if report.Result != "UNKNOWN" || report.Reason != reason || report.Entries != nil || report.UnexpectedCount != nil {
		t.Fatalf("Expected UNKNOWN %s, got %+v", reason, report)
	}
}

func TestDriftRejectsStaleAndUntrustedState(t *testing.T) {
	d, path, poll := driftFixture(t)
	requireUnknown(t, d.driftReport(path, poll.ManifestVersion, true, time.Now()), "APPLY_FAILED")
	requireUnknown(t, d.driftReport(path, "different", false, time.Now()), "NO_BASELINE")
	if err := d.saveState(); err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(readFixture(t, d.stateFile), []byte("private-command")) {
		t.Fatal("Raw cron text in baseline state")
	}
	if err := os.Chmod(d.stateFile, 0644); err != nil {
		t.Fatal(err)
	}
	restored := &daemon{stateFile: d.stateFile, executionMode: "system"}
	if err := restored.loadState(); err != nil {
		t.Fatal(err)
	}
	requireUnknown(t, restored.driftReport(path, poll.ManifestVersion, false, time.Now()), "NO_BASELINE")
	d.state.DriftBaseline.Expected[testJobID] = strings.Repeat("b", 64)
	requireUnknown(t, d.driftReport(path, poll.ManifestVersion, false, time.Now()), "NO_BASELINE")
	d.state.DriftBaseline = nil
	requireUnknown(t, d.driftReport(path, poll.ManifestVersion, false, time.Now()), "NO_BASELINE")
}

func TestDriftDamagedOptionalStatePreservesOrdinaryPoll(t *testing.T) {
	d, path, poll := driftFixture(t)
	if err := writeJSONAtomic(d.stateFile, map[string]any{
		"agentId": testAgentID, "agentToken": "token", "manifestVersion": poll.ManifestVersion,
		"driftBaseline": map[string]string{"key": "bad base64"}, "pendingDrift": "bad data",
	}); err != nil {
		t.Fatal(err)
	}
	restored := &daemon{stateFile: d.stateFile, executionMode: "system"}
	if err := restored.loadState(); err != nil || restored.state.AgentToken != "token" ||
		restored.state.ManifestVersion != poll.ManifestVersion || restored.state.PendingDrift != nil {
		t.Fatalf("Invalid observation state affected normal startup: %v", err)
	}
	requireUnknown(t, restored.driftReport(path, poll.ManifestVersion, false, time.Now()), "NO_BASELINE")
}

func TestDriftSkippedDefinitionAndEmptyManifest(t *testing.T) {
	d, path, poll := driftFixture(t)
	poll.Jobs = []protocol.JobDefinition{{JobID: testJobID, CronExpression: "* * * * *", Command: "one\ntwo"}}
	if err := d.syncCron(path, poll); err != nil {
		t.Fatal(err)
	}
	requireUnknown(t, d.driftReport(path, poll.ManifestVersion, false, time.Now()), "NO_BASELINE")
	poll.Jobs = nil
	if err := d.syncCron(path, poll); err != nil {
		t.Fatal(err)
	}
	r := d.driftReport(path, poll.ManifestVersion, false, time.Now())
	data, _ := json.Marshal(r)
	if r.Result != "COMPLETE" || !bytes.Contains(data, []byte(`"entries":[]`)) ||
		!bytes.Contains(data, []byte(`"unexpectedCount":0`)) {
		t.Fatalf("Empty manifest lost required counts: %s", data)
	}
}

func TestDriftFileSafety(t *testing.T) {
	d, path, poll := driftFixture(t)
	before, _ := os.Stat(path)
	if err := os.Chmod(path, 0666); err != nil {
		t.Fatal(err)
	}
	after, _ := os.Stat(path)
	if unchangedSource(before, after) {
		t.Fatal("Concurrent chmod went undetected")
	}
	report := func() protocol.DriftReport { return d.driftReport(path, poll.ManifestVersion, false, time.Now()) }
	requireUnknown(t, report(), "UNSAFE_SOURCE")
	if err := os.Rename(path, path+".bak"); err != nil {
		t.Fatal(err)
	}
	r := report()
	if r.Result != "COMPLETE" || len((*r.Entries)[0].Observed) != 0 {
		t.Fatal("Confirmed missing file was not reported")
	}
	if err := os.Symlink(path+".bak", path); err != nil {
		t.Fatal(err)
	}
	requireUnknown(t, report(), "UNSAFE_SOURCE")
	if err := os.Chmod(filepath.Dir(path), 0777); err != nil {
		t.Fatal(err)
	}
	requireUnknown(t, report(), "UNSAFE_SOURCE")
}

func TestDriftPollReportsEditedFileWithoutWritingAndRetriesAfterRestart(t *testing.T) {
	d, path, poll := driftFixture(t)
	edited := bytes.Replace(readFixture(t, path), []byte("private-command"), []byte("edited-secret"), 1)
	if err := os.WriteFile(path, edited, 0600); err != nil {
		t.Fatal(err)
	}
	before, _ := os.Stat(path)
	firstBody := make(chan []byte, 1)
	var attempts atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer private-token" {
			t.Error("Missing scoped authorization")
		}
		switch r.URL.Path {
		case "/api/v2/agents/" + testAgentID + "/poll":
			var request protocol.PollRequest
			if json.NewDecoder(r.Body).Decode(&request) != nil || request.DriftVersion != 1 ||
				request.ManifestVersion != poll.ManifestVersion {
				t.Error("Poll negotiation changed manifest or omitted capability")
			}
			reply := poll
			if attempts.Load() > 0 {
				reply.Drift = nil
			}
			_ = json.NewEncoder(w).Encode(reply)
		case "/api/v2/agents/" + testAgentID + "/drift-reports":
			if r.Header.Get("Idempotency-Key") != testObservationID {
				t.Error("Wrong observation key")
			}
			body, _ := io.ReadAll(r.Body)
			if attempts.Add(1) == 1 {
				state, err := os.ReadFile(d.stateFile)
				if err != nil || !bytes.Contains(state, body) {
					t.Error("Observation not durable before first request")
				}
				var report protocol.DriftReport
				if json.Unmarshal(body, &report) != nil || report.Result != "COMPLETE" ||
					report.Entries == nil || len(*report.Entries) != 1 || len((*report.Entries)[0].Observed) != 1 ||
					(*report.Entries)[0].Expected == (*report.Entries)[0].Observed[0] || bytes.Contains(body, []byte("edited-secret")) {
					t.Error("Edited wrapper not detected or secret leaked")
				}
				firstBody <- body
				http.Error(w, "provider-secret", 503)
				return
			}
			if !bytes.Equal(<-firstBody, body) {
				t.Error("Retry payload changed")
			}
			_ = json.NewEncoder(w).Encode(protocol.DriftReceipt{ObservationID: testObservationID, Duplicate: true})
		default:
			t.Error("Unexpected request")
		}
	}))
	defer server.Close()
	d.serverURL = server.URL
	var logs bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&logs)
	defer log.SetOutput(prev)
	if err := d.pollWithSystemFile(path); err != nil || d.state.PendingDrift == nil {
		t.Fatalf("Failed to retain pending event: %v", err)
	}
	restored := &daemon{stateFile: d.stateFile, executionMode: "system", isRoot: true, driftEnabled: true,
		httpClient: newHTTPClient(), serverURL: server.URL}
	if err := restored.loadState(); err != nil || restored.state.PendingDrift == nil {
		t.Fatalf("Restart lost the durable report: %v", err)
	}
	if err := restored.pollWithSystemFile(path); err != nil || attempts.Load() != 1 {
		t.Fatal("Retry backoff bypassed")
	}
	restored.state.PendingDrift.RetryAt = time.Time{}
	if err := restored.pollWithSystemFile(path); err != nil || restored.state.PendingDrift != nil || attempts.Load() != 2 {
		t.Fatalf("Retry was not acknowledged: %v", err)
	}
	after, _ := os.Stat(path)
	if !unchangedSource(before, after) || !bytes.Equal(edited, readFixture(t, path)) ||
		strings.Contains(logs.String(), "secret") || strings.Contains(logs.String(), "private-") {
		t.Fatal("Observation changed the crontab or logged confidential data")
	}
}

func TestDriftOptInAndChallengeExpiry(t *testing.T) {
	d, path, poll := driftFixture(t)
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if !strings.HasSuffix(r.URL.Path, "/poll") {
			t.Error("Unnegotiated observation")
		}
		body, _ := io.ReadAll(r.Body)
		if bytes.Contains(body, []byte("driftVersion")) {
			t.Error("Opted-out or user mode advertised drift")
		}
		_ = json.NewEncoder(w).Encode(poll)
	}))
	defer server.Close()
	d.serverURL = server.URL
	d.driftEnabled = false
	if err := d.pollWithSystemFile(path); err != nil {
		t.Fatal(err)
	}
	d.driftEnabled = true
	d.executionMode = "user"
	if err := d.pollWithSystemFile(path); err != nil {
		t.Fatal(err)
	}
	d.executionMode = "system"
	for _, invalid := range []json.RawMessage{nil, json.RawMessage("[]"),
		driftChallenge(t, testObservationID, time.Now().Add(-time.Minute)),
		driftChallenge(t, testObservationID, time.Now().Add(time.Hour)),
		driftChallenge(t, "invalid", time.Now().Add(time.Minute))} {
		invalidPoll := poll
		invalidPoll.Drift = invalid
		if err := d.handleDrift(path, invalidPoll, false); err != nil {
			t.Fatal(err)
		}
	}
	if calls.Load() != 2 {
		t.Fatal("Unexpected network calls")
	}
}

func TestDriftRejectsPermanentErrorsAndMismatchedReceipts(t *testing.T) {
	for _, status := range []int{200, 400, 401, 408, 409, 413, 429, 500} {
		d, path, poll := driftFixture(t)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(status)
			_, _ = io.WriteString(w, `{"observationId":"invalid","duplicate":false,"message":"provider-secret"}`)
		}))
		d.serverURL = server.URL
		err := d.handleDrift(path, poll, false)
		server.Close()
		if status == http.StatusUnauthorized {
			if statusCode(err) != status || strings.Contains(err.Error(), "provider-secret") {
				t.Fatal("Credential rotation did not receive a redacted unauthorized error")
			}
		} else if err != nil {
			t.Fatalf("Optional report failure affected polling: %v", err)
		}
		retry := status == 200 || status == 408 || status == 429 || status == 500
		if (d.state.PendingDrift != nil) != retry {
			t.Fatalf("Incorrect retry policy for HTTP %d", status)
		}
	}
}
