package cmd

import (
	"encoding/json"
	"fmt"
	"github.com/croncommander/cc-agent/internal/protocol"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func noticeMessage(target string, now time.Time) []byte {
	return []byte(fmt.Sprintf(`{"version":1,"target":%q,"expiresAt":%d}`, target, now.Unix()+180))
}

func TestNoticeIsOptInAndHonoursADailyUTCWindowEvenAcrossMidnight(t *testing.T) {
	n := parseNotice(nil)
	if n.enabled() || noticeConfig(nil, defaultServerURL).enabled() {
		t.Fatal("enabled by default")
	}
	for _, s := range []NoticeSettings{{"auto", "12:00", 60}, {"stable", "25:01", 60}, {"stable", "1:00", 60}, {"patch", "02:00", 14}, {"stable", "00:00", 1441}} {
		if parseNotice(&s).minutes != 0 {
			t.Fatal("malformed notification settings")
		}
	}
	cfg, err := decodeConfig([]byte("update_notices:\n  channel: patch\n  start_utc: '23:30'\n  minutes: 90\n"))
	if err != nil {
		t.Fatal(err)
	}
	if noticeConfig(cfg, "http://127.0.0.1").enabled() {
		t.Fatal("insecure gateway")
	}
	start := time.Date(2026, 12, 22, 23, 30, 0, 0, time.UTC)
	for i, ok := range map[int]bool{-1: false, 0: true, 29: true, 30: true, 89: true, 90: false, 1440: true} {
		when := start.Add(time.Duration(i) * time.Minute).In(time.FixedZone("operator", 3600))
		n = parseNotice(cfg.UpdateNotices)
		if (n.observe(noticeMessage("2.5.2", when), "2.5.1", when) != "") != ok {
			t.Fatalf("window at +%d", i)
		}
		if n.observe(noticeMessage("2.5.2", when), "2.5.1", when) != "" {
			t.Fatal("duplicate reminder")
		}
	}
}

func TestNoticeBoundsScopeFreshnessAndNeverAcceptsCommandPayload(t *testing.T) {
	n := parseNotice(&NoticeSettings{"patch", "00:00", 1440})
	now := time.Unix(1_800_000_000, 0)
	for _, raw := range [][]byte{
		nil, []byte(`null`), []byte(`{"version": 1`), []byte(`"2.5.2"`),
		noticeMessage("2.6.1", now), noticeMessage("2.5.1", now), noticeMessage("3.0.0", now),
		noticeMessage("2.5.0", now), noticeMessage("invalid\nvalue", now),
		noticeMessage("2.5.2", now.Add(-3*time.Minute)), noticeMessage("2.5.2", now.Add(time.Second)),
		[]byte(`{"version":1,"target":"2.5.2","expiresAt":1800000030,"url":"https://example.test/"}`),
		[]byte(`{"version":1,"target":"2.5.2","expiresAt":1800000030,"command":"unused"}`),
		[]byte(`{"version":42,"target":"2.5.2","expiresAt":1800000030}`),
		[]byte(strings.Repeat(" ", 224) + string(noticeMessage("2.5.2", now))),
	} {
		if n.observe(raw, "2.5.1", now) != "" {
			t.Fatal("unsafe or malformed notice")
		}
	}
	if !strings.Contains(n.observe(noticeMessage("2.5.2", now), "2.5.1", now), "2.5.2") {
		t.Fatal("missing patch")
	}
	if n.observe(noticeMessage("2.5.3", now), "2.5.1", now) != "" {
		t.Fatal("spam")
	}
	n = parseNotice(&NoticeSettings{"stable", "00:00", 1440})
	if !strings.Contains(n.observe(noticeMessage("2.6.0", now), "2.5.1", now), "2.6.0") {
		t.Fatal("stable minor")
	}
}

func TestAdvisoryReusesPollAndInvalidNoticeCannotBlockAManifest(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var req protocol.PollRequest
			if r.URL.Path != "/api/v2/agents/known/poll" || json.NewDecoder(r.Body).Decode(&req) != nil || (req.UpdateVersion == 1) != enabled {
				t.Error("unexpected request")
			}
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"manifestVersion":"same","changed":false,"jobs":[],"update":{"target":false,"version":"x"}}`)
		}))
		d := daemon{httpClient: srv.Client(), serverURL: srv.URL, executionMode: "user", state: agentState{AgentID: "known", AgentToken: "unchanged", ManifestVersion: "same"}}
		if enabled {
			d.updates = parseNotice(&NoticeSettings{"stable", "00:00", 1440})
		}
		err := d.poll()
		srv.Close()
		if err != nil || d.state.AgentID != "known" || d.state.AgentToken != "unchanged" || d.state.ManifestVersion != "same" || d.updates.last != "" {
			t.Fatalf("heartbeat changed: %v", err)
		}
	}
}
