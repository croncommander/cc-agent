package cmd

import (
	"encoding/json"
	"fmt"
	"log"
	"net"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strings"
	"time"

	"github.com/croncommander/cc-agent/internal/protocol"
	"github.com/spf13/cobra"
)

var (
	execJobID           string
	execSocketPath      string
	execSpoolDir        string
	execSpoolMaxBytes   int64
	execSpoolMaxRecords int
	execSpoolRetention  time.Duration
	execNoOutput        bool
)

var execCmd = &cobra.Command{
	Use:   "exec [flags] -- command [args...]",
	Short: "Execute a command and report results",
	Long: `Execute a command, capture its output and timing, then report the results
to the daemon process via Unix socket.

This command is designed to be called from cron, not by humans directly.

Example:
  cc-agent exec --job-id abc123 --socket-path /var/lib/croncommander/cc-agent.sock -- /path/to/script.sh arg1 arg2`,
	Run:                runExec,
	DisableFlagParsing: false,
}

func init() {
	rootCmd.AddCommand(execCmd)
	execCmd.Flags().BoolVar(&execNoOutput, "no-output", false, "Discard stdout and stderr without capturing them")
	execCmd.Flags().StringVarP(&execJobID, "job-id", "j", "", "Job ID for this execution")
	execCmd.Flags().StringVar(&execSocketPath, "socket-path", "", "Path to daemon socket")
	execCmd.Flags().StringVar(&execSpoolDir, "spool-dir", "", "Fallback report spool directory")
	execCmd.Flags().Int64Var(&execSpoolMaxBytes, "spool-max-bytes", defaultSpoolMaxBytes, "Maximum bytes retained in the fallback report spool")
	execCmd.Flags().IntVar(&execSpoolMaxRecords, "spool-max-records", defaultSpoolMaxRecords, "Maximum reports retained in the fallback report spool")
	execCmd.Flags().DurationVar(&execSpoolRetention, "spool-retention", defaultSpoolRetention, "Maximum age of fallback reports")
}

func runExec(cmd *cobra.Command, args []string) {
	// Find the command after "--"
	commandArgs := args
	if len(commandArgs) == 0 {
		fmt.Fprintln(os.Stderr, "Error: No command specified")
		os.Exit(1)
	}

	// SECURITY: Collect execution context for audit logging
	executingUID := os.Geteuid()
	executingUser := "unknown"
	var securityWarning string

	currentUser, err := user.Current()
	if err == nil {
		executingUser = currentUser.Username
	}

	// SECURITY: Warn if running as root, but allow it for System Mode.
	// In System Mode, jobs may legitimately run as root.
	if executingUID == 0 {
		securityWarning = "Running as root (UID 0). Ensure this is intentional (System Mode)."
		log.Printf("Warning: %s", securityWarning)
	}

	// SECURITY: Warn if not running as an expected user.
	// Configurable pool allows flexibility for different deployment environments.
	allowedUsers := []string{"cc-agent-user", "root"}
	isAllowedUser := false
	for _, u := range allowedUsers {
		if executingUser == u {
			isAllowedUser = true
			break
		}
	}
	if !isAllowedUser {
		msg := fmt.Sprintf("Running as unexpected user '%s' (expected one of: %v)", executingUser, allowedUsers)
		if securityWarning != "" {
			securityWarning += " | " + msg
		} else {
			securityWarning = msg
		}
		log.Printf("Warning: %s", msg)
	}

	// SECURITY: Set PR_SET_NO_NEW_PRIVS to prevent privilege escalation via setuid binaries.
	// This is Linux-specific (kernel 3.5+); silently skip on other platforms.
	setNoNewPrivs()

	// SECURITY: Prepare minimal execution environment.
	// Do not inherit arbitrary environment variables from parent process.
	// This limits what an attacker can exploit via environment manipulation.
	minimalEnv := []string{
		"PATH=/usr/bin:/bin",
		"HOME=/var/lib/croncommander",
		"LANG=C.UTF-8",
		"LC_ALL=C.UTF-8",
	}

	// SECURITY: Use a controlled working directory.
	// Jobs execute in a known location with restrictive permissions.
	workDir := "/var/lib/croncommander"

	// Execute the command
	startTime := time.Now()

	var stdout, stderr *limitedBuffer
	execCmd := exec.Command(commandArgs[0], commandArgs[1:]...)
	if !execNoOutput {
		stdout, stderr = newLimitedBuffer(), newLimitedBuffer()
		execCmd.Stdout = stdout
		execCmd.Stderr = stderr
	}
	execCmd.Env = minimalEnv
	execCmd.Dir = workDir

	err = execCmd.Run()

	duration := time.Since(startTime)
	exitCode := 0

	if err != nil {
		if exitError, ok := err.(*exec.ExitError); ok {
			exitCode = exitError.ExitCode()
		} else {
			exitCode = 1
			if !execNoOutput {
				stderr.WriteString(fmt.Sprintf("\nExecution error: %v", err))
			}
		}
	}

	// Preserve the command and bounded output in the execution report only.
	report := protocol.ExecutionReportPayload{
		JobID:         execJobID,
		Command:       strings.Join(commandArgs, " "),
		ExitCode:      exitCode,
		ExecutingUID:  executingUID,
		ExecutingUser: executingUser,
		Warning:       securityWarning,
		StartTime:     startTime.Format(time.RFC3339),
		DurationMs:    int(duration.Milliseconds()),
	}

	if !execNoOutput {
		report.Stdout, report.Stderr = stdout.String(), stderr.String()
	}
	logExecution(report)

	eventID, idErr := newEventID()
	if idErr != nil {
		fmt.Fprintf(os.Stderr, "Warning: Failed to generate report event ID: %v\n", idErr)
	} else {
		record := protocol.LocalExecutionReport{EventID: eventID, Payload: report}
		if err := sendToDaemon(record); err != nil {
			spoolDir := execSpoolDir
			if spoolDir == "" {
				spoolDir = filepath.Join(filepath.Dir(effectiveSocketPath()), "spool")
			}
			policy := spoolPolicy{
				suppressOutput: execNoOutput,
				maxBytes:       execSpoolMaxBytes,
				maxRecords:     execSpoolMaxRecords,
				retention:      execSpoolRetention,
			}
			if spoolErr := writeSpoolRecordWithPolicy(spoolDir, record, policy); spoolErr != nil {
				fmt.Fprintf(os.Stderr,
					"Warning: Failed to send report to daemon (%v) and failed to spool it (%v)\n",
					err, spoolErr)
			} else {
				fmt.Fprintf(os.Stderr,
					"Warning: Daemon unavailable; execution report %s was spooled locally\n",
					eventID)
			}
		}
	}

	// Exit with the same code as the wrapped command
	os.Exit(exitCode)
}

// Cron may forward stderr to a local mailbox. Keep commands and output out of it.
func logExecution(report protocol.ExecutionReportPayload) {
	log.Printf("Job executed: job=%q user=%q uid=%d exit=%d",
		report.JobID, report.ExecutingUser, report.ExecutingUID, report.ExitCode)
}

func effectiveSocketPath() string {
	if execSocketPath != "" {
		return execSocketPath
	}
	return socketPath
}

func sendToDaemon(report protocol.LocalExecutionReport) error {
	path := effectiveSocketPath()
	conn, err := net.Dial("unix", path)
	if err != nil {
		return fmt.Errorf("failed to connect to daemon socket: %w", err)
	}
	defer conn.Close()

	// SECURITY: Verify that we connected to the correct socket peer.
	// This prevents Information Disclosure if an attacker pre-creates the socket
	// in a shared directory (like /tmp).
	if unixConn, ok := conn.(*net.UnixConn); ok {
		if err := verifySocketPeer(unixConn); err != nil {
			return fmt.Errorf("socket security verification failed: %w", err)
		}
	}

	// Set write deadline
	if err := conn.SetWriteDeadline(time.Now().Add(5 * time.Second)); err != nil {
		return fmt.Errorf("failed to set daemon write deadline: %w", err)
	}

	encoder := json.NewEncoder(conn)
	if err := encoder.Encode(report); err != nil {
		return fmt.Errorf("failed to send report: %w", err)
	}

	if err := conn.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
		return fmt.Errorf("failed to set daemon read deadline: %w", err)
	}
	var acknowledgement protocol.LocalReportAck
	if err := json.NewDecoder(conn).Decode(&acknowledgement); err != nil {
		return fmt.Errorf("failed to read daemon acknowledgement: %w", err)
	}
	if !acknowledgement.Accepted {
		return fmt.Errorf("daemon rejected report: %s", acknowledgement.Error)
	}

	return nil
}
