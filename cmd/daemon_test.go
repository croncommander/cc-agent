package cmd

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/croncommander/cc-agent/internal/protocol"
)

func TestSystemCronPublicationClock(t *testing.T) {
	for _, tc := range []struct {
		name        string
		directory   time.Duration
		file        time.Duration
		replace     bool
		wantSeconds int64
	}{
		{"new file in recently changed directory", 0, 0, false, 1},
		{"new file in older directory", -time.Second, 0, false, 0},
		{"replace file in same second", -time.Second, 0, true, 1},
		{"both timestamps collide", 0, 0, true, 1},
		{"directory only", 0, -time.Second, true, 1},
		{"consecutive collisions after clock change", 0, time.Second, true, 2},
		{"future timestamps do not block", 24 * time.Hour, 48 * time.Hour, true, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "croncommander")
			synctest.Test(t, func(t *testing.T) {
				// The simulated wall clock advances without waiting. The underlying
				// filesystem still uses real time for writes and renames.
				time.Sleep(500 * time.Millisecond)
				start := time.Now()
				stamp := func(path string, offset time.Duration) {
					t.Helper()
					at := start.Add(offset).Truncate(time.Second)
					if err := os.Chtimes(path, at, at); err != nil {
						t.Fatal(err)
					}
				}
				if tc.replace {
					if err := os.WriteFile(path, []byte("old"), 0644); err != nil {
						t.Fatal(err)
					}
					stamp(path, tc.file)
				}
				stamp(dir, tc.directory)
				d := daemon{executionMode: "system"}
				manifest := protocol.PollResponse{
					Jobs: []protocol.JobDefinition{{JobID: "test", CronExpression: "* * * * *", Command: "true"}},
				}
				if err := d.syncCron(path, manifest); err != nil {
					t.Fatal(err)
				}
				if got := time.Now().Unix() - start.Unix(); got != tc.wantSeconds {
					t.Fatalf("advanced %d seconds, want %d", got, tc.wantSeconds)
				}
				for name, offset := range map[string]time.Duration{dir: tc.directory, path: tc.file} {
					info, err := os.Stat(name)
					if err != nil || info.ModTime().Unix() == start.Add(offset).Unix() {
						t.Fatalf("unchanged cron timestamp for %s: %v", name, err)
					}
				}
				content, err := os.ReadFile(path)
				if err != nil || !strings.Contains(string(content), "* * * * * root ") {
					t.Fatalf("missing system schedule: %v", err)
				}
				if _, err := os.Stat(path + ".tmp"); !os.IsNotExist(err) {
					t.Fatalf("unexpected temporary file: %v", err)
				}
			})
		})
	}
}

func TestSystemCronTimestampAndRenameFailures(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "croncommander")
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	old := time.Unix(1, 0)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := checkCronTick(path, before); err == nil {
		t.Fatal("unchanged timestamp accepted")
	}
	if err := checkCronTick(path+".missing", before); err == nil {
		t.Fatal("missing publication accepted")
	}
	baseline := &driftBaseline{}
	d := daemon{executionMode: "system", state: agentState{DriftBaseline: baseline}}
	synctest.Test(t, func(t *testing.T) {
		err := d.syncCron(path, protocol.PollResponse{})
		if err == nil || !strings.Contains(err.Error(), "replace cron file") {
			t.Fatalf("unexpected rename result: %v", err)
		}
	})
	after, err := os.Stat(path)
	if err != nil || !os.SameFile(before, after) || d.state.DriftBaseline != baseline {
		t.Fatal("failed publication changed the original target or drift baseline")
	}
	if _, err := os.Stat(path + ".tmp"); !os.IsNotExist(err) {
		t.Fatalf("temporary file not cleaned up: %v", err)
	}
}

func TestGenerateCronContent_Sanitization(t *testing.T) {
	jobs := []protocol.JobDefinition{
		{
			JobID:          "safe-job",
			CronExpression: "*/5 * * * *",
			Command:        "echo safe",
		},
		{
			JobID:          "malicious-job-newline",
			CronExpression: "* * * * *",
			Command:        "echo hello\n* * * * * root echo 'pwned'",
		},
		{
			JobID:          "malicious-job-cron-newline",
			CronExpression: "* * * * *\n* * * * * root echo 'pwned'",
			Command:        "echo hello",
		},
		{
			JobID:          "malicious-job-id-newline",
			CronExpression: "* * * * *",
			Command:        "echo hello",
		},
	}
	jobs[3].JobID = "job\nid"

	content := generateCronContent(jobs, false)
	output := string(content)

	// The malicious jobs should be skipped.
	if strings.Contains(output, "pwned") {
		t.Errorf("Vulnerability found: Output contains injected content 'pwned'")
	}

	// Check that we have the safe job
	if !strings.Contains(output, "safe-job") {
		t.Errorf("Expected safe job to be present")
	}

	// Check for the split line from malicious-job-newline
	if strings.Contains(output, "root echo 'pwned'") {
		t.Errorf("Vulnerability found: Injected root command found")
	}

	// Check for newline in Job ID
	if strings.Contains(output, "job\nid") {
		t.Errorf("Vulnerability found: Job ID newline preserved")
	}
}

func TestGenerateCronContent_CommandInjection(t *testing.T) {
	jobs := []protocol.JobDefinition{
		{
			JobID:          "injection-test",
			CronExpression: "* * * * *",
			Command:        "echo hello; echo pwned",
		},
		{
			JobID:          "id-injection; rm -rf /",
			CronExpression: "* * * * *",
			Command:        "echo safe",
		},
	}

	content := generateCronContent(jobs, false)
	output := string(content)

	// Expected output for command injection:
	// ... --job-id 'injection-test' -- /bin/sh -c 'echo hello; echo pwned'
	expectedCmd := " /bin/sh -c 'echo hello; echo pwned'"
	if !strings.Contains(output, expectedCmd) {
		t.Errorf("Security fix missing: Command should be wrapped in /bin/sh -c and quoted. Got: %s", output)
	}

	// Expected output for ID injection:
	// ... --job-id 'id-injection; rm -rf /' -- ...
	// Just check that it is quoted
	expectedID := "'id-injection; rm -rf /'"
	if !strings.Contains(output, expectedID) {
		t.Errorf("Security fix missing: Job ID should be quoted. Got: %s", output)
	}

	// Ensure no raw injection
	if strings.Contains(output, " --job-id id-injection; rm -rf /") {
		t.Errorf("Vulnerability found: Job ID injection possible")
	}
}

func TestGenerateCronContentCarriesSpoolBounds(t *testing.T) {
	content := generateCronContentWithPolicy(
		[]protocol.JobDefinition{{
			JobID:          "bounded-job",
			CronExpression: "0 * * * *",
			Command:        "true",
		}},
		false,
		"/var/lib/croncommander/spool",
		spoolPolicy{maxBytes: 4096, maxRecords: 12, retention: 6 * time.Hour},
	)
	output := string(content)
	for _, expected := range []string{
		"--spool-max-bytes 4096",
		"--spool-max-records 12",
		"--spool-retention '6h0m0s'",
	} {
		if !strings.Contains(output, expected) {
			t.Fatalf("generated cron omitted %q: %s", expected, output)
		}
	}
}
