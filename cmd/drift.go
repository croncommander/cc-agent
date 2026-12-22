package cmd

import (
	"bytes"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"log"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/croncommander/cc-agent/internal/protocol"
)

const (
	driftVersion     = 1
	userDriftVersion = 2
	maxDriftEntries  = 1000
	maxDriftLifetime = 6 * time.Minute // Five-minute challenge plus one minute of clock skew.
)

type driftBaseline struct {
	AgentID  string            `json:"agentId"`
	Manifest string            `json:"manifest"`
	Mode     string            `json:"mode"`
	UID      int               `json:"uid"`
	Renderer int               `json:"renderer"`
	Key      []byte            `json:"key"`
	Expected map[string]string `json:"expected"`
	Reason   string            `json:"reason,omitempty"`
	Checksum []byte            `json:"checksum,omitempty"`
}

type pendingDrift struct {
	AgentID       string               `json:"agentId"`
	ObservationID string               `json:"observationId"`
	ExpiresAt     time.Time            `json:"expiresAt"`
	RetryAt       time.Time            `json:"retryAt"`
	Attempts      int                  `json:"attempts"`
	Payload       protocol.DriftReport `json:"payload"`
	Checksum      []byte               `json:"checksum"`
}

func (p pendingDrift) checksum() []byte {
	data, _ := json.Marshal(p.Payload)
	sum := sha256.Sum256(data)
	return sum[:]
}

func (d *daemon) driftCapable() bool {
	return d.driftEnabled && runtime.GOOS == "linux" && d.executionMode == "system" && d.isRoot
}

func (d *daemon) observationProtocol() int {
	if d.driftCapable() {
		return driftVersion
	}
	if d.userDriftEnabled && localMode(d, os.Getenv("CC_USER_CRON_SOCKET")) == "user" {
		return userDriftVersion
	}
	return 0
}

func driftRenderer(mode string) int {
	if mode == "user" {
		return userDriftVersion
	}
	return driftVersion
}

func fingerprintFor(mode string, key []byte, jobID string, line []byte) string {
	mac := hmac.New(sha256.New, key)
	prefix := "cc-entry-v1"
	if mode == "user" {
		prefix = "cc-user-entry-v2"
	}
	mac.Write([]byte(prefix + "\x00" + jobID + "\x00"))
	mac.Write(line)
	return hex.EncodeToString(mac.Sum(nil))
}

// Detect incomplete or damaged local state. The private state file is the
// trust boundary. A privileged host can falsify observations.
func (b driftBaseline) checksum() []byte {
	b.Checksum = nil
	data, _ := json.Marshal(b)
	sum := sha256.Sum256(data)
	return sum[:]
}

// The input is the renderer's output immediately before a normal installation.
// It must never come from the file being observed.
func newDriftBaseline(agentID string, manifest protocol.PollResponse, rendered []byte, mode string) *driftBaseline {
	b := &driftBaseline{
		AgentID: agentID, Manifest: manifest.ManifestVersion, Mode: mode,
		UID: os.Geteuid(), Renderer: driftRenderer(mode), Key: make([]byte, 32),
		Expected: make(map[string]string),
	}
	if _, err := rand.Read(b.Key); err != nil {
		return nil
	}
	if len(manifest.Jobs) > maxDriftEntries {
		b.Reason = "LIMIT"
	} else {
		b.Reason = walkManagedEntries(mode, rendered, func(id string, line []byte) {
			b.Expected[id] = fingerprintFor(b.Mode, b.Key, id, line)
		})
		if b.Reason == "" {
			if len(b.Expected) != len(manifest.Jobs) {
				return nil
			}
			for _, job := range manifest.Jobs {
				if b.Expected[job.JobID] == "" {
					return nil
				}
			}
		}
	}
	b.Checksum = b.checksum()
	return b
}

// Recognize the wrapper at the command position after five cron fields and
// the system username in v1. The dedicated user format omits the username.
// Never search arbitrary command text for a job ID.
var managedWrapper = regexp.MustCompile("^[ \\t]*(?:[^ \\t]+[ \\t]+){6}/[^ \\t]+[ \\t]+exec[ \\t]+--job-id[ \\t]+'([0-9a-f-]{36})'(?:[ \\t]|$)")
var userManagedWrapper = regexp.MustCompile("^[ \\t]*(?:[^ \\t]+[ \\t]+){5}/[^ \\t]+[ \\t]+exec[ \\t]+--job-id[ \\t]+'([0-9a-f-]{36})'(?:[ \\t]|$)")

func walkManagedEntries(mode string, content []byte, visit func(string, []byte)) string {
	wrapper := managedWrapper
	if mode == "user" {
		wrapper = userManagedWrapper
	} else if mode != "system" {
		return "AMBIGUOUS"
	}
	if len(content) > maxCronFileSize {
		return "LIMIT"
	}
	if len(content) > 0 && content[len(content)-1] != '\n' {
		return "AMBIGUOUS"
	}
	count := 0
	for line := range bytes.SplitSeq(content, []byte{'\n'}) {
		if len(line) > maxCronLineSize {
			return "LIMIT"
		}
		if bytes.ContainsAny(line, "\x00\r") {
			return "AMBIGUOUS"
		}
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) == 0 || trimmed[0] == '#' || environmentPattern.Match(trimmed) {
			continue
		}
		match := wrapper.FindSubmatch(line)
		if match == nil || !validEventID(string(match[1])) {
			// This file is dedicated to CronCommander. An unrecognized job
			// could be a damaged wrapper. Never report a match for it.
			return "AMBIGUOUS"
		}
		count++
		if count > maxDriftEntries {
			return "LIMIT"
		}
		visit(string(match[1]), line)
	}
	return ""
}

func (d *daemon) driftReport(path, manifest string, applyFailed bool, now time.Time) protocol.DriftReport {
	return d.readDrift(path, manifest, applyFailed, now, listUserCron)
}

func (d *daemon) readDrift(path, manifest string, applyFailed bool, now time.Time, list cronList) protocol.DriftReport {
	report := protocol.DriftReport{
		Version: driftRenderer(d.executionMode), ManifestVersion: manifest, Mode: d.executionMode,
		ObservedAt: now.UTC().Format(time.RFC3339Nano), Result: "UNKNOWN",
	}
	b := d.state.DriftBaseline
	switch {
	case applyFailed:
		report.Reason = "APPLY_FAILED"
	case b == nil || b.AgentID != d.state.AgentID || b.Manifest != manifest ||
		d.state.ManifestVersion != manifest || b.Mode != d.executionMode ||
		b.UID != os.Geteuid() || b.Renderer != report.Version || len(b.Key) != 32 ||
		b.Expected == nil || !hmac.Equal(b.Checksum, b.checksum()):
		report.Reason = "NO_BASELINE"
	case b.Reason == "LIMIT" || b.Reason == "AMBIGUOUS":
		report.Reason = b.Reason
	default:
		var content []byte
		var reason string
		if d.executionMode == "user" {
			if d.observationProtocol() != userDriftVersion {
				report.Reason = "UNSAFE_SOURCE"
				return report
			}
			var err error
			content, err = list(os.Getenv("CC_USER_CRON_SOCKET"))
			if err != nil {
				reason = "READ_FAILED"
			}
		} else {
			content, reason = readManagedFile(path)
		}
		if reason != "" {
			report.Reason = reason
			return report
		}
		observed := make(map[string][]string, len(b.Expected))
		entries := make([]protocol.DriftEntry, 0, len(b.Expected))
		for id := range b.Expected {
			observed[id] = []string{}
		}
		unexpected := 0
		reason = walkManagedEntries(b.Mode, content, func(id string, line []byte) {
			if _, found := b.Expected[id]; !found {
				unexpected++
				return
			}
			observed[id] = append(observed[id], fingerprintFor(b.Mode, b.Key, id, line))
		})
		if reason != "" {
			report.Reason = reason
			return report
		}
		for id, expected := range b.Expected {
			entries = append(entries, protocol.DriftEntry{JobID: id, Expected: expected, Observed: observed[id]})
		}
		sort.Slice(entries, func(i, j int) bool { return entries[i].JobID < entries[j].JobID })
		report.Result = "COMPLETE"
		report.Entries = &entries
		report.UnexpectedCount = &unexpected
	}
	return report
}

func validObservationID(id string) bool {
	return validEventID(id) && id[14] == '4' && strings.ContainsRune("89ab", rune(id[19]))
}

// Scan only on a fresh request, retry at most once per ordinary poll and
// never let a report failure block a later manifest or execution upload.
func (d *daemon) handleDrift(path string, poll protocol.PollResponse, applyFailed bool) error {
	negotiated := d.observationProtocol()
	if negotiated == 0 {
		return nil
	}
	now := time.Now()
	p := d.state.PendingDrift
	var challenge protocol.DriftChallenge
	if json.Unmarshal(poll.Drift, &challenge) == nil && challenge.Version == negotiated &&
		validObservationID(challenge.ObservationID) && (p == nil || p.ObservationID != challenge.ObservationID) {
		expires, err := time.Parse(time.RFC3339, challenge.ExpiresAt)
		if err == nil && strings.HasSuffix(challenge.ExpiresAt, "Z") &&
			expires.After(now) && expires.Sub(now) <= maxDriftLifetime {
			p = &pendingDrift{
				AgentID: d.state.AgentID, ObservationID: challenge.ObservationID, ExpiresAt: expires,
				Payload: d.driftReport(path, poll.ManifestVersion, applyFailed, now),
			}
			p.Checksum = p.checksum()
			d.state.PendingDrift = p
			if err := d.saveState(); err != nil {
				d.state.PendingDrift = nil
				log.Print("Drift observation could not be persisted. No report sent.")
				return nil
			}
		}
	}
	if p == nil {
		return nil
	}
	if p.AgentID != d.state.AgentID || !validObservationID(p.ObservationID) || !hmac.Equal(p.Checksum, p.checksum()) ||
		p.Payload.ManifestVersion != poll.ManifestVersion || p.Payload.Version != negotiated ||
		p.Payload.Mode != d.executionMode || !p.ExpiresAt.After(now) || p.ExpiresAt.Sub(now) > maxDriftLifetime {
		log.Print("Discarding stale drift observation")
		d.clearPendingDrift()
		return nil
	}
	if now.Before(p.RetryAt) {
		return nil
	}

	headers := d.authorizationHeaders()
	headers["Idempotency-Key"] = p.ObservationID
	var receipt protocol.DriftReceipt
	endpoint := "/api/v2/agents/" + url.PathEscape(d.state.AgentID) + "/drift-reports"
	err := d.postJSON(endpoint, headers, p.Payload, &receipt)
	status := statusCode(err)
	switch {
	case err == nil && receipt.ObservationID == p.ObservationID:
		d.clearPendingDrift()
	case status == http.StatusUnauthorized:
		d.clearPendingDrift()
		// Trigger the normal credential rotation path without logging the response.
		return &httpStatusError{status: status}
	case status >= 400 && status < 500 && status != 408 && status != 429:
		log.Printf("Drift observation rejected (HTTP %d)", status)
		d.clearPendingDrift()
	default:
		delay := jitteredRetry(retryDelay << min(max(p.Attempts, 0), 4))
		p.RetryAt = now.Add(delay)
		p.Attempts++
		log.Print("Drift observation unacknowledged. Retrying on a later poll.")
		if err := d.saveState(); err != nil {
			log.Print("Could not save drift retry time")
		}
	}
	return nil
}

func (d *daemon) clearPendingDrift() {
	d.state.PendingDrift = nil
	if err := d.saveState(); err != nil {
		log.Print("Could not clear persisted drift observation")
	}
}
