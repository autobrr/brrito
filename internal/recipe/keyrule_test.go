package recipe

import (
	"regexp"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

// The schema's pattern for a duration is written by hand, so it is held to
// time.ParseDuration, which the decoder calls.
func TestDuration_JSONSchema(t *testing.T) {
	pattern := regexp.MustCompile(durationPattern)

	for _, text := range []string{
		"0", "+0", "-0", "5m", "90s", "1h30m", "1.5h", ".5s", "1.s", "300ms", "10us", "10µs", "10μs", "7ns", "-5m",
		"", "5", "5 m", "5 minutes", "5M", "m", ".s", "5m ", " 5m", "1d", "0s0", "+", "--5m", "1e3s",
	} {
		_, err := time.ParseDuration(text)
		assert.Equal(t, err == nil, pattern.MatchString(text), "%q", text)
	}

	assert.Equal(t, durationPattern, Duration{}.JSONSchema()["pattern"])
}

func TestKeyRules_ValidatorLists(t *testing.T) {
	rules := KeyRules()

	assert.Equal(t, []string{"string", "port", "instance"}, rules["Input.Type"].Enum)
	assert.Equal(t, []string{"plain", "qbittorrent-pbkdf2", "bcrypt", "deluge-sha1"}, rules["Secret.Form"].Enum)
	assert.Equal(t, []string{"toml", "xml", "qt-ini", "json", "text"}, rules["File.Format"].Enum)
	assert.Equal(t, Releases, rules["Recipe.Unsupported"].Keys.Enum)
	assert.Same(t, rxpRecipeName, rules["Recipe.Name"].Pattern)
}
