package cmd

import (
	"bytes"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/croncommander/cc-agent/internal/protocol"
)

func TestExecutionLogKeepsAuditMetadataWithoutCommandOrOutput(t *testing.T) {
	var logs bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&logs)
	defer log.SetOutput(previous)
	report := protocol.ExecutionReportPayload{
		JobID: "scheduled-job", ExecutingUser: "agent", ExecutingUID: 123, ExitCode: 9,
		Command: "echo private-command", Stdout: "private-output", Stderr: "private-error",
	}
	logExecution(report)
	line := logs.String()
	for _, field := range []string{"scheduled-job", "agent", "uid=123", "exit=9"} {
		if !strings.Contains(line, field) {
			t.Fatalf("local audit metadata missing: %s", field)
		}
	}
	if strings.Contains(line, "private-") {
		t.Fatal("execution details leaked into local logs")
	}
}

func TestGatewayErrorsRetainOnlyStatusAndContext(t *testing.T) {
	for _, status := range []int{http.StatusUnauthorized, http.StatusConflict, http.StatusServiceUnavailable} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "private-response\nprivate-command", status)
		}))
		d := &daemon{serverURL: server.URL, httpClient: newHTTPClient(), apiKey: "test-key", stateFile: filepath.Join(t.TempDir(), "state.json")}
		err := d.register()
		server.Close()
		if statusCode(err) != status || !strings.Contains(err.Error(), "registration failed: gateway returned HTTP") {
			t.Fatal("registration error lost its HTTP status or operation")
		}
		if strings.Contains(err.Error(), "private-") {
			t.Fatal("raw gateway response propagated to diagnostics")
		}
	}
}

func TestInvalidConfigurationDoesNotEchoInput(t *testing.T) {
	_, yamlErr := decodeConfig([]byte("drift_enabled: private-value\n"))
	_, urlErr := normalizeServerURL("https://private-value@example.test/%", false)
	for _, err := range []error{yamlErr, urlErr} {
		if err == nil || strings.Contains(err.Error(), "private") {
			t.Fatal("invalid configuration must fail without including values in diagnostics")
		}
	}
}

func TestCrontabErrorsDoNotIncludeLocalDiagnostics(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	script := []byte("#!/bin/sh\nprintf 'private-command\\n' >&2\nexit 1\n")
	if err := os.WriteFile(filepath.Join(dir, "crontab"), script, 0700); err != nil {
		t.Fatal(err)
	}
	_, listErr := defaultDiscoveryScanner().listCrontab()
	updateErr := (&daemon{}).syncUserCron(nil)
	for _, err := range []error{listErr, updateErr} {
		if err == nil || strings.Contains(err.Error(), "private-") || !strings.Contains(err.Error(), "exit status 1") {
			t.Fatal("crontab errors must retain the exit status without exposing local content")
		}
	}
}
