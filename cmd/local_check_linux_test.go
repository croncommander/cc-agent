package cmd

import (
	"bytes"
	"errors"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/croncommander/cc-agent/internal/protocol"
)

func TestLocalScheduleSystemComparisonAndRecovery(t *testing.T) {
	d, path, poll := driftFixture(t)
	d.localCheck = true
	if d.checkLocalSchedule(path, "", nil) != localUnprepared {
		t.Fatal("learned from disk")
	}
	poll.Jobs = []protocol.JobDefinition{{JobID: testJobID, CronExpression: "0 * * * *", Command: "echo private-command"}}
	if err := d.syncCron(path, poll); err != nil {
		t.Fatal(err)
	}
	if err := d.saveState(); err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(readFixture(t, d.stateFile), []byte("private-command")) {
		t.Fatal("persisted raw command")
	}
	d.state = agentState{}
	if err := d.loadState(); err != nil {
		t.Fatal(err)
	}
	original := readFixture(t, path)
	if !bytes.Contains(original, []byte("https://console.croncommander.com/")) {
		t.Fatal("missing operator notice")
	}
	if d.checkLocalSchedule(path, "", nil) != localMatch {
		t.Fatal("missing match after restart")
	}
	var logs bytes.Buffer
	writer := log.Writer()
	defer log.SetOutput(writer)
	log.SetOutput(&logs)
	now := time.Now()
	for i, parts := range [][2]string{{"0 * * * *", "4 * * * *"}, {"private-command", "sensitive"}, {"SHELL=", "OTHER="}, {" root ", " other "}} {
		changed := bytes.Replace(original, []byte(parts[0]), []byte(parts[1]), 1)
		if err := os.WriteFile(path, changed, 0600); err != nil {
			t.Fatal(err)
		}
		d.observeLocalSchedule(now.Add(time.Duration(i)*time.Minute), path, "", nil)
		if !bytes.Equal(changed, readFixture(t, path)) || d.lastResult != localChanged {
			t.Fatalf("unreported or rewritten change %d", i)
		}
	}
	if strings.Count(logs.String(), localChanged) != 1 || strings.Contains(logs.String(), "private") || strings.Contains(logs.String(), "sensitive") {
		t.Fatal("repeated or sensitive diagnostic")
	}
	if err := os.WriteFile(path, original, 0600); err != nil {
		t.Fatal(err)
	}
	d.observeLocalSchedule(now.Add(5*time.Minute), path, "", nil)
	if d.lastResult != localMatch || !strings.Contains(logs.String(), localMatch) {
		t.Fatal("missing recovery")
	}
	d.state.ManifestVersion = "changed"
	if d.checkLocalSchedule(path, "", nil) != localUnprepared {
		t.Fatal("stale comparison")
	}
	d.state.ManifestVersion = poll.ManifestVersion
	if err := os.Chmod(path, 0666); err != nil {
		t.Fatal(err)
	}
	if d.checkLocalSchedule(path, "", nil) != localUnknown {
		t.Fatal("accepted unsafe source")
	}
	if err := os.Chmod(d.stateFile, 0644); err != nil {
		t.Fatal(err)
	}
	if d.loadState() != nil || d.state.LocalSchedule != nil {
		t.Fatal("trusted a permissive state file")
	}
}

func TestLocalScheduleUserPublisherReadOnlyAndBounded(t *testing.T) {
	t.Setenv("CC_USER_CRON_SOCKET", userCronSocket)
	conf, err := decodeConfig([]byte("local_schedule_check: true\n"))
	if err != nil || !conf.LocalCheck || conf.DriftEnabled {
		t.Fatal("config did not keep local and remote checks separate")
	}
	d := &daemon{executionMode: "user", localCheck: true, state: agentState{AgentID: testAgentID, ManifestVersion: "current"}}
	content := generateCronContent(nil, false)
	d.rememberSchedule("current", content)
	calls := 0
	list := func(path string) ([]byte, error) {
		if path != userCronSocket {
			t.Fatal("unexpected socket")
		}
		calls++
		return content, nil
	}
	if d.observationProtocol() != 0 {
		t.Fatal("the local check must never enable gateway reports")
	}
	now := time.Now()
	d.observeLocalSchedule(now, "", userCronSocket, list)
	d.observeLocalSchedule(now.Add(59*time.Second), "", userCronSocket, list)
	if calls != 1 || d.lastResult != localMatch {
		t.Fatal("publisher not checked or checked too frequently")
	}
	content = nil
	if d.checkLocalSchedule("", userCronSocket, list) != localChanged {
		t.Fatal("did not detect missing crontab")
	}
	if d.checkLocalSchedule("", userCronSocket, func(string) ([]byte, error) { return nil, errors.New("sensitive") }) != localUnknown {
		t.Fatal("unexpected read failure")
	}
	if d.checkLocalSchedule("", filepath.Join(t.TempDir(), "fake"), nil) != localInactive {
		t.Fatal("untrusted socket")
	}
	d.executionMode = "monitor"
	if d.checkLocalSchedule("", userCronSocket, nil) != localInactive {
		t.Fatal("checked monitor-only agent")
	}
	d.executionMode = "user"
	d.localCheck = false
	if d.checkLocalSchedule("", userCronSocket, nil) != localInactive {
		t.Fatal("checked without opt-in")
	}
	d.rememberSchedule("current", content)
	if d.state.LocalSchedule != nil {
		t.Fatal("retained stale reference")
	}
}

func TestLogChangeRequiresSuccessfulComparisonAndRedactsReview(t *testing.T) {
	for _, tc := range []struct {
		result    string
		logChange bool
		pass      bool
	}{
		{localMatch, true, true}, {localChanged, true, true}, {localMatch, false, true},
		{localChanged, false, false}, {localUnknown, true, false}, {localUnprepared, true, false},
		{localInactive, true, false}, {"sensitive example", true, false},
	} {
		var out bytes.Buffer
		err := printLocalResult(&out, tc.result, tc.logChange)
		if (err == nil) != tc.pass {
			t.Fatalf("unexpected result for %q", tc.result)
		}
		if tc.pass && out.String() != tc.result+"\n" {
			t.Fatal("missing comparison")
		}
		if !tc.pass && (out.Len() != 0 || strings.Contains(err.Error(), "sensitive")) {
			t.Fatal("unsafe diagnostic")
		}
	}
}

func TestPathUnitObservesDedicatedFileWithoutNewDaemonPrivileges(t *testing.T) {
	for _, tc := range []struct {
		file  string
		lines []string
	}{
		{"path", []string{"PathChanged=/var/spool/cron/crontabs/cc-agent-user", "TriggerLimitBurst=12", "Unit=cc-agent-schedule.service"}},
		{"service", []string{"Requires=cc-agent-cron.socket", "User=cc-agent-user", "Group=cc-agent-user",
			"ExecStart=/usr/local/bin/cc-agent check-schedule --log-change", "CapabilityBoundingSet=", "PrivateNetwork=yes",
			"RestrictAddressFamilies=AF_UNIX", "NoNewPrivileges=yes", "ProtectSystem=strict", "StandardOutput=journal",
			"InaccessiblePaths=-/var/spool/cron -/var/lib/croncommander/spool"}},
	} {
		raw, err := os.ReadFile("../packaging/systemd/cc-agent-schedule." + tc.file)
		if err != nil {
			t.Fatal(err)
		}
		text := string(raw)
		for _, line := range tc.lines {
			if !strings.Contains(text, "\n"+line+"\n") {
				t.Fatalf("unit missing %s", line)
			}
		}
		for _, bad := range []string{"ReadWritePaths=", "User=root", "Group=crontab", "StandardOutput=tty", "TTYPath=", "SupplementaryGroups=", "--expected", "--job-id"} {
			if strings.Contains(text, bad) {
				t.Fatalf("unit has %s", bad)
			}
		}
	}
}
