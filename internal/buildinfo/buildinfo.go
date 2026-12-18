package buildinfo

import (
	"encoding/json/v2"
	"fmt"
	"runtime/debug"

	"github.com/autobrr/brrito/pkg/errors"
)

// Set at build time with -ldflags.
var (
	Version = "dev"
	Commit  = ""
	Date    = ""
)

type buildInfo struct {
	Version string `json:"version"`
	Commit  string `json:"commit"`
	Date    string `json:"date"`
}

func String() string {
	return fmt.Sprintf("Version: %v\nCommit: %v\nBuild date: %s\n", Version, Commit, Date)
}

func JSON() ([]byte, error) {
	i := buildInfo{
		Version: Version,
		Commit:  Commit,
		Date:    Date,
	}

	data, err := json.Marshal(i)
	if err != nil {
		return nil, errors.Wrap(err, "could not marshal buildinfo")
	}

	return data, nil
}

// Revision returns the commit brrito was compiled from, and whether that
// checkout had changes the commit does not hold, which an untracked file is
// too. It is what the Go toolchain stamped into the program, the whole
// hash, and Commit when it stamped none, as with -buildvcs=false or outside
// a checkout.
func Revision() (commit string, modified bool) {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return Commit, false
	}

	return revision(info.Settings, Commit)
}

func revision(settings []debug.BuildSetting, fallback string) (commit string, modified bool) {
	for _, setting := range settings {
		switch setting.Key {
		case "vcs.revision":
			commit = setting.Value
		case "vcs.modified":
			modified = setting.Value == "true"
		}
	}

	if commit == "" {
		return fallback, false
	}

	return commit, modified
}
