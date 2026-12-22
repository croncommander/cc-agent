package cmd

import (
	"bytes"
	"crypto/hmac"
	"fmt"
	"regexp"
)

// Keep the optional terminal diagnostic separate from daemon logs and the
// observation protocol. Never print arbitrary file content, names or commands.
// Only the numeric cron subset is safe to show in a copyable local example.
var numericSchedule = regexp.MustCompile("^[0-9*/,-]+(?: [0-9*/,-]+){4}$")

const (
	badReviewArgs   = "Supply both --job-id and --expected with a numeric five-field cron expression."
	otherDifference = "The change cannot be isolated to this schedule. Review the current deployment and the full crontab on this server. No local changes were made."
)

type scheduleReview struct {
	jobID    string
	expected string
}

func (r scheduleReview) valid() bool {
	return validEventID(r.jobID) && len(r.expected) <= 255 && numericSchedule.MatchString(r.expected)
}

// Replace exactly one span in memory. Confirm the whole result against the
// keyed digest of the published bytes. Additional edits, unknown wrappers,
// duplicates, stale references and ambiguous fields must not elicit a diff.
func (r scheduleReview) compare(s *scheduleSeal, content []byte) string {
	if !r.valid() {
		return badReviewArgs
	}
	var row []byte
	count := 0
	reason := walkManagedEntries(s.Mode, content, func(id string, line []byte) {
		if id == r.jobID {
			row = line
			count++
		}
	})
	if reason != "" || count != 1 {
		return otherDifference
	}
	fields := bytes.SplitN(row, []byte(" "), 6)
	if len(fields) != 6 {
		return otherDifference
	}
	found := string(bytes.Join(fields[:5], []byte(" ")))
	if found == r.expected || len(found) > 255 || !numericSchedule.MatchString(found) {
		return otherDifference
	}
	// Locate a complete line, not a quoted substring in another command.
	at := bytes.Index(content, append(append([]byte{'\n'}, row...), '\n'))
	if at < 0 {
		return otherDifference
	}
	at++
	candidate := make([]byte, 0, len(content)-len(found)+len(r.expected))
	candidate = append(candidate, content[:at]...)
	candidate = append(candidate, r.expected...)
	candidate = append(candidate, content[at+len(found):]...)
	if !hmac.Equal(s.Digest, s.digest(candidate)) {
		return otherDifference
	}
	return fmt.Sprintf("Only the schedule text differs for job %s.\nLast published    %s\nFound on server   %s\nNo local changes were made. Review Jobs at https://console.croncommander.com/.", r.jobID, r.expected, found)
}
