package resource

import (
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
	"time"

	"github.com/autobrr/brrito/internal/host"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The tests here run on the real file system. It has pipes, which host.Fake
// has not, and it is the kernel that reads a symlink.

func localOwner() Owner {
	return Owner{UID: os.Getuid(), GID: os.Getgid()}
}

func TestLocal_File_Pipe(t *testing.T) {
	name := filepath.Join(t.TempDir(), "config.toml")
	require.NoError(t, syscall.Mkfifo(name, 0o600))

	file := NewFile(host.NewLocal(), name, []byte(testContent), ModeManaged, 0o600, localOwner())

	// Diff runs apart, so one that opens the pipe fails the test and does
	// not hang it.
	done := make(chan error, 1)

	go func() {
		_, err := file.Diff(t.Context())
		done <- err
	}()

	select {
	case err := <-done:
		assert.EqualError(t, err, "could not use "+name+" as a file: something that is no file is in the way")

	case <-time.After(5 * time.Second):
		// A writer lets the read go.
		if w, err := os.OpenFile(name, os.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil {
			_ = w.Close()
		}

		t.Fatal("Diff waits for a writer on the pipe")
	}

	snapshot, err := file.Snapshot(t.Context())
	require.NoError(t, err)
	assert.JSONEq(t, `{"exists":true,"kept":true}`, string(snapshot))
}

func TestLocal_Links(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root owns all it makes, so no link of its own leads out of that")
	}

	h := host.NewLocal()
	owner := localOwner()

	t.Run("leads_out", func(t *testing.T) {
		config := filepath.Join(t.TempDir(), ".config")
		// The top of the file system is root's on every machine.
		require.NoError(t, os.Symlink("/", config))

		configDir := filepath.Join(config, "autobrr")
		wantErr := "could not use " + configDir + ": the symlink " + config + " leads out of what user " + strconv.Itoa(owner.UID) + " owns"

		d := NewDir(h, configDir, 0o700, owner)

		_, err := d.Diff(t.Context())
		require.EqualError(t, err, wantErr)
		assert.EqualError(t, d.Apply(t.Context()), wantErr)

		file := NewFile(h, filepath.Join(configDir, "config.toml"), []byte(testContent), ModeManaged, 0o600, owner)

		_, err = file.Diff(t.Context())
		require.EqualError(t, err, wantErr)
		assert.EqualError(t, file.Apply(t.Context()), wantErr)
	})

	t.Run("stays_with_the_owner", func(t *testing.T) {
		disk := t.TempDir()
		config := filepath.Join(t.TempDir(), ".config")
		require.NoError(t, os.Symlink(disk, config))

		configDir := filepath.Join(config, "autobrr")

		d := NewDir(h, configDir, 0o700, owner)
		require.NoError(t, d.Apply(t.Context()))

		file := NewFile(h, filepath.Join(configDir, "config.toml"), []byte(testContent), ModeManaged, 0o600, owner)
		require.NoError(t, file.Apply(t.Context()))

		data, err := os.ReadFile(filepath.Join(disk, "autobrr", "config.toml"))
		require.NoError(t, err)
		assert.Equal(t, testContent, string(data))
	})
}

// A script that traces itself prints a secret quoted, and one bash cannot
// print in the locale as octal escapes. None of it reaches the hook's error.
func TestLocal_Hook_TracedSecrets(t *testing.T) {
	current, err := user.Current()
	require.NoError(t, err)

	// TestHook_Output has a backslash, which the script below would have to
	// escape for JSON before the quote.
	secrets := []string{"it's-a-secret-pw", "pässwörd-secret-pw", `a'b"c-secret-pw`}

	scripts := map[string]string{
		"quoted":    `: "X-Pw: $ONE"`,
		"non_ascii": `: "X-Pw: $TWO"`,
		// JSON quoted, then quoted by bash.
		"json": `body="{\"password\": \"${THREE//\"/\\\"}\"}"`,
		// A word with a line break, which bash 5.3 quotes as $'...'.
		"line_break": `v="$ONE"$'\n'200; w="$THREE"$'\n'200`,
	}

	for name, line := range scripts {
		t.Run(name, func(t *testing.T) {
			h := NewHook(host.NewLocal(), "post_install", HookScript{
				Script:  "#!/bin/bash\nset -x\n" + line + "\nexit 1\n",
				User:    host.User{Name: current.Username, Home: t.TempDir()},
				Env:     []string{"ONE=" + secrets[0], "TWO=" + secrets[1], "THREE=" + secrets[2]},
				Timeout: time.Minute,
				Secrets: secrets,
			}, false)

			err := h.Apply(t.Context())
			require.ErrorContains(t, err, "[secret]")
			assert.NotContains(t, err.Error(), "secret-pw")
		})
	}
}
