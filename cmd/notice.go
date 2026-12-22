package cmd

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"time"
)

var stablePattern = regexp.MustCompile(`^(0|[1-9][0-9]{0,5})\.(0|[1-9][0-9]{0,5})\.(0|[1-9][0-9]{0,5})$`)

func versionParts(v string) []int {
	matches := stablePattern.FindStringSubmatch(v)
	if matches == nil {
		return nil
	}
	numbers := make([]int, 3)
	for i, n := range matches[1:] {
		numbers[i], _ = strconv.Atoi(n)
	}
	return numbers
}

// NoticeSettings is deliberately independent of the enrollment secret and job mode.
// It grants no privileges. Existing installations are silent until explicitly opted in.
type NoticeSettings struct {
	Channel string `yaml:"channel"`
	Start   string `yaml:"start_utc"`
	Minutes int    `yaml:"minutes"`
}

type noticeTracker struct {
	channel              string
	startMinute, minutes int
	last                 string
	lastAt               time.Time
}

func noticeConfig(config *Config, origin string) noticeTracker {
	if config == nil || runtime.GOOS != "linux" || origin != defaultServerURL {
		return noticeTracker{}
	}
	return parseNotice(config.UpdateNotices)
}

func parseNotice(settings *NoticeSettings) noticeTracker {
	if settings == nil || (settings.Channel != "patch" && settings.Channel != "stable") ||
		settings.Minutes < 15 || settings.Minutes > 1440 {
		return noticeTracker{}
	}
	t, err := time.Parse("15:04", settings.Start)
	if err != nil || t.Format("15:04") != settings.Start {
		return noticeTracker{}
	}
	return noticeTracker{channel: settings.Channel, startMinute: t.Hour()*60 + t.Minute(), minutes: settings.Minutes}
}

func (n noticeTracker) enabled() bool { return n.minutes > 0 }

func (n *noticeTracker) observe(raw []byte, current string, now time.Time) string {
	if !n.enabled() || len(raw) == 0 || len(raw) > 256 {
		return ""
	}
	utc := now.UTC()
	if (utc.Hour()*60+utc.Minute()-n.startMinute+1440)%1440 >= n.minutes {
		return ""
	}
	var r struct {
		Version int    `json:"version"`
		Target  string `json:"target"`
		Expires int64  `json:"expiresAt"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if dec.Decode(&r) != nil || dec.Decode(new(any)) != io.EOF || r.Version != 1 || r.Expires <= now.Unix() || r.Expires > now.Unix()+180 {
		return ""
	}
	old, next := versionParts(current), versionParts(r.Target)
	if old == nil || next == nil || old[0] != next[0] || slices.Compare(next, old) <= 0 || (n.channel == "patch" && old[1] != next[1]) {
		return ""
	}
	if n.last == r.Target || (!n.lastAt.IsZero() && now.Sub(n.lastAt) < time.Hour) {
		return ""
	}
	n.last, n.lastAt = r.Target, now
	return fmt.Sprintf("CronCommander agent %s is available. Review its release notes and schedule a manual upgrade. The running binary has not changed.", r.Target)
}
