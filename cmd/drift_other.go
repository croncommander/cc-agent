//go:build !linux

package cmd

// System-file observation v1 requires the Linux descriptor and owner checks.
func trustedDriftState(string) bool { return false }

func readManagedFile(string) ([]byte, string) { return nil, "UNSAFE_SOURCE" }
