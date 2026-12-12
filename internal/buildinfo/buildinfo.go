package buildinfo

import (
	"encoding/json/v2"
	"fmt"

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
