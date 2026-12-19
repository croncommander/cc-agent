package protocol

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// Mirrors cc-spec/fixtures/drift-v1. Keep the tests reproducible with just
// the agent repository checked out, including on offline build machines.
func TestDriftV1WireExamples(t *testing.T) {
	version := strings.Repeat("a", 64)
	observation := "11111111-1111-4111-8111-111111111111"
	challenge := DriftChallenge{Version: 1, ObservationID: observation, ExpiresAt: "2026-12-19T10:05:00Z"}
	request, err := json.Marshal(challenge)
	if err != nil {
		t.Fatal(err)
	}
	base := DriftReport{Version: 1, ManifestVersion: version, ObservedAt: "2026-12-19T10:00:04Z", Mode: "system"}
	complete := base
	complete.Result = "COMPLETE"
	complete.UnexpectedCount = new(int)
	complete.Entries = &[]DriftEntry{{
		JobID:    "22222222-2222-4222-8222-222222222222",
		Expected: strings.Repeat("b", 64), Observed: []string{},
	}}
	unknown := base
	unknown.Result = "UNKNOWN"
	unknown.Reason = "NO_BASELINE"
	for name, wire := range map[string]any{
		"poll-request": PollRequest{ManifestVersion: version, Version: "2.4.0", DriftVersion: 1},
		"poll":         PollResponse{ManifestVersion: version, Jobs: []JobDefinition{}, Drift: request},
		"complete":     complete,
		"unknown":      unknown,
		"accepted":     DriftReceipt{ObservationID: observation},
		"duplicate":    DriftReceipt{ObservationID: observation, Duplicate: true},
	} {
		t.Run(name, func(t *testing.T) {
			fixture, err := os.ReadFile(filepath.Join("testdata", "drift-v1", name+".json"))
			if err != nil {
				t.Fatal(err)
			}
			encoded, err := json.Marshal(wire)
			if err != nil {
				t.Fatal(err)
			}
			var want, got any
			if json.Unmarshal(fixture, &want) != nil || json.Unmarshal(encoded, &got) != nil || !reflect.DeepEqual(got, want) {
				t.Fatalf("Unexpected wire format: %s", encoded)
			}
		})
	}
}
