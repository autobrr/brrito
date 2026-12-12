package proxy

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestChallengeFile(t *testing.T) {
	assert.Equal(t, "/var/lib/brrito/acme-challenge/abc_DEF-123", ChallengeFile("abc_DEF-123"))
}
