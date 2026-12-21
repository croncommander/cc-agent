package cmd

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/croncommander/cc-agent/internal/protocol"
)

func testCronRequest() userCronRequest {
	return userCronRequest{
		Action: "publish", MaxBytes: 12000, MaxRecords: 32, Retention: 2 * time.Hour, SuppressOutput: true,
		Jobs: []protocol.JobDefinition{{
			JobID: "96301945-fb3f-4e8d-a962-f30f7480915e", CronExpression: "*/15 * * * MON-FRI", Command: "printf 'private-job'",
		}},
	}
}

// Use a real local socket with a fake crontab backend. No host jobs are touched.
func exchangeCron(t *testing.T, data []byte, expectedUID uint32, run userCronRunner) ([]byte, error) {
	t.Helper()
	address := &net.UnixAddr{Name: filepath.Join(t.TempDir(), "c"), Net: "unix"}
	listener, err := net.ListenUnix("unix", address)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	client, err := net.DialUnix("unix", nil, address)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	server, err := listener.AcceptUnix()
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		defer server.Close()
		done <- serveUserCron(server, expectedUID, run)
	}()
	if err := client.SetDeadline(time.Now().Add(4 * time.Second)); err != nil {
		t.Fatal(err)
	}
	_, _ = client.Write(data)
	_ = client.CloseWrite()
	output, _ := io.ReadAll(client)
	return output, <-done
}

func TestUserCronPeerAndFixedWrapper(t *testing.T) {
	req := testCronRequest()
	data, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	var saved []byte
	run := func(content []byte) ([]byte, error) {
		if content == nil {
			return saved, nil
		}
		saved = content
		return nil, nil
	}
	uid := uint32(os.Getuid())
	response, err := exchangeCron(t, data, uid+1, run)
	if !errors.Is(err, errUserCron) || len(response) != 0 || saved != nil {
		t.Fatal("wrong UID was accepted")
	}
	response, err = exchangeCron(t, data, uid, run)
	if err != nil || strings.TrimSpace(string(response)) != `{"ok":true}` {
		t.Fatalf("publish response: %q, %v", response, err)
	}
	for _, part := range []string{"# CronCommander managed cron jobs", "*/15 * * * MON-FRI ", " exec --job-id ", userCronSpool, "--spool-max-bytes 12000 --spool-max-records 32", "--no-output -- /bin/sh -c ", "private-job"} {
		if !bytes.Contains(saved, []byte(part)) {
			t.Errorf("wrapper missing %q", part)
		}
	}
	response, err = exchangeCron(t, []byte(`{"action":"list"}`), uid, run)
	var listed userCronResult
	if err != nil || json.Unmarshal(response, &listed) != nil || !listed.OK || !bytes.Equal(saved, listed.Entries) {
		t.Fatal("list failed")
	}
}

func TestUserCronDeniesOtherTargetsAndMalformedData(t *testing.T) {
	bad := [][]byte{
		[]byte(`{"action":"list","user":"root"}`),
		[]byte(`{"action":"list","jobs":[]}`),
		[]byte(`{"action":"list","file":"/etc/crontab"}`),
		[]byte(`{"action":"list"}{"action":"list"}`),
		[]byte(`{"action":"publish"}`),
		[]byte(`{"action":"clear"}`),
		bytes.Repeat([]byte("X"), userCronLimit+1),
	}
	for _, change := range []func(*userCronRequest){
		func(r *userCronRequest) { r.Jobs[0].CronExpression = "@reboot" },
		func(r *userCronRequest) { r.Jobs[0].CronExpression = "0 * * * * root" },
		func(r *userCronRequest) { r.Jobs[0].CronExpression = "0 * * * *\n" },
		func(r *userCronRequest) { r.Jobs[0].JobID = "private-job" },
		func(r *userCronRequest) { r.Jobs[0].Command = "x\r\nMAILTO=private" },
		func(r *userCronRequest) { r.Jobs[0].Command = strings.Repeat("x", maxCronCommand+1) },
		func(r *userCronRequest) { r.Jobs = append(r.Jobs, r.Jobs[0]) },
		func(r *userCronRequest) { r.MaxRecords = -1 },
		func(r *userCronRequest) { r.Jobs = make([]protocol.JobDefinition, maxDiscoveryJobs+1) },
	} {
		req := testCronRequest()
		change(&req)
		data, err := json.Marshal(req)
		if err != nil {
			t.Fatal(err)
		}
		bad = append(bad, data)
	}
	for i, data := range bad {
		run := func([]byte) ([]byte, error) { t.Errorf("invoked crontab for request %d", i); return nil, nil }
		response, err := exchangeCron(t, data, uint32(os.Getuid()), run)
		if !errors.Is(err, errUserCron) || len(response) != 0 {
			t.Fatalf("accepted request %d", i)
		}
	}
}

func TestUserCronPreservesUnmanagedJobsAndRedactsFailures(t *testing.T) {
	req := testCronRequest()
	data, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	for _, previous := range [][]byte{[]byte("0 * * * * manual-private-job\n"), nil} {
		run := func(input []byte) ([]byte, error) {
			if input == nil {
				return previous, nil
			}
			if previous != nil {
				t.Error("replaced unmanaged crontab")
			}
			return nil, errors.New("private-job command rejected")
		}
		response, err := exchangeCron(t, data, uint32(os.Getuid()), run)
		if !errors.Is(err, errUserCron) || len(response) != 0 {
			t.Fatal("failure disclosed details or was not propagated")
		}
	}
	t.Setenv("CC_USER_CRON_SOCKET", filepath.Join(t.TempDir(), "other"))
	d := &daemon{spoolDir: userCronSpool}
	if !errors.Is(d.syncUserCron(req.Jobs), errUserCron) {
		t.Fatal("socket failure must not fall back")
	}
	if _, err := defaultDiscoveryScanner().listCrontab(); !errors.Is(err, errUserCron) {
		t.Fatal("list failure must not fall back")
	}
}

func TestMonitorScansOnlyReadableSources(t *testing.T) {
	dir := t.TempDir()
	scanner := discoveryScanner{
		executionMode: "monitor", systemCrontab: filepath.Join(dir, "missing"), cronDir: dir,
		listCrontab: func() ([]byte, error) { return []byte("0 * * * * excluded\n"), os.ErrPermission },
		currentUser: func() string { return "cc-agent-user" },
	}
	if _, _, err := scanner.scan(); err == nil {
		t.Fatal("no readable source silently reported as empty")
	}
	for _, name := range []string{"regular", "backup.bak", "croncommander"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("0 * * * * root /bin/date\n0 * * * * /bad/command --foo\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(filepath.Join(dir, "regular"), filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	jobs, _, err := scanner.scan()
	if err != nil || len(jobs) != 1 || jobs[0].RunAsUser != "root" || jobs[0].Command != "/bin/date" {
		t.Fatalf("unexpected monitor inventory: %v, %v", jobs, err)
	}
	scanner.executionMode = "user"
	if _, _, err := scanner.scan(); !errors.Is(err, os.ErrPermission) {
		t.Error("regular mode silently skipped crontab errors")
	}
}
