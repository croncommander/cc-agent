package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"os/user"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/croncommander/cc-agent/internal/protocol"
	"github.com/spf13/cobra"
)

const (
	userCronSocket = "/run/cc-agent-cron.sock"
	userCronSpool  = "/var/lib/croncommander/spool"
	userCronLimit  = 2 * maxCronFileSize
	userCronWait   = 15 * time.Second
)

var errUserCron = errors.New("user crontab service unavailable or request rejected")

// Only systemd starts this one-request process. Its primary group lets the
// distribution crontab utility work under NoNewPrivileges. The daemon itself
// never joins that group and never sees the writable system spool.
func init() {
	rootCmd.AddCommand(&cobra.Command{
		Use: "user-cron", Hidden: true, Args: cobra.NoArgs, SilenceUsage: true,
		RunE: func(_ *cobra.Command, _ []string) error {
			uid, err := cronAccount()
			if err != nil {
				return err
			}
			group, err := user.LookupGroup("crontab")
			if err != nil || group.Gid != strconv.Itoa(os.Getegid()) || os.Getegid() == 0 {
				return errUserCron
			}
			conn, err := net.FileConn(os.Stdin)
			if err != nil {
				return errUserCron
			}
			defer conn.Close()
			socket, ok := conn.(*net.UnixConn)
			if !ok {
				return errUserCron
			}
			return serveUserCron(socket, uid, runUserCron)
		},
	}, &cobra.Command{
		Use: "user-cron-check", Hidden: true, Args: cobra.NoArgs, SilenceUsage: true,
		RunE: func(_ *cobra.Command, _ []string) error {
			_, err := listUserCron(os.Getenv("CC_USER_CRON_SOCKET"))
			return err
		},
	})
}

func cronAccount() (uint32, error) {
	account, err := user.Lookup("cc-agent-user")
	uid := os.Geteuid()
	if err != nil || uid == 0 || os.Getuid() != uid || account.Uid != strconv.Itoa(uid) {
		return 0, errUserCron
	}
	return uint32(uid), nil
}

func peerIs(conn *net.UnixConn, uid uint32) bool {
	raw, err := conn.SyscallConn()
	if err != nil {
		return false
	}
	match := false
	err = raw.Control(func(fd uintptr) {
		cred, err := syscall.GetsockoptUcred(int(fd), syscall.SOL_SOCKET, syscall.SO_PEERCRED)
		match = err == nil && cred.Uid == uid
	})
	return err == nil && match
}

// No caller-supplied paths, usernames, environment, arguments or crontab text.
type userCronRequest struct {
	Action         string                   `json:"action"`
	Jobs           []protocol.JobDefinition `json:"jobs,omitempty"`
	MaxBytes       int64                    `json:"maxBytes,omitempty"`
	MaxRecords     int                      `json:"maxRecords,omitempty"`
	Retention      time.Duration            `json:"retention,omitempty"`
	SuppressOutput bool                     `json:"suppressOutput,omitempty"`
}

type userCronResult struct {
	OK      bool   `json:"ok"`
	Entries []byte `json:"entries,omitempty"`
}

func publishUserCron(path string, jobs []protocol.JobDefinition, spool string, policy spoolPolicy) error {
	if spool != userCronSpool || len(jobs) > maxDiscoveryJobs {
		return errUserCron
	}
	policy = policy.normalized()
	_, err := requestUserCron(path, userCronRequest{
		Action: "publish", Jobs: jobs, MaxBytes: policy.maxBytes, MaxRecords: policy.maxRecords,
		Retention: policy.retention, SuppressOutput: policy.suppressOutput,
	})
	return err
}

func listUserCron(path string) ([]byte, error) {
	return requestUserCron(path, userCronRequest{Action: "list"})
}

func requestUserCron(path string, req userCronRequest) ([]byte, error) {
	if path != userCronSocket {
		return nil, errUserCron
	}
	if _, err := cronAccount(); err != nil {
		return nil, err
	}
	info, err := os.Lstat(path)
	if err != nil || info.Mode()&os.ModeSocket == 0 || info.Mode().Perm() != 0660 {
		return nil, errUserCron
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stat.Uid != 0 || stat.Gid != uint32(os.Getegid()) {
		return nil, errUserCron
	}
	c, err := net.DialTimeout("unix", path, 2*time.Second)
	if err != nil {
		return nil, errUserCron
	}
	defer c.Close()
	// SO_PEERCRED identifies the root-owned systemd listener, not the
	// unprivileged process that subsequently services the accepted fd.
	conn, ok := c.(*net.UnixConn)
	if !ok || !peerIs(conn, 0) || conn.SetDeadline(time.Now().Add(userCronWait)) != nil {
		return nil, errUserCron
	}
	payload, err := json.Marshal(req)
	if err != nil || len(payload) > userCronLimit {
		return nil, errUserCron
	}
	if _, err := conn.Write(payload); err != nil || conn.CloseWrite() != nil {
		return nil, errUserCron
	}
	var result userCronResult
	if !decodeUserCron(conn, &result) || !result.OK || len(result.Entries) > maxCronFileSize {
		return nil, errUserCron
	}
	return result.Entries, nil
}

func decodeUserCron(r io.Reader, target any) bool {
	data, err := io.ReadAll(io.LimitReader(r, userCronLimit+1))
	if err != nil || len(data) > userCronLimit {
		return false
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	return decoder.Decode(target) == nil && decoder.Decode(new(any)) == io.EOF
}

type userCronRunner func(content []byte) ([]byte, error)

func serveUserCron(conn *net.UnixConn, uid uint32, run userCronRunner) error {
	if !peerIs(conn, uid) || conn.SetDeadline(time.Now().Add(userCronWait)) != nil {
		return errUserCron
	}
	var req userCronRequest
	if !decodeUserCron(conn, &req) {
		return errUserCron
	}
	var result userCronResult
	switch req.Action {
	case "list":
		if req.Jobs != nil || req.MaxBytes != 0 || req.MaxRecords != 0 || req.Retention != 0 || req.SuppressOutput {
			return errUserCron
		}
		entries, err := run(nil)
		if err != nil || len(entries) > maxCronFileSize {
			return errUserCron
		}
		result.Entries = entries
	case "publish":
		content, err := req.render()
		if err != nil {
			return errUserCron
		}
		previous, err := run(nil)
		if err != nil || len(bytes.TrimSpace(previous)) > 0 && !bytes.HasPrefix(previous, []byte("# CronCommander managed cron jobs\n# Do not edit this file manually\n")) {
			return errUserCron
		}
		if _, err := run(content); err != nil {
			return errUserCron
		}
	default:
		return errUserCron
	}
	result.OK = true
	if err := json.NewEncoder(conn).Encode(result); err != nil {
		return errUserCron
	}
	return conn.CloseWrite()
}

func (req userCronRequest) render() ([]byte, error) {
	policy := spoolPolicy{maxBytes: req.MaxBytes, maxRecords: req.MaxRecords, retention: req.Retention, suppressOutput: req.SuppressOutput}
	if len(req.Jobs) > maxDiscoveryJobs || policy.validate() != nil {
		return nil, errUserCron
	}
	ids := make(map[string]bool, len(req.Jobs))
	for _, job := range req.Jobs {
		fields := strings.Fields(job.CronExpression)
		if !validEventID(job.JobID) || ids[job.JobID] || len(job.CronExpression) > 256 ||
			!validCronFields(fields) || job.CronExpression != strings.Join(fields, " ") ||
			strings.TrimSpace(job.Command) == "" || len(job.Command) > maxCronCommand ||
			strings.ContainsAny(job.Command, "\r\n\x00") {
			return nil, errUserCron
		}
		ids[job.JobID] = true
	}
	content := generateCronContentWithPolicy(req.Jobs, false, userCronSpool, policy)
	if len(content) > maxCronFileSize {
		return nil, errUserCron
	}
	return content, nil
}

type cronBuffer struct {
	buffer bytes.Buffer
	limit  int
}

func (b *cronBuffer) Write(p []byte) (int, error) {
	if len(p) > b.limit-b.buffer.Len() {
		return 0, errUserCron
	}
	return b.buffer.Write(p)
}

func runUserCron(content []byte) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	arg := "-l"
	if content != nil {
		arg = "-"
	}
	command := exec.CommandContext(ctx, "/usr/bin/crontab", arg)
	command.Env = []string{"PATH=/usr/bin:/bin", "LC_ALL=C", "HOME=/var/lib/croncommander"}
	command.WaitDelay = time.Second
	if content != nil {
		command.Stdin = bytes.NewReader(content)
	}
	out, diagnostic := cronBuffer{limit: maxCronFileSize}, cronBuffer{limit: 4096}
	command.Stdout, command.Stderr = &out, &diagnostic
	if err := command.Run(); err != nil {
		if content == nil && command.ProcessState != nil && command.ProcessState.ExitCode() == 1 &&
			strings.TrimSpace(diagnostic.buffer.String()) == "no crontab for cc-agent-user" {
			return nil, nil
		}
		return nil, errUserCron
	}
	return out.buffer.Bytes(), nil
}
