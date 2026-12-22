package cmd

import (
	"bytes"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/croncommander/cc-agent/internal/protocol"
)

func TestInspectLocalScheduleShowsOnlyAnIsolatedTimeChange(t *testing.T) {
	d, path, poll := driftFixture(t)
	d.localCheck = true
	poll.Jobs = []protocol.JobDefinition{
		{JobID: testObservationID, CronExpression: "5 2 * * *", Command: "echo 'secret-01'"},
		{JobID: testJobID, CronExpression: "0 2 * * *", Command: "echo 'secret-02'"},
	}
	if err := d.syncCron(path, poll); err != nil {
		t.Fatal(err)
	}
	clean := readFixture(t, path)
	changed := bytes.Replace(clean, []byte("0 2 * * *"), []byte("15 4 * * 1-5"), 1)
	review := scheduleReview{jobID: testJobID, expected: "0 2 * * *"}
	if got := d.inspectLocalSchedule(path, "", nil, &review); got != localMatch {
		t.Fatal(got)
	}
	if err := os.WriteFile(path, changed, 0600); err != nil {
		t.Fatal(err)
	}
	if got := d.checkLocalSchedule(path, "", nil); got != localChanged {
		t.Fatal("daemon diagnostics changed")
	}
	result := d.inspectLocalSchedule(path, "", nil, &review)
	if !strings.Contains(result, "Only the schedule text differs") || !strings.Contains(result, "Last published    0 2 * * *") ||
		!strings.Contains(result, "Found on server   15 4 * * 1-5") || strings.Contains(result, "secret") ||
		strings.Contains(result, testObservationID) || !bytes.Equal(readFixture(t, path), changed) {
		t.Fatal("expected a safe single-job comparison without a write")
	}
	for name, pair := range map[string]scheduleReview{
		"wrong job":         {testObservationID, "0 2 * * *"},
		"outdated schedule": {testJobID, "0 1 * * *"},
	} {
		if got := d.inspectLocalSchedule(path, "", nil, &pair); got != otherDifference {
			t.Fatal(name)
		}
	}
	for _, edit := range [][2]string{
		{"secret-01", "sensitive"}, {"secret-02", "sensitive"}, {" root ", " other "},
		{"SHELL=", "OTHER="}, {"# CronCommander", "# Changed"},
		{"15 4 * * 1-5", "15 4 * * 1-5\n@daily secret"},
		{"15 4 * * 1-5", "15 4 * * \x1b[31m"}, {"15 4 * * 1-5", "15 4 * * <secret>"},
		{"15 4 * * 1-5", "15 4 * * FRI"}, {"5 2 * * *", "10 2 * * *"},
		{testObservationID, testJobID}, {testJobID, testObservationID},
	} {
		data := bytes.Replace(changed, []byte(edit[0]), []byte(edit[1]), 1)
		if bytes.Equal(data, changed) {
			t.Fatal("broken fixture")
		}
		if got := review.compare(d.state.LocalSchedule, data); got != otherDifference {
			t.Fatal("unconfirmed or unsafe comparison")
		}
	}
	d.state.ManifestVersion = "later"
	if got := d.inspectLocalSchedule(path, "", nil, &review); got != localUnprepared {
		t.Fatal("stale comparison")
	}
}

func TestInspectUserScheduleReadsOnceWithoutAnyGatewayOptIn(t *testing.T) {
	t.Setenv("CC_USER_CRON_SOCKET", userCronSocket)
	d := &daemon{executionMode: "user", localCheck: true, state: agentState{AgentID: testAgentID, ManifestVersion: "user-current"}}
	clean := generateCronContent([]protocol.JobDefinition{{JobID: testJobID, CronExpression: "*/10 * * * *", Command: "echo user-secret"}}, false)
	d.rememberSchedule("user-current", clean)
	data := bytes.Replace(clean, []byte("*/10 * * * *"), []byte("15,30 * * * 1-5"), 1)
	count := 0
	list := func(string) ([]byte, error) { count++; return data, nil }
	review := scheduleReview{testJobID, "*/10 * * * *"}
	got := d.inspectLocalSchedule("", userCronSocket, list, &review)
	if count != 1 || !strings.Contains(got, "15,30 * * * 1-5") || strings.Contains(got, "user-secret") || d.observationProtocol() != 0 {
		t.Fatal("unexpected observation or disclosure")
	}
	if d.inspectLocalSchedule("", userCronSocket, func(string) ([]byte, error) { return nil, errors.New("secret") }, &review) != localUnknown {
		t.Fatal("failed read exposed details")
	}
	d.executionMode = "monitor"
	if d.inspectLocalSchedule("", userCronSocket, list, &review) != localInactive || count != 1 {
		t.Fatal("inspected monitor")
	}
}

func TestScheduleReviewRejectsNonNumericOrUnpairedFields(t *testing.T) {
	for _, p := range []scheduleReview{
		{}, {testJobID, ""}, {"", "0 2 * * *"}, {"bad\njob", "0 2 * * *"}, {testJobID, "0 2 * *"},
		{testJobID, "0 2 * * *\n"}, {testJobID, "0 2 * ' *"}, {testJobID, "0 2 * * MON"},
		{testJobID, strings.Repeat("3", 256) + " * * * *"}, {testJobID, "0 2 * * * rm"},
	} {
		if p.valid() || p.compare(nil, nil) != badReviewArgs {
			t.Fatal("invalid arguments accepted")
		}
	}
}
