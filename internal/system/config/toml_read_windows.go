//go:build windows

package config

import "supercli/internal/system/atomicfile"

// readConfigFile opens config.toml with every share mode (a concurrent save
// can replace it while it is read; the reader keeps the old content) and
// retries briefly while the file is being replaced.
func readConfigFile(path string) ([]byte, error) { return atomicfile.ReadFile(path) }
