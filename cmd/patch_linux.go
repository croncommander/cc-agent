package cmd

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"
)

const (
	patchPolicyPath = "/etc/croncommander/patch-policy.json"
	patchStateDir   = "/var/lib/cc-agent-updates"
	patchGateURL    = "https://croncommander.com/agent-rollout-v1.json"
	patchBudget     = 3
)

var (
	errPatchPolicy = errors.New("scheduled upgrade requires the standard root-only patch policy and state directory")
	errGate        = errors.New("release campaign unavailable, deferring update")
	errPaused      = errors.New("maintenance window or release authorization changed, installation stopped")
)

// This command has no daemon entry point. Only an administrator can opt in,
// by configuring the separate root-owned policy and scheduling this command.
func init() {
	rootCmd.AddCommand(&cobra.Command{
		Use: "scheduled-patch", Hidden: true, Args: cobra.NoArgs,
		SilenceErrors: true, SilenceUsage: true,
		RunE: func(c *cobra.Command, args []string) error { return runScheduled(c.OutOrStdout()) },
	})
}

type patchPolicy struct {
	Version int    `json:"version"`
	Allow   string `json:"allow"`
	Start   string `json:"startUTC"`
	Minutes int    `json:"minutes"`
}

type patchCampaign struct {
	Version int    `json:"version"`
	Stage   int    `json:"stage"`
	Target  string `json:"target,omitempty"`
	Start   int64  `json:"start,omitempty"`
	Expires int64  `json:"expires,omitempty"`
}

type patchState struct {
	Seed       string `json:"seed"`
	LastWindow int64  `json:"lastWindow"`
	Retry      int64  `json:"retry"`
	Target     string `json:"target"`
	Attempts   int    `json:"attempts"`
}

// Require the documented canonical form. Duplicate keys, extra fields,
// aliases, case folding, omitted required fields and trailing data must fail closed.
func canonicalPatchJSON(data []byte, value any) bool {
	if len(data) == 0 || len(data) > 512 || json.Unmarshal(data, value) != nil {
		return false
	}
	canonical, err := json.Marshal(value)
	return err == nil && bytes.Equal(bytes.TrimSpace(data), canonical)
}

func (p patchPolicy) valid() bool {
	return p.Version == 1 && p.Allow == "patch" && p.Minutes >= 90 && p.Minutes <= 1440 &&
		parseNotice(&NoticeSettings{Channel: p.Allow, Start: p.Start, Minutes: p.Minutes}).enabled()
}

func (c patchCampaign) valid() bool {
	if c.Version != 1 || c.Stage < 0 || c.Stage > 5 {
		return false
	}
	if c.Stage == 0 {
		return c.Target == "" && c.Start == 0 && c.Expires == 0
	}
	return versionParts(c.Target) != nil && c.Start > 0 && c.Start < c.Expires &&
		c.Expires <= 253402300799 && c.Expires-c.Start <= 30*86400
}

func (s patchState) valid() bool {
	raw, err := hex.DecodeString(s.Seed)
	return err == nil && len(raw) == 32 && hex.EncodeToString(raw) == s.Seed &&
		s.Attempts >= 0 && s.Attempts <= patchBudget && s.LastWindow >= 0 && s.Retry >= 0 &&
		((s.Target == "" && s.Attempts == 0) || (versionParts(s.Target) != nil && s.Attempts > 0))
}

func (s patchState) spread(label string, limit int64) int64 {
	digest := sha256.Sum256([]byte("croncommander/patch/v1/" + s.Seed + "/" + label))
	return int64(binary.BigEndian.Uint64(digest[:8]) % uint64(limit))
}

// A host that boots after its slot skips the day. Do not unleash the whole
// backlog after an outage or when thousands of hosts share the same window.
func (s patchState) window(p patchPolicy, now time.Time) (int64, int64) {
	utc := now.UTC()
	day := time.Date(utc.Year(), utc.Month(), utc.Day(), 0, 0, 0, 0, time.UTC)
	start := day.Unix() + int64(parseNotice(&NoticeSettings{Channel: p.Allow, Start: p.Start, Minutes: p.Minutes}).startMinute)*60
	if start > now.Unix() {
		start -= 86400
	}
	return start, start + int64(p.Minutes)*60
}

func (s patchState) due(p patchPolicy, now time.Time) bool {
	if !p.valid() || !s.valid() {
		return false
	}
	start, end := s.window(p, now)
	if now.Unix() >= end-600 || s.LastWindow > start {
		return false
	}
	slot := start + s.spread(fmt.Sprint("window/", start), end-start-1200)
	if s.LastWindow == start {
		if s.Retry == 0 {
			return false
		}
		slot = s.Retry
	}
	return now.Unix() >= slot && now.Unix() < slot+600
}

func (c patchCampaign) eligible(current string, s patchState, now time.Time) bool {
	if !c.valid() || !s.valid() || c.Stage == 0 || now.Unix() < c.Start || now.Unix() >= c.Expires {
		return false
	}
	old, next := versionParts(current), versionParts(c.Target)
	if old == nil || next == nil || old[0] != next[0] || old[1] != next[1] || next[2] <= old[2] {
		return false
	}
	bucket := s.spread("cohort/"+c.Target, 10000)
	elapsed := int64(0)
	for i, limit := range []int64{50, 500, 2000, 5000, 10000} {
		if i >= c.Stage {
			return false
		}
		length := []int64{3600, 7200, 10800, 21600, 43200}[i]
		if bucket < limit {
			return now.Unix() >= c.Start+elapsed+s.spread("eligibility/"+c.Target, length)
		}
		elapsed += length
	}
	return false
}

// A short independent HTTPS read never carries an agent ID, API key, token
// or report. The campaign can withhold an update, never select an origin.
func loadCampaign(client *http.Client, now time.Time) (patchCampaign, error) {
	var c patchCampaign
	req, err := http.NewRequest(http.MethodGet, patchGateURL, nil)
	if err != nil {
		return c, errGate
	}
	req.Header.Set("Cache-Control", "no-cache, no-store")
	req.Header.Set("User-Agent", "CronCommander-Agent-Updater")
	response, err := client.Do(req)
	if err != nil {
		return c, errGate
	}
	defer response.Body.Close()
	media, _, parseErr := mime.ParseMediaType(response.Header.Get("Content-Type"))
	noStore := false
	for _, header := range response.Header.Values("Cache-Control") {
		for _, directive := range strings.Split(header, ",") {
			if strings.EqualFold(strings.TrimSpace(directive), "no-store") {
				noStore = true
			}
		}
	}
	if !noStore || parseErr != nil || media != "application/json" || len(response.Header.Values("Content-Type")) != 1 ||
		len(response.Header.Values("Date")) != 1 || len(response.Header.Values("Age")) > 1 {
		return c, errGate
	}
	stamp, err := http.ParseTime(response.Header.Get("Date"))
	if err != nil || now.Sub(stamp) < -time.Minute || now.Sub(stamp) > time.Minute ||
		response.StatusCode != http.StatusOK || response.Header.Get("Age") != "" && response.Header.Get("Age") != "0" ||
		response.Request == nil || response.Request.URL.String() != patchGateURL {
		return c, errGate
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, 513))
	if err != nil || !canonicalPatchJSON(data, &c) || !c.valid() {
		return patchCampaign{}, errGate
	}
	return c, nil
}

type patchRun struct {
	current  string
	now      func() time.Time
	policy   func() (patchPolicy, error)
	campaign func(time.Time) (patchCampaign, error)
	store    func(patchState) error
	install  func(string, func() error) error
}

func (r patchRun) check(s patchState) error {
	p, err := r.policy()
	if err != nil || !p.valid() || !s.valid() {
		return errPatchPolicy
	}
	now := r.now()
	if !s.due(p, now) {
		return nil
	}
	start, end := s.window(p, now)
	s.LastWindow, s.Retry = start, 0
	// Persist reservations before each network step. A crash or restart
	// cannot rewind the retry budget or create an install loop.
	if err = r.store(s); err != nil {
		return err
	}
	c, err := r.campaign(now)
	if err != nil {
		return err
	}
	if !c.eligible(r.current, s, now) {
		return nil
	}
	if s.Target != c.Target {
		s.Target, s.Attempts = c.Target, 0
	}
	if s.Attempts >= patchBudget {
		return nil
	}
	s.Attempts++
	if err = r.store(s); err != nil {
		return err
	}
	activationReached := false
	err = r.install(c.Target, func() error {
		activationReached = true
		fresh, e := r.campaign(r.now())
		local, le := r.policy()
		t := r.now()
		if e != nil || le != nil || local != p || t.Unix() < start || t.Unix() >= end-180 ||
			fresh != c || !fresh.eligible(r.current, s, t) {
			return errPaused
		}
		// If we lose power while activating, an operator must inspect recovery
		// state before this machine automatically attempts the same release.
		s.Attempts = patchBudget
		return r.store(s)
	})
	if err == nil || activationReached || s.Attempts >= patchBudget {
		return err
	}
	delay := int64(900) << (s.Attempts - 1)
	retry := r.now().Unix() + delay + s.spread(fmt.Sprintf("retry/%s/%d", s.Target, s.Attempts), delay/2)
	if retry+600 < end-600 {
		s.Retry = retry
		if e := r.store(s); e != nil {
			return e
		}
	}
	return err
}

func patchPathOK(path string, directory bool) bool {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path || path == "/" {
		return false
	}
	for name := path; ; name = filepath.Dir(name) {
		info, err := os.Lstat(name)
		if err != nil || info.Sys().(*syscall.Stat_t).Uid != 0 || info.Mode()&(os.ModeSetuid|os.ModeSetgid|0022) != 0 {
			return false
		}
		if name == path {
			if directory {
				if !info.IsDir() || info.Mode().Perm() != 0700 {
					return false
				}
			} else if !info.Mode().IsRegular() || info.Mode().Perm() != 0600 || info.Sys().(*syscall.Stat_t).Nlink != 1 || info.Size() > 512 {
				return false
			}
		} else if !info.IsDir() {
			return false
		}
		if name == "/" {
			return true
		}
	}
}

func readPatchFile(path string, value any) error {
	if !patchPathOK(path, false) {
		return errPatchPolicy
	}
	data, err := os.ReadFile(path)
	if err != nil || !canonicalPatchJSON(data, value) {
		return errPatchPolicy
	}
	return nil
}

func runScheduled(out io.Writer) error {
	self, err := os.Executable()
	if err != nil || self != installedAgent || os.Geteuid() != 0 || os.Getuid() != 0 ||
		!trustedRootFile(installedAgent) || !patchPathOK(patchStateDir, true) {
		return errPatchPolicy
	}
	dir, err := os.Open(patchStateDir)
	if err != nil {
		return errPatchPolicy
	}
	defer dir.Close()
	if syscall.Flock(int(dir.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		return errPatchPolicy
	}
	readPolicy := func() (patchPolicy, error) {
		var policy patchPolicy
		err := readPatchFile(patchPolicyPath, &policy)
		return policy, err
	}
	policy, err := readPolicy()
	if err != nil || !policy.valid() {
		return errPatchPolicy
	}
	path := filepath.Join(patchStateDir, "state.json")
	var state patchState
	if _, err := os.Lstat(path); os.IsNotExist(err) {
		var seed [32]byte
		if _, err = rand.Read(seed[:]); err != nil {
			return errPatchPolicy
		}
		state.Seed = hex.EncodeToString(seed[:])
		if err = writeJSONAtomic(path, state); err != nil {
			return errPatchPolicy
		}
	} else if readPatchFile(path, &state) != nil || !state.valid() {
		return errPatchPolicy
	}
	client := &http.Client{Timeout: 12 * time.Second, Transport: &http.Transport{DisableCompression: true}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return (patchRun{
		current: version, now: time.Now, policy: readPolicy,
		campaign: func(t time.Time) (patchCampaign, error) { return loadCampaign(client, t) },
		store:    func(s patchState) error { return writeJSONAtomic(path, s) },
		install:  func(target string, guard func() error) error { return installRelease(out, target, guard) },
	}).check(state)
}
