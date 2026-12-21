package cmd

import (
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

func validateExecutionMode(mode string) error {
	switch mode {
	case "monitor":
		if os.Getenv("CC_USER_CRON_SOCKET") != "" {
			return errors.New("monitor mode cannot use a cron publisher")
		}
	case "user", "system":
	default:
		return errors.New("execution_mode must be user, system or monitor")
	}
	return nil
}

var validAlias = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,254}$`)

func agentHostname(config *Config) (string, error) {
	if config != nil && config.AgentName != "" {
		if !validAlias.MatchString(config.AgentName) {
			return "", errors.New("invalid agent_name, use a unique host label up to 255 characters")
		}
		return config.AgentName, nil
	}
	hostname, err := os.Hostname()
	if err != nil || strings.TrimSpace(hostname) == "" || len(hostname) > 255 {
		return "", errors.New("set agent_name to a unique host label")
	}
	return hostname, nil
}

// Reuse only an unfinished enrollment. Losing the first response must not
// rotate another installation's token or strand this host after a restart.
func (d *daemon) beginEnrollment() (string, error) {
	if d.state.EnrollmentSecret != "" {
		if b, err := base64.RawURLEncoding.Strict().DecodeString(d.state.EnrollmentSecret); err != nil || len(b) != 32 {
			return "", errors.New("invalid pending enrollment state")
		}
		return d.state.EnrollmentSecret, nil
	}
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	d.state.EnrollmentSecret = base64.RawURLEncoding.EncodeToString(b[:])
	if err := d.saveState(); err != nil {
		d.state.EnrollmentSecret = ""
		return "", fmt.Errorf("persist pending enrollment: %w", err)
	}
	return d.state.EnrollmentSecret, nil
}

func hostTimeZone(localtime, fallback string) string {
	zone := ""
	if target, err := filepath.EvalSymlinks(localtime); err == nil {
		_, zone, _ = strings.Cut(target, "/zoneinfo/")
	}
	if zone == "" {
		if b, err := os.ReadFile(fallback); err == nil {
			zone = strings.TrimSpace(string(b))
		}
	}
	if len(zone) > 64 || zone == "" || (zone != "UTC" && !strings.Contains(zone, "/")) || strings.HasPrefix(zone, "posix/") || strings.HasPrefix(zone, "right/") {
		return ""
	}
	loc, err := time.LoadLocation(zone)
	if err != nil {
		return ""
	}
	// A copied localtime file may outlive /etc/timezone. Discard stale hints.
	if data, err := os.ReadFile(localtime); err == nil {
		actual, err := time.LoadLocationFromTZData("host", data)
		if err != nil {
			return ""
		}
		now := time.Now()
		for i := 0; i <= 12; i++ {
			t := now.AddDate(0, i, 0)
			_, a := t.In(loc).Zone()
			_, b := t.In(actual).Zone()
			if a != b {
				return ""
			}
		}
	} else {
		return ""
	}
	return zone
}

func retryAfter(value string, now time.Time) time.Duration {
	const limit = time.Hour
	if n, err := strconv.ParseUint(strings.TrimSpace(value), 10, 64); err == nil {
		if n > 3600 {
			return limit
		}
		return time.Duration(n) * time.Second
	}
	if t, err := http.ParseTime(value); err == nil && t.After(now) {
		return min(limit, t.Sub(now))
	}
	return 0
}

func gatewayRetryDelay(err error, backoff time.Duration) time.Duration {
	var failure *httpStatusError
	if errors.As(err, &failure) && failure.retryAfter > 0 {
		return max(backoff, failure.retryAfter+randomDuration(0, 5*time.Second))
	}
	return backoff
}

// A local report can wake a normal poll, but cannot override rate limiting.
func (d *daemon) waitForRetry(delay time.Duration) bool {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-timer.C:
		return true
	case <-d.stop:
		return false
	}
}
