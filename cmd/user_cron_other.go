//go:build !linux

package cmd

import (
	"errors"

	"github.com/croncommander/cc-agent/internal/protocol"
)

var errUserCron = errors.New("the systemd user crontab service requires Linux")

func publishUserCron(string, []protocol.JobDefinition, string, spoolPolicy) error {
	return errUserCron
}

func listUserCron(string) ([]byte, error) {
	return nil, errUserCron
}
