package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"
)

const (
	releaseRepo     = "croncommander/cc-agent"
	installedAgent  = "/usr/local/bin/cc-agent"
	attestCLI       = "/usr/bin/gh"
	systemctl       = "/usr/bin/systemctl"
	maxReleaseBytes = 64 << 20
	maxBundleBytes  = 2 << 20
)

func init() {
	var upgrade bool
	var target string
	rootCmd.Flags().BoolVar(&upgrade, "upgrade", false, "Install a signed newer release on this Linux systemd host")
	rootCmd.Flags().StringVar(&target, "to", "", "Exact stable version for --upgrade (default latest)")
	rootCmd.Args = cobra.NoArgs
	rootCmd.RunE = func(cmd *cobra.Command, args []string) error {
		if !upgrade {
			if cmd.Flags().Changed("to") {
				return errors.New("--to requires --upgrade")
			}
			return cmd.Help()
		}
		cmd.SilenceUsage = true
		cmd.SilenceErrors = true
		return manualUpgrade(cmd.OutOrStdout(), target)
	}
}

func releaseAsset(current, target string) (string, error) {
	old, next := versionParts(current), versionParts(target)
	if old == nil || next == nil || slices.Compare(next, old) <= 0 || next[0] != old[0] {
		return "", errors.New("choose a higher stable release in this major version")
	}
	switch runtime.GOARCH {
	case "amd64", "arm64", "386":
		return "cc-agent-" + strings.ReplaceAll(target, ".", "-") + "-linux-" + runtime.GOARCH, nil
	}
	return "", errors.New("no published Linux build for this architecture")
}

func releaseRedirect(r *http.Request, via []*http.Request) error {
	if len(via) > 2 || r.URL.Scheme != "https" || r.URL.User != nil ||
		(r.URL.Host != "release-assets.githubusercontent.com" && r.URL.Host != "objects.githubusercontent.com") {
		return errors.New("untrusted release redirect")
	}
	return nil
}

func downloadAsset(client *http.Client, raw string, w io.Writer, max int64) error {
	req, err := http.NewRequest(http.MethodGet, raw, nil)
	if err != nil {
		return errors.New("invalid release request")
	}
	req.Header.Set("User-Agent", "CronCommander-Agent-Updater")
	resp, err := client.Do(req)
	if err != nil {
		return errors.New("release download failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK || resp.ContentLength > max {
		return fmt.Errorf("release unavailable or oversized (HTTP %d)", resp.StatusCode)
	}
	n, err := io.Copy(w, io.LimitReader(resp.Body, max+1))
	if err != nil || n < 1 || n > max || (resp.ContentLength >= 0 && resp.ContentLength != n) {
		return errors.New("incomplete or oversized release")
	}
	return nil
}

func latestVersion(client *http.Client) (string, error) {
	var body strings.Builder
	if err := downloadAsset(client, "https://api.github.com/repos/"+releaseRepo+"/releases/latest", &body, 1<<20); err != nil {
		return "", err
	}
	var v struct {
		Tag        string `json:"tag_name"`
		Draft      bool   `json:"draft"`
		Prerelease bool   `json:"prerelease"`
	}
	if json.Unmarshal([]byte(body.String()), &v) != nil || v.Draft || v.Prerelease || !strings.HasPrefix(v.Tag, "v") || versionParts(v.Tag[1:]) == nil {
		return "", errors.New("unexpected release metadata")
	}
	return v.Tag[1:], nil
}

func fetchFile(client *http.Client, base, path string, limit int64) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := downloadAsset(client, base+url.PathEscape(filepath.Base(path)), f, limit); err != nil {
		return err
	}
	return f.Sync()
}

// Ignore user configuration, credentials, inherited command paths and hooks.
// The attestation bundle is verified by gh against its own trusted roots.
func child(ctx context.Context, dir, bin string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Dir = dir
	cmd.Env = []string{"PATH=/usr/bin:/bin", "LANG=C", "HOME=" + dir, "GH_CONFIG_DIR=" + dir + "/gh", "GH_NO_UPDATE_NOTIFIER=1", "GH_PROMPT_DISABLED=1", "SYSTEMD_PAGER=cat"}
	return cmd
}

func attestationArgs(path, bundle, tag string) []string {
	return []string{"attestation", "verify", path, "--bundle", bundle, "--hostname", "github.com", "--repo", releaseRepo,
		"--signer-workflow", releaseRepo + "/.github/workflows/release.yml", "--source-ref", "refs/tags/v" + tag,
		"--deny-self-hosted-runners", "--predicate-type", "https://slsa.dev/provenance/v1"}
}

func verifyRelease(path, bundle, target string) error {
	dir := filepath.Dir(path)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	if child(ctx, dir, attestCLI, attestationArgs(path, bundle, target)...).Run() != nil {
		return errors.New("release signature or provenance could not be verified")
	}
	if err := os.Chmod(path, 0755); err != nil {
		return err
	}
	out, err := child(ctx, dir, path, "--version").Output()
	if err != nil || strings.TrimSpace(string(out)) != "cc-agent version "+target {
		return errors.New("signed binary did not report the requested version")
	}
	return nil
}

func trustedRootFile(path string) bool {
	if !filepath.IsAbs(path) || path != filepath.Clean(path) {
		return false
	}
	for name := path; ; name = filepath.Dir(name) {
		f, err := os.Lstat(name)
		if err != nil || f.Sys().(*syscall.Stat_t).Uid != 0 || f.Mode()&0022 != 0 || f.Mode()&(os.ModeSetuid|os.ModeSetgid) != 0 {
			return false
		}
		if name == path {
			if path == installedAgent && f.Mode().Perm() != 0755 {
				return false
			}
			if !f.Mode().IsRegular() || f.Mode().Perm()&0100 == 0 || f.Sys().(*syscall.Stat_t).Nlink != 1 {
				return false
			}
		} else if !f.IsDir() {
			return false
		}
		if name == "/" {
			return true
		}
	}
}

// Require systemd to be running the expected inode, not just an active unit.
func runningPID(ctx context.Context, installed string) (int, bool) {
	out, err := child(ctx, "/", systemctl, "show", "--property=MainPID", "--value", "cc-agent.service").Output()
	pid, parseErr := strconv.Atoi(strings.TrimSpace(string(out)))
	if err != nil || parseErr != nil || pid < 2 {
		return 0, false
	}
	active, err := os.Stat(fmt.Sprintf("/proc/%d/exe", pid))
	if err != nil {
		return pid, false
	}
	wanted, err := os.Stat(installed)
	return pid, err == nil && os.SameFile(wanted, active)
}

// A Type=simple unit may return from systemctl restart after fork and
// before exec. Wait only for that same PID to assume the expected inode.
// Never accept a service manager respawn as a successful first start.
func startedPID(ctx context.Context, sample func() (int, bool), interval time.Duration) (int, bool) {
	pid, matched := sample()
	if pid < 2 {
		return 0, false
	}
	for !matched {
		select {
		case <-ctx.Done():
			return 0, false
		case <-time.After(interval):
		}
		next, ok := sample()
		if next != pid || ctx.Err() != nil {
			return 0, false
		}
		matched = ok
	}
	return pid, ctx.Err() == nil
}

func restartHealthy(installed string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 75*time.Second)
	defer cancel()
	if child(ctx, "/", systemctl, "restart", "cc-agent.service").Run() != nil {
		return false
	}
	startup, stop := context.WithTimeout(ctx, 3*time.Second)
	pid, ok := startedPID(startup, func() (int, bool) { return runningPID(startup, installed) }, 100*time.Millisecond)
	stop()
	if !ok {
		return false
	}
	for range 12 {
		time.Sleep(3 * time.Second)
		next, ok := runningPID(ctx, installed)
		if !ok || pid != next {
			return false
		}
	}
	return child(ctx, "/", systemctl, "is-active", "--quiet", "cc-agent.service").Run() == nil
}

func syncAgentDir(path string) error {
	d, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

// Keep a hard link to the current inode across replacement and restart.
// If the process is interrupted or restore fails, leave it for the operator.
func activateAgent(path, candidate string, restart func(string) bool) error {
	backup := path + ".previous"
	if err := os.Link(path, backup); err != nil {
		return errors.New("cannot reserve rollback file, check cc-agent.previous")
	}
	if err := syncAgentDir(path); err != nil {
		return errors.New("could not persist rollback file, current agent retained")
	}
	if err := os.Rename(candidate, path); err != nil {
		_ = os.Remove(backup)
		return errors.New("could not install candidate, current agent retained")
	}
	if syncAgentDir(path) != nil || !restart(path) {
		if os.Rename(backup, path) != nil {
			return errors.New("restart failed, restore cc-agent.previous manually")
		}
		synced := syncAgentDir(path) == nil
		if !restart(path) || !synced {
			return errors.New("previous binary restored, verify disk and restart the service manually")
		}
		return errors.New("candidate health check failed, previous agent restored and restarted")
	}
	if os.Remove(backup) != nil || syncAgentDir(path) != nil {
		return errors.New("new agent running, check disk and rollback file before the next update")
	}
	return nil
}

func manualUpgrade(out io.Writer, target string) error {
	return installRelease(out, target, nil)
}

// The independent scheduled installer rechecks both maintenance controls
// after provenance verification and immediately before the atomic install.
func installRelease(out io.Writer, target string, beforeActivation func() error) error {
	if beforeActivation != nil && target == "" {
		return errors.New("scheduled installation requires an exact target")
	}
	self, err := os.Executable()
	if err != nil || self != installedAgent || os.Geteuid() != 0 || os.Getuid() != 0 ||
		!trustedRootFile(installedAgent) || !trustedRootFile(attestCLI) || !trustedRootFile(systemctl) {
		return errors.New("upgrade requires root, the standard Linux install, /usr/bin/gh and /usr/bin/systemctl with safe ownership")
	}
	dir, err := os.Open(filepath.Dir(installedAgent))
	if err != nil {
		return err
	}
	defer dir.Close()
	if syscall.Flock(int(dir.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		return errors.New("another update holds the installation lock")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	pid, ok := runningPID(ctx, installedAgent)
	if !ok {
		return errors.New("the installed agent is not the active systemd daemon")
	}
	client := &http.Client{Timeout: 90 * time.Second, CheckRedirect: releaseRedirect, Transport: &http.Transport{DisableCompression: true}}
	if target == "" {
		target, err = latestVersion(client)
		if err != nil {
			return err
		}
		if target == version && versionParts(version) != nil {
			fmt.Fprintln(out, "Already up to date.")
			return nil
		}
	}
	name, err := releaseAsset(version, target)
	if err != nil {
		return err
	}
	tmp, err := os.MkdirTemp(filepath.Dir(installedAgent), ".cc-upgrade-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	candidate, bundle := filepath.Join(tmp, name), filepath.Join(tmp, "provenance.json")
	base := "https://github.com/" + releaseRepo + "/releases/download/v" + target + "/"
	if err = fetchFile(client, base, bundle, maxBundleBytes); err != nil {
		return err
	}
	if err = fetchFile(client, base, candidate, maxReleaseBytes); err != nil {
		return err
	}
	if err = verifyRelease(candidate, bundle, target); err != nil {
		return err
	}
	preflight, stop := context.WithTimeout(context.Background(), 10*time.Second)
	defer stop()
	current, ok := runningPID(preflight, installedAgent)
	if !ok || current != pid || !trustedRootFile(installedAgent) {
		return errors.New("the running installation changed during verification")
	}
	if beforeActivation != nil {
		if err = beforeActivation(); err != nil {
			return err
		}
	}
	if err = activateAgent(installedAgent, candidate, restartHealthy); err != nil {
		return err
	}
	fmt.Fprintf(out, "Installed cc-agent %s. Verify the heartbeat and the next scheduled run in CronCommander.\n", target)
	return nil
}
