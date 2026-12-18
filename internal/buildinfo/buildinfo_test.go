package buildinfo

import (
	"runtime/debug"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestRevision(t *testing.T) {
	const stamped = "0123456789abcdef0123456789abcdef01234567"

	tests := []struct {
		name         string
		settings     []debug.BuildSetting
		wantCommit   string
		wantModified bool
	}{
		{"stamped", []debug.BuildSetting{{Key: "vcs", Value: "git"}, {Key: "vcs.revision", Value: stamped}, {Key: "vcs.modified", Value: "false"}}, stamped, false},
		{"stamped_with_changes", []debug.BuildSetting{{Key: "vcs.revision", Value: stamped}, {Key: "vcs.modified", Value: "true"}}, stamped, true},
		{"not_stamped", []debug.BuildSetting{{Key: "GOARCH", Value: "amd64"}}, "abc1234", false},
		// Changes say nothing without the commit they are changes to.
		{"changes_alone", []debug.BuildSetting{{Key: "vcs.modified", Value: "true"}}, "abc1234", false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			commit, modified := revision(tt.settings, "abc1234")
			assert.Equal(t, tt.wantCommit, commit)
			assert.Equal(t, tt.wantModified, modified)
		})
	}
}
