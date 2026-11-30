package mcp

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"time"
)

// SeedDetectedPortableProfiles installs tiny manifests for supported MCP
// executables that are already present. It never downloads software and never
// starts a process. This lets a user drop one binary into the portable package
// folder without hand-writing configuration.
func SeedDetectedPortableProfiles(dataDir string) error {
	return seedObscuraProfile(dataDir)
}

// obscuraOnPath remembers, per PATH value, whether "obscura" is on PATH. The
// profile is seeded every time a loop is built (each chat turn); a fresh
// exec.LookPath there scanned every PATH directory with every PATHEXT
// extension each time - about 120 file checks per turn, 400 000 in one run
// of the webgui tests, whose file log Go's test cache then had to resolve
// for minutes. A changed PATH, or five minutes, checks again.
var obscuraLookup struct {
	sync.Mutex
	path  string
	at    time.Time
	found bool
}

func obscuraOnPath() bool {
	path := os.Getenv("PATH")
	obscuraLookup.Lock()
	defer obscuraLookup.Unlock()
	if !obscuraLookup.at.IsZero() && obscuraLookup.path == path && time.Since(obscuraLookup.at) < 5*time.Minute {
		return obscuraLookup.found
	}
	_, err := exec.LookPath("obscura")
	obscuraLookup.path, obscuraLookup.at, obscuraLookup.found = path, time.Now(), err == nil
	return obscuraLookup.found
}

func seedObscuraProfile(dataDir string) error {
	pkgDir := filepath.Join(dataDir, PortableDirName, "obscura")
	manifestPath := filepath.Join(pkgDir, ManifestName)
	if _, err := os.Stat(manifestPath); err == nil {
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}

	localName := "obscura"
	if runtime.GOOS == "windows" {
		localName += ".exe"
	}
	if !fileExists(filepath.Join(pkgDir, localName)) && !obscuraOnPath() {
		return nil
	}
	if err := os.MkdirAll(pkgDir, 0o755); err != nil {
		return err
	}

	const manifest = `schema = 1
name = "obscura"
description = "On-demand browser automation and web inspection through Obscura"
command = "obscura"
args = ["mcp"]
tags = ["browser", "web", "automation", "portable"]
`
	f, err := os.OpenFile(manifestPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if errors.Is(err, os.ErrExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if _, err := f.WriteString(manifest); err != nil {
		_ = f.Close()
		_ = os.Remove(manifestPath)
		return err
	}
	return f.Close()
}
