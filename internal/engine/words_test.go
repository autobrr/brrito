package engine

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/autobrr/brrito/internal/host"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// envPodman turns on the run of this file's test against the machine's own
// Podman and systemd, as root. It pulls an image and runs a container under
// a unit named brrito-words.
const envPodman = "BRRITO_TEST_PODMAN"

const (
	wordsUnit  = "brrito-words.service"
	wordsPath  = "/etc/containers/systemd/brrito-words.container"
	wordsImage = "ghcr.io/autobrr/autobrr:v1.92.0@sha256:31e3bddf14c9e9ade98610b3f105626dbc67e99b9574e03f3c3866dac01f5fb4"
)

// wordsScript prints each argument and each variable W<n> it was started
// with, between brackets so that a space at either end shows.
const wordsScript = `#!/bin/sh
out=/words/out
: >"$out.tmp"
for arg in "$@"; do printf 'arg=[%s]\n' "$arg" >>"$out.tmp"; done
n=0
while [ "$n" -lt "$WORDS" ]; do
  eval "value=\$W$n"
  printf 'env=[%s]\n' "$value" >>"$out.tmp"
  n=$((n + 1))
done
mv "$out.tmp" "$out"
`

// words are values that a unit file, Quadlet or systemd reads as syntax of
// their own when they are not quoted for each.
var words = []string{
	"plain",
	"a b",
	" spaces at both ends ",
	`say "hi"`,
	`it's`,
	`C:\demo\new`,
	`ends with a backslash\`,
	`\"`,
	"100%",
	"%n %H %%",
	"$HOME ${HOME} $$ $",
	"a;b",
	"; first",
	"#hash",
	"key=value=more",
	"`tick` !bang *star ~tilde",
	"--flag=x y",
	"é ü 日本",
	"{{inputs.port}}",
	"-",
}

// A value that goes through quadletWord reaches the program in the
// container as it is, as an argument and as a variable: through Quadlet,
// which writes the unit, and systemd, which reads it.
func TestQuadletWord_Local(t *testing.T) {
	if os.Getenv(envPodman) != "1" {
		t.Skipf("set %s=1 to pull an image and run a container on this machine", envPodman)
	}

	ctx := t.Context()
	h := host.NewLocal()

	// A directory under /tmp is private to a service on some machines.
	dir := "/var/lib/brrito-words"
	require.NoError(t, os.MkdirAll(dir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "print.sh"), []byte(wordsScript), 0o755)) //nolint:gosec // A script has to be executable.

	t.Cleanup(func() {
		// The test's context is done by now.
		ctx := context.WithoutCancel(ctx)

		_ = h.StopUnit(ctx, wordsUnit)
		_ = os.Remove(wordsPath)
		_ = h.ReloadUnits(ctx)
		_ = os.RemoveAll(dir)
	})

	var file strings.Builder

	file.WriteString("[Container]\nImage=" + wordsImage + "\nContainerName=brrito-words\nNetwork=none\nUser=0\n")
	file.WriteString("Volume=" + dir + ":/words\nPodmanArgs=--entrypoint=/bin/sh\n")
	file.WriteString("Environment=WORDS=" + strconv.Itoa(len(words)) + "\n")

	args := make([]string, 0, 1+len(words))
	args = append(args, `"/words/print.sh"`)

	for n, value := range words {
		variable, err := quadletWord("W" + strconv.Itoa(n) + "=" + value)
		require.NoError(t, err)

		file.WriteString("Environment=" + variable + "\n")

		arg, err := quadletWord(value)
		require.NoError(t, err)

		args = append(args, arg)
	}

	file.WriteString("Exec=" + strings.Join(args, " ") + "\n")

	reason, err := h.QuadletCheck(ctx, filepath.Base(wordsPath), []byte(file.String()))
	require.NoError(t, err)
	require.Empty(t, reason, "%s", file.String())

	require.NoError(t, h.PullImage(ctx, wordsImage))
	require.NoError(t, os.MkdirAll(filepath.Dir(wordsPath), 0o755))
	require.NoError(t, os.WriteFile(wordsPath, []byte(file.String()), 0o644)) //nolint:gosec // A unit file is public.
	require.NoError(t, h.ReloadUnits(ctx))
	require.NoError(t, h.StartUnit(ctx, wordsUnit))

	out := filepath.Join(dir, "out")

	require.Eventually(t, func() bool {
		_, err := os.Stat(out)

		return err == nil
	}, time.Minute, 100*time.Millisecond, "the container printed nothing:\n%s", file.String())

	data, err := os.ReadFile(out)
	require.NoError(t, err)

	want := make([]string, 0, 2*len(words))
	for _, value := range words {
		want = append(want, "arg=["+value+"]")
	}

	for _, value := range words {
		want = append(want, "env=["+value+"]")
	}

	assert.Equal(t, want, strings.Split(strings.TrimSuffix(string(data), "\n"), "\n"), "%s", file.String())
}
