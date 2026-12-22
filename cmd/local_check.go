package cmd

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"github.com/spf13/cobra"
)

// This is a local check of the entire rendered file. It cannot grant write
// access, acknowledge an observation, or authorize a publication.
type scheduleSeal struct {
	Agent, Manifest, Mode string
	UID                   int
	Key, Digest           []byte
}

func (s scheduleSeal) digest(content []byte) []byte {
	mac := hmac.New(sha256.New, s.Key)
	fmt.Fprintf(mac, "cc-rendered-1\x00%s\x00%s\x00%s\x00%d\x00", s.Agent, s.Manifest, s.Mode, s.UID)
	mac.Write(content)
	return mac.Sum(nil)
}

func localMode(d *daemon, socket string) string {
	if runtime.GOOS != "linux" {
		return ""
	}
	if d.executionMode == "system" && d.isRoot {
		return "system"
	}
	if d.executionMode == "user" && !d.isRoot && socket == "/run/cc-agent-cron.sock" {
		return "user"
	}
	return ""
}

func (d *daemon) rememberSchedule(manifest string, content []byte) {
	d.state.LocalSchedule = nil
	if !d.localCheck || localMode(d, os.Getenv("CC_USER_CRON_SOCKET")) == "" ||
		manifest == "" || d.state.AgentID == "" || len(content) == 0 || len(content) > maxCronFileSize {
		return
	}
	s := &scheduleSeal{Agent: d.state.AgentID, Manifest: manifest, Mode: d.executionMode, UID: os.Geteuid(), Key: make([]byte, 32)}
	if _, err := rand.Read(s.Key); err != nil {
		return
	}
	s.Digest = s.digest(content)
	d.state.LocalSchedule = s
	d.lastCheck = time.Time{}
}

const (
	localMatch      = "The managed crontab matches the last schedule published by this agent."
	localChanged    = "The managed crontab differs from the last publication. Review Jobs at https://console.croncommander.com/. No local changes were made."
	localUnknown    = "Cannot check the managed crontab. Check file access and the local publisher."
	localUnprepared = "No trusted local reference. Enable local_schedule_check and wait for the next approved schedule publication."
	localInactive   = "Local checks require an opted-in Linux system agent or the dedicated systemd user publisher."
)

type cronList func(string) ([]byte, error)

func (d *daemon) checkLocalSchedule(path, socket string, list cronList) string {
	return d.inspectLocalSchedule(path, socket, list, nil)
}

func (d *daemon) inspectLocalSchedule(path, socket string, list cronList, review *scheduleReview) string {
	mode := localMode(d, socket)
	if !d.localCheck || mode == "" {
		return localInactive
	}
	s := d.state.LocalSchedule
	if s == nil || s.Agent == "" || s.Agent != d.state.AgentID || s.Manifest == "" || s.Manifest != d.state.ManifestVersion ||
		s.Mode != mode || s.UID != os.Geteuid() || len(s.Key) != 32 || len(s.Digest) != sha256.Size {
		return localUnprepared
	}
	var entries []byte
	if mode == "user" {
		content, err := list(socket)
		if err != nil || len(content) > maxCronFileSize {
			return localUnknown
		}
		entries = content
	} else {
		content, reason := readManagedFile(path)
		if reason != "" {
			return localUnknown
		}
		entries = content
	}
	if !hmac.Equal(s.Digest, s.digest(entries)) {
		if review != nil {
			return review.compare(s, entries)
		}
		return localChanged
	}
	return localMatch
}

func (d *daemon) observeLocalSchedule(now time.Time, path, socket string, list cronList) {
	if !d.localCheck || localMode(d, socket) == "" || (!d.lastCheck.IsZero() && now.Sub(d.lastCheck) < time.Minute) {
		return
	}
	d.lastCheck = now
	result := d.checkLocalSchedule(path, socket, list)
	if result != d.lastResult {
		log.Print(result)
		d.lastResult = result
	}
}

// Service mode records only fixed messages. A detected difference means the
// check completed, whereas a missing reference or failed read still fails.
func printLocalResult(out io.Writer, result string, logChange bool) error {
	if logChange && result != localMatch && result != localChanged {
		if result == localUnprepared || result == localInactive {
			return errors.New(result)
		}
		return errors.New(localUnknown)
	}
	if result != localMatch && !logChange {
		return errors.New(result)
	}
	_, err := fmt.Fprintln(out, result)
	return err
}

func init() {
	var logChange bool
	var path string
	var pair scheduleReview
	check := &cobra.Command{
		Use: "check-schedule", Short: "Compare the managed crontab to this agent's last publication without changing it",
		Args: cobra.NoArgs, SilenceUsage: true, SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			var review *scheduleReview
			if logChange && (cmd.Flags().Changed("job-id") || cmd.Flags().Changed("expected") || cmd.Flags().Changed("config")) {
				return errors.New("Service checks use the standard configuration without job details.")
			}
			if cmd.Flags().Changed("job-id") || cmd.Flags().Changed("expected") {
				if !pair.valid() {
					return errors.New(badReviewArgs)
				}
				review = &pair
			}
			conf, err := os.ReadFile(path)
			if err != nil {
				return errors.New("cannot read agent configuration")
			}
			config, err := decodeConfig(conf)
			if err != nil {
				return err
			}
			mode := config.ExecutionMode
			if mode == "" {
				mode = "user"
			}
			state := config.StateFile
			if state == "" {
				state = filepath.Join(filepath.Dir(path), "agent-state.json")
			}
			d := &daemon{stateFile: state, executionMode: mode, isRoot: os.Geteuid() == 0, localCheck: config.LocalCheck}
			const sock = "/run/cc-agent-cron.sock"
			if !d.localCheck || localMode(d, sock) == "" {
				return errors.New(localInactive)
			}
			if !trustedDriftState(state) || d.loadState() != nil {
				return errors.New(localUnprepared)
			}
			result := d.inspectLocalSchedule(cronFilePath, sock, listUserCron, review)
			return printLocalResult(cmd.OutOrStdout(), result, logChange)
		},
	}
	check.Flags().BoolVar(&logChange, "log-change", false, "Report a detected difference to the service log without job details")
	check.Flags().StringVarP(&path, "config", "c", "/etc/croncommander/config.yaml", "Path to config file")
	check.Flags().StringVar(&pair.jobID, "job-id", "", "Job to compare against --expected in memory")
	check.Flags().StringVar(&pair.expected, "expected", "", "Last published numeric five-field schedule for --job-id")
	rootCmd.AddCommand(check)
}
