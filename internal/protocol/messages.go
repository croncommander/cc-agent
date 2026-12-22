package protocol

import "encoding/json"

type RegisterRequest struct {
	Hostname      string `json:"hostname"`
	Os            string `json:"os"`
	ExecutionMode string `json:"executionMode"`
	IsRoot        bool   `json:"isRoot"`
	Version       string `json:"version,omitempty"`
}

type RegisterResponse struct {
	AgentID             string `json:"agentId"`
	AgentToken          string `json:"agentToken"`
	PollIntervalSeconds int    `json:"pollIntervalSeconds"`
	PollJitterSeconds   int    `json:"pollJitterSeconds"`
}

type PollRequest struct {
	UpdateVersion   int    `json:"updateVersion,omitempty"`
	ExecutionMode   string `json:"executionMode,omitempty"`
	TimeZone        string `json:"timeZone,omitempty"`
	ManifestVersion string `json:"manifestVersion,omitempty"`
	Version         string `json:"version,omitempty"`
	DriftVersion    int    `json:"driftVersion,omitempty"`
}

type PollResponse struct {
	Update          json.RawMessage `json:"update,omitempty"`
	ManifestVersion string          `json:"manifestVersion"`
	Changed         bool            `json:"changed"`
	Jobs            []JobDefinition `json:"jobs"`
	// Decode separately so an invalid optional challenge cannot block job delivery.
	Drift json.RawMessage `json:"drift,omitempty"`
}

type DriftChallenge struct {
	Version       int    `json:"version"`
	ObservationID string `json:"observationId"`
	ExpiresAt     string `json:"expiresAt"`
}

type DriftEntry struct {
	JobID    string   `json:"jobId"`
	Expected string   `json:"expected"`
	Observed []string `json:"observed"`
}

type DriftReport struct {
	Version         int           `json:"version"`
	ManifestVersion string        `json:"manifestVersion"`
	ObservedAt      string        `json:"observedAt"`
	Mode            string        `json:"mode"`
	Result          string        `json:"result"`
	Reason          string        `json:"reason,omitempty"`
	UnexpectedCount *int          `json:"unexpectedCount,omitempty"`
	Entries         *[]DriftEntry `json:"entries,omitempty"`
}

type DriftReceipt struct {
	ObservationID string `json:"observationId"`
	Duplicate     bool   `json:"duplicate"`
}

// ExecutionReportPayload contains the execution details
// SECURITY: All fields are logged verbatim for auditability - commands are NOT redacted.
type ExecutionReportPayload struct {
	JobID         string `json:"jobId"`
	Command       string `json:"command"`
	ExitCode      int    `json:"exitCode"`
	ExecutingUID  int    `json:"executingUid"`      // UID of the user executing the job
	ExecutingUser string `json:"executingUser"`     // Username of the user executing the job
	Warning       string `json:"warning,omitempty"` // Security warnings (e.g., unexpected user)
	Stdout        string `json:"stdout"`
	Stderr        string `json:"stderr"`
	StartTime     string `json:"startTime"`
	DurationMs    int    `json:"durationMs"`
}

type SpooledReport struct {
	EventID string                 `json:"eventId"`
	Payload ExecutionReportPayload `json:"payload"`
}

type LocalExecutionReport = SpooledReport

type ReportResponse struct {
	ExecutionID string `json:"executionId"`
	Duplicate   bool   `json:"duplicate"`
}

type DiscoveryReportPayload struct {
	ScannedAt string          `json:"scannedAt"`
	Jobs      []DiscoveredJob `json:"jobs"`
}

type DiscoveredJob struct {
	CronExpression string `json:"cronExpression"`
	Command        string `json:"command"`
	RunAsUser      string `json:"runAsUser,omitempty"`
	SourceFile     string `json:"sourceFile"`
	LineNumber     int    `json:"lineNumber,omitempty"`
}

type DiscoveryReportResponse struct {
	DiscoveryReportID string `json:"discoveryReportId"`
	Duplicate         bool   `json:"duplicate"`
	DiscoveredCount   int    `json:"discoveredCount"`
}

type LocalReportAck struct {
	Accepted bool   `json:"accepted"`
	Error    string `json:"error,omitempty"`
}

// JobDefinition represents a cron job to be synced
type JobDefinition struct {
	JobID          string `json:"jobId"`
	CronExpression string `json:"cronExpression"`
	Command        string `json:"command"`
}
