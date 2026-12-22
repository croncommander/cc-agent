package cmd

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"
)

func patchFixture() (patchPolicy, patchState, patchCampaign, time.Time) {
	p := patchPolicy{1, "patch", "23:30", 120}
	s := patchState{Seed: strings.Repeat("0b", 32)}
	day := time.Date(2026, 1, 1, 23, 30, 0, 0, time.UTC)
	start, _ := s.window(p, day)
	now := time.Unix(start+s.spread(fmt.Sprint("window/", start), 6000)+30, 0)
	c := patchCampaign{1, 5, "2.6.1", now.Add(-26 * time.Hour).Unix(), now.Add(24 * time.Hour).Unix()}
	return p, s, c, now
}

func TestPatchRequiresLocalApprovalAndCanonicalInputs(t *testing.T) {
	p, s, c, now := patchFixture()
	if !p.valid() || !s.valid() || !s.due(p, now) || !c.eligible("2.6.0", s, now) {
		t.Fatal("valid fixture rejected")
	}
	for _, bad := range []patchPolicy{{}, {1, "stable", "23:30", 120}, {1, "patch", "00:00", 89}, {1, "patch", "10:3", 120}, {2, "patch", "23:30", 120}} {
		if bad.valid() || s.due(bad, now) {
			t.Fatal("accepted invalid permission")
		}
	}
	for _, bad := range []string{"", "dev", "2.5.0", "2.6.2", "3.0.0", "2.6.1", "2.6.01", "2.6.1-rc"} {
		if c.eligible(bad, s, now) {
			t.Fatal("unstable, non-patch or downgrade accepted")
		}
	}
	for _, bad := range []patchCampaign{{}, {1, 0, c.Target, c.Start, c.Expires}, {1, 6, c.Target, c.Start, c.Expires},
		{1, 1, "2.6.1", 0, c.Expires}, {1, 5, "2.6.1", 1, 31 * 86400}, {1, 1, "2.6.1", 5, 5}, {1, 5, "2.6.1", 50, 40}} {
		if bad.valid() {
			t.Fatal("bad campaign")
		}
	}
	if c.eligible("2.6.0", s, time.Unix(c.Start-1, 0)) || c.eligible("2.6.0", s, time.Unix(c.Expires, 0)) {
		t.Fatal("expired or early approval")
	}
	if patchPathOK("relative", false) || patchPathOK("/", true) || patchPathOK("/usr/bin/../bin", true) || runScheduled(io.Discard) == nil {
		t.Fatal("unsafe location accepted")
	}
	cases := []string{
		`{}`, `null`, `{"version":1,"stage":0,"stage":0}`, `{"Version":1,"stage":0}`,
		`{"version":1,"stage":0,"url":"https://example.org"}`, `{"version":1,"stage":true}`,
		`{"version":1,"stage":0}{}`, `{"version":1,"stage":1,"target":"2.6.1","start":0,"expires":0}`,
		strings.Repeat(" ", 600) + `{"version":1,"stage":0}`,
	}
	for _, raw := range cases {
		var parsed patchCampaign
		if canonicalPatchJSON([]byte(raw), &parsed) && parsed.valid() {
			t.Fatal("ambiguous response")
		}
	}
}

func TestPatchGateRejectsStaleCachedRedirectedOrOversizedResponses(t *testing.T) {
	_, _, campaign, now := patchFixture()
	payload, _ := json.Marshal(campaign)
	for _, tc := range []string{"ok", "paused", "bad", "old", "future", "age", "large", "redirect", "missing", "status", "offline", "type", "cache", "nostore-missing", "doubleage", "doubledate"} {
		t.Run(tc, func(t *testing.T) {
			client := &http.Client{Transport: roundTripUpgrade(func(req *http.Request) (*http.Response, error) {
				if req.URL.String() != patchGateURL || req.Method != "GET" || req.Header.Get("Authorization") != "" || req.Header.Get("Cookie") != "" || req.URL.RawQuery != "" || req.Header.Get("Cache-Control") == "" {
					t.Fatal("unexpected data at gate")
				}
				body := string(payload)
				h := http.Header{}
				h.Set("Content-Type", "application/json; charset=utf-8")
				h.Set("Cache-Control", "No-Store, max-age=0, must-revalidate")
				h.Set("Date", now.UTC().Format(http.TimeFormat))
				status := 200
				switch tc {
				case "paused":
					body = "{\"version\":1,\"stage\":0}\n"
				case "bad":
					body = "{}"
				case "old":
					h.Set("Date", now.UTC().Add(-61*time.Second).Format(http.TimeFormat))
				case "future":
					h.Set("Date", now.UTC().Add(61*time.Second).Format(http.TimeFormat))
				case "missing":
					h.Del("Date")
				case "type":
					h.Set("Content-Type", "text/html")
				case "cache":
					h.Set("Cache-Control", "public, max-age=0, x-no-store")
				case "nostore-missing":
					h.Del("Cache-Control")
				case "doubleage":
					h.Add("Age", "0")
					h.Add("Age", "1")
				case "doubledate":
					h.Add("Date", now.UTC().Format(http.TimeFormat))
				case "age":
					h.Set("Age", "42")
				case "large":
					body += strings.Repeat(" ", 600)
				case "redirect":
					req.URL.Host = "another.example.org"
				case "status":
					status = 503
				case "offline":
					return nil, errors.New("network offline")
				}
				return &http.Response{StatusCode: status, Header: h, Body: io.NopCloser(strings.NewReader(body)), Request: req}, nil
			})}
			got, err := loadCampaign(client, now)
			if tc == "ok" {
				if err != nil || got != campaign {
					t.Fatal("unexpected active campaign")
				}
				return
			}
			if tc == "paused" {
				if err != nil || got.Stage != 0 {
					t.Fatal("unexpected inactive campaign")
				}
				return
			}
			if err == nil {
				t.Fatal("accepted untrusted response")
			}
		})
	}
}

func TestPatchDailySpreadBoundedBackoffAndNoCatchUp(t *testing.T) {
	p, s, c, now := patchFixture()
	start, end := s.window(p, now)
	if s.due(p, now.Add(-time.Minute)) || s.due(p, now.Add(10*time.Minute)) || s.due(p, time.Unix(end-1, 0)) {
		t.Fatal("outside staggered slot")
	}
	if begin, finish := s.window(p, time.Unix(end-1, 0)); begin != start || finish != end {
		t.Fatal("lost UTC midnight window")
	}
	p.Minutes = 1440
	p.Start = "00:00"
	s.Seed = strings.Repeat("0a", 32)
	start, end = s.window(p, now)
	now = time.Unix(start+s.spread(fmt.Sprint("window/", start), end-start-1200), 0)
	c.Start, c.Expires = now.Unix()-86401, now.Unix()+8*86400
	writes, installs := 0, 0
	run := patchRun{current: "2.6.0", now: func() time.Time { return now }, policy: func() (patchPolicy, error) { return p, nil },
		campaign: func(time.Time) (patchCampaign, error) { return c, nil }, store: func(v patchState) error { writes++; s = v; return nil },
		install: func(_ string, _ func() error) error { installs++; return errors.New("download interrupted") }}
	for attempt := 1; attempt <= patchBudget; attempt++ {
		if run.check(s) == nil || s.Attempts != attempt || installs != attempt || s.LastWindow != start {
			t.Fatal("unexpected attempt", attempt, s.Attempts, installs)
		}
		if run.check(s) != nil || installs != attempt {
			t.Fatal("same tick retry")
		}
		if attempt < patchBudget {
			d := int64(900) << (attempt - 1)
			if s.Retry-now.Unix() < d || s.Retry-now.Unix() >= d+d/2 {
				t.Fatal("unbounded backoff")
			}
			now = time.Unix(s.Retry, 0)
		}
	}
	now = time.Unix(start+86400+s.spread(fmt.Sprint("window/", start+86400), end-start-1200), 0)
	if run.check(s) != nil || installs != patchBudget || s.Retry != 0 || writes < 6 {
		t.Fatal("retry budget reset on a new day")
	}
}

func TestPatchGuardRevalidatesLocalWindowGlobalStopAndTarget(t *testing.T) {
	for _, tc := range []string{"allowed", "pause", "offline", "changed", "new-window", "removed", "past", "local-change", "disk", "missing", "early-pause", "rollback"} {
		t.Run(tc, func(t *testing.T) {
			p, s, c, now := patchFixture()
			count, installs, activations := 0, 0, 0
			run := patchRun{current: "2.6.0", now: func() time.Time { return now },
				policy: func() (patchPolicy, error) {
					if tc == "missing" || tc == "removed" && installs != 0 {
						return patchPolicy{}, errPatchPolicy
					}
					if tc == "local-change" && installs != 0 {
						p.Minutes++
					}
					return p, nil
				},
				campaign: func(time.Time) (patchCampaign, error) {
					count++
					if tc == "early-pause" || count == 2 && tc == "pause" {
						return patchCampaign{Version: 1}, nil
					}
					if count == 2 && tc == "offline" {
						return patchCampaign{}, errGate
					}
					if count == 2 && tc == "changed" {
						c.Target = "2.6.2"
					}
					return c, nil
				},
				store: func(v patchState) error {
					if tc == "disk" {
						return errPatchPolicy
					}
					s = v
					return nil
				},
				install: func(target string, guard func() error) error {
					installs++
					if target != "2.6.1" {
						t.Fatal("wrong download")
					}
					if tc == "past" {
						now = now.Add(2 * time.Hour)
					}
					if tc == "new-window" {
						now = now.Add(-6 * time.Hour)
					}
					if err := guard(); err != nil {
						return err
					}
					activations++
					if tc == "rollback" {
						return errors.New("rolled back")
					}
					return nil
				}}
			err := run.check(s)
			switch tc {
			case "disk", "missing":
				if err == nil || count != 0 || installs != 0 {
					t.Fatal("network before reservation")
				}
			case "early-pause":
				if err != nil || installs != 0 {
					t.Fatal("download while paused")
				}
			case "allowed", "rollback":
				if (err == nil) != (tc == "allowed") || installs != 1 || activations != 1 || count != 2 || s.Attempts != patchBudget {
					t.Fatal("activation check failed")
				}
			default:
				if !errors.Is(err, errPaused) || activations != 0 || installs != 1 {
					t.Fatal("guard ignored policy change")
				}
			}
			if s.Retry != 0 {
				t.Fatal("unexpected retry after cancellation or activation")
			}
		})
	}
}

func TestPatchIndependentSpreadForTenThousandLocalInstallations(t *testing.T) {
	p, _, c, now := patchFixture()
	cohorts := [5]int{}
	slots := make([]int, 100)
	peak := 0
	for i := 0; i < 10000; i++ {
		s := patchState{Seed: fmt.Sprintf("%064x", i)}
		start, end := s.window(p, now)
		bin := s.spread(fmt.Sprint("window/", start), end-start-1200) / 60
		slots[bin]++
		peak = max(peak, slots[bin])
		for stage := 1; stage <= 5; stage++ {
			c.Stage = stage
			if c.eligible("2.6.0", s, now) {
				cohorts[stage-1]++
			}
		}
	}
	if peak > 180 || cohorts[0] < 10 || cohorts[0] > 100 || cohorts[1] > 650 || cohorts[2] > 2400 || cohorts[3] > 5400 || cohorts[4] != 10000 {
		t.Fatal("unexpected concentration", peak, cohorts)
	}
	t.Log("Cumulative independent hosts", cohorts, "busiest nominal slot per minute", peak)
}

func TestScheduledPatchUnitRemainsIndependent(t *testing.T) {
	service, err := os.ReadFile("../packaging/systemd/cc-agent-patch.service")
	if err != nil {
		t.Fatal(err)
	}
	timer, err := os.ReadFile("../packaging/systemd/cc-agent-patch.timer")
	if err != nil {
		t.Fatal(err)
	}
	for _, setting := range []string{"ConditionPathExists=" + patchPolicyPath, "ExecStart=" + installedAgent + " scheduled-patch", "NoNewPrivileges=yes", "ProtectSystem=strict", "ReadWritePaths=/usr/local/bin", "StateDirectoryMode=0700", "InaccessiblePaths=-/etc/croncommander/config.yaml -/var/lib/croncommander"} {
		if !strings.Contains(string(service), setting+"\n") {
			t.Fatal("missing unit control", setting)
		}
	}
	if strings.Contains(string(service), "[Install]") || !strings.Contains(string(timer), "Persistent=no") || !strings.Contains(string(timer), "RandomizedDelaySec=90") {
		t.Fatal("unexpected auto-install")
	}
}
