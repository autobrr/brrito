package cli

import (
	"context"
	"io"
	"io/fs"
	"slices"
	"strings"
	"testing"

	"github.com/autobrr/brrito/internal/desired"
	"github.com/autobrr/brrito/internal/engine"
	"github.com/autobrr/brrito/internal/host"
	"github.com/autobrr/brrito/internal/state"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// readDesired returns the instances brrito.toml lists.
func readDesired(t *testing.T, f *host.Fake) []desired.Instance {
	t.Helper()

	data, err := f.ReadFile(desiredPath)
	require.NoError(t, err)

	file, err := desired.Parse(desiredPath, data)
	require.NoError(t, err)

	return file.Instances
}

// writeDesired writes a file for brrito apply.
func writeDesired(t *testing.T, f *host.Fake, path, content string) {
	t.Helper()

	require.NoError(t, f.MkdirAll("/etc/brrito", 0o755))
	require.NoError(t, f.MkdirAll("/root", 0o700))
	require.NoError(t, f.WriteFile(path, []byte(content), 0o600))
}

func TestInstall_Desired(t *testing.T) {
	a, f := newTestApp(t)

	mustRun(t, a, "install", "demo", "--owner=ze0s")
	assert.Equal(t, []desired.Instance{{Recipe: "demo", Owner: "ze0s"}}, readDesired(t, f))

	info, err := f.Stat(desiredPath)
	require.NoError(t, err)
	assert.Equal(t, fs.FileMode(0o600), info.Mode.Perm())

	// The flags go into the entry, as they were given.
	mustRun(t, a, "install", "demo", "--owner=ze0s", "--name=second", "--set=port=7475")
	mustRun(t, a, "install", "torrent", "--owner=ze0s", "--version=5.3.0", "--set=libtorrent=1.2")

	assert.Equal(t, []desired.Instance{
		{Recipe: "demo", Owner: "ze0s"},
		{Recipe: "demo", Owner: "ze0s", Name: "second", Set: map[string]string{"port": "7475"}},
		{Recipe: "torrent", Owner: "ze0s", Version: "5.3.0", Set: map[string]string{"libtorrent": "1.2"}},
	}, readDesired(t, f))

	// An install that names neither keeps the version and the variant.
	assert.Equal(t, "ze0s/torrent 5.3.0 libtorrent=1.2 is up to date\n", mustRun(t, a, "install", "torrent", "--owner=ze0s"))

	mustRun(t, a, "install", "torrent", "--owner=ze0s", "--version=5.3.0", "--set=libtorrent=2.1")
	assert.Equal(t, desired.Instance{Recipe: "torrent", Owner: "ze0s", Version: "5.3.0", Set: map[string]string{"libtorrent": "2.1"}}, readDesired(t, f)[2])

	// A dry run changes nothing.
	mustRun(t, a, "install", "torrent", "--owner=ze0s", "--version=5.3.1", "--dry-run")
	assert.Equal(t, "5.3.0", readDesired(t, f)[2].Version)
}

func TestInstall_Desired_Failed(t *testing.T) {
	a, f := newTestApp(t)
	mustRun(t, a, "install", "demo", "--owner=ze0s")

	// An install that fails puts the file back too.
	_, err := run(t, a, "install", "torrent", "--owner=ze0s", "--version=4.0.0")
	require.EqualError(t, err, "recipe torrent has no version 4.0.0")
	assert.Equal(t, []desired.Instance{{Recipe: "demo", Owner: "ze0s"}}, readDesired(t, f))

	_, err = run(t, a, "install", "demo", "--owner=ze0s", "--set=port=nope")
	require.Error(t, err)
	assert.Equal(t, []desired.Instance{{Recipe: "demo", Owner: "ze0s"}}, readDesired(t, f))

	// The file says what an instance is, before the engine does.
	_, err = run(t, a, "install", "torrent", "--owner=ze0s", "--name=demo")
	require.EqualError(t, err, "could not add instance to /etc/brrito/brrito.toml: instance ze0s/demo is demo, not torrent")
}

// An install the engine refuses is refused before the file is written: a
// fresh machine gets no file, and a file someone wrote keeps its comments.
func TestInstall_Desired_Refused(t *testing.T) {
	a, f := newTestApp(t)

	_, err := run(t, a, "install", "demo", "--owner=ze0s", "--version=9.9.9")
	require.EqualError(t, err, "recipe demo has no version 9.9.9")

	_, err = f.Stat(desiredPath)
	require.ErrorIs(t, err, fs.ErrNotExist)

	mustRun(t, a, "install", "demo", "--owner=ze0s")

	commented := "# mine\n" + readFile(t, f, desiredPath)
	require.NoError(t, f.WriteFile(desiredPath, []byte(commented), 0o600))

	for _, args := range [][]string{
		{"install", "demo", "--owner=ze0s", "--version=9.9.9"},
		{"install", "demo", "--owner=ze0s", "--name=second", "--set=port=nope"},
		{"install", "site", "--owner=ze0s"},
	} {
		_, err := run(t, a, args...)
		require.Error(t, err, args)
		assert.Equal(t, commented, readFile(t, f, desiredPath), args)
	}

	// An install that fails on the machine still puts the file back.
	f.FailUnit("brrito-second.service")

	_, err = run(t, a, "install", "demo", "--owner=ze0s", "--name=second")
	require.ErrorIs(t, err, host.ErrUnitFailed)
	assert.Equal(t, []desired.Instance{{Recipe: "demo", Owner: "ze0s"}}, readDesired(t, f))
}

// A hook that fails on an instance that was there keeps the rest of the
// apply, and the file keeps what the install asked for.
func TestInstall_Desired_HookFailed(t *testing.T) {
	a, f := newTestApp(t)
	mustRun(t, a, "install", "hooked", "--owner=ze0s", "--name=demo")

	// State lost the hook's record, so the next apply runs it again.
	repo := state.NewRepo(f, stateDir)

	instance, err := repo.FindByKey(state.Key{Owner: "ze0s", Name: "demo"})
	require.NoError(t, err)

	instance.Resources = slices.DeleteFunc(instance.Resources, func(r state.Resource) bool { return r.Kind == "hook" })
	require.NoError(t, repo.Store(instance))

	f.OnRun(func(cmd host.Command) (host.Result, error) {
		if cmd.Name == "/bin/bash" {
			return host.Result{Stderr: "refused\n", ExitCode: 1}, nil
		}

		return host.Result{}, nil
	})

	_, err = run(t, a, "install", "hooked", "--owner=ze0s", "--name=demo", "--set=port=7476")

	var hookErr *engine.HookError
	require.ErrorAs(t, err, &hookErr)

	assert.Equal(t, []desired.Instance{{Recipe: "hooked", Owner: "ze0s", Name: "demo", Set: map[string]string{"port": "7476"}}}, readDesired(t, f))

	instance, err = repo.FindByKey(state.Key{Owner: "ze0s", Name: "demo"})
	require.NoError(t, err)
	assert.Equal(t, "7476", instance.Inputs["port"])
}

func TestInstall_Desired_Locked(t *testing.T) {
	a, f := newTestApp(t)
	require.NoError(t, f.MkdirAll(stateDir, 0o755))

	unlock, err := f.Lock(desiredLock)
	require.NoError(t, err)

	_, err = run(t, a, "install", "demo", "--owner=ze0s")
	require.ErrorIs(t, err, host.ErrLocked)

	_, err = run(t, a, "remove", "demo")
	require.ErrorIs(t, err, host.ErrLocked)

	_, err = run(t, a, "apply")
	require.ErrorIs(t, err, host.ErrLocked)

	require.NoError(t, unlock())
}

// An install or a remove that leaves the file as it was does not write it,
// so a comment in it stays.
func TestDesired_Unchanged(t *testing.T) {
	a, f := newTestApp(t)
	mustRun(t, a, "install", "demo", "--owner=ze0s", "--set=port=7474")

	data, err := f.ReadFile(desiredPath)
	require.NoError(t, err)

	commented := "# mine\n" + string(data)
	require.NoError(t, f.WriteFile(desiredPath, []byte(commented), 0o600))

	mustRun(t, a, "install", "demo", "--owner=ze0s")
	mustRun(t, a, "install", "demo", "--owner=ze0s", "--set=port=7474")
	assert.Equal(t, commented, readFile(t, f, desiredPath))

	// An instance the file does not list leaves it alone on its remove too.
	mustRun(t, a, "install", "demo", "--owner=ze0s", "--name=second")
	require.NoError(t, f.WriteFile(desiredPath, []byte(commented), 0o600))

	mustRun(t, a, "remove", "second")
	assert.Equal(t, commented, readFile(t, f, desiredPath))
}

func readFile(t *testing.T, f *host.Fake, name string) string {
	t.Helper()

	data, err := f.ReadFile(name)
	require.NoError(t, err)

	return string(data)
}

func TestRemove_Desired(t *testing.T) {
	a, f := newTestApp(t)
	mustRun(t, a, "install", "demo", "--owner=ze0s")
	mustRun(t, a, "install", "demo", "--owner=ze0s", "--name=second")

	// A remove that fails leaves the entry, so no later apply removes what
	// is still there.
	unlock, err := f.Lock(stateDir + "/lock")
	require.NoError(t, err)

	_, err = run(t, a, "remove", "demo", "--purge")
	require.ErrorIs(t, err, host.ErrLocked)
	assert.Equal(t, []desired.Instance{{Recipe: "demo", Owner: "ze0s"}, {Recipe: "demo", Owner: "ze0s", Name: "second"}}, readDesired(t, f))

	require.NoError(t, unlock())

	mustRun(t, a, "remove", "demo")
	assert.Equal(t, []desired.Instance{{Recipe: "demo", Owner: "ze0s", Name: "second"}}, readDesired(t, f))
}

// cancelBeforeRemove cancels the command's context as the remove starts, as
// a Ctrl-C then does.
type cancelBeforeRemove struct {
	engineService

	cancel func()
}

func (c cancelBeforeRemove) Remove(ctx context.Context, key state.Key, purge bool) error {
	c.cancel()

	return c.engineService.Remove(ctx, key, purge)
}

// A remove canceled before its first step puts the entry back, as the app is
// all there.
func TestRemove_Desired_Canceled(t *testing.T) {
	a, f := newTestApp(t)
	mustRun(t, a, "install", "demo", "--owner=ze0s")

	e, err := a.engine()
	require.NoError(t, err)

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	a.engine = func() (engineService, error) { return cancelBeforeRemove{engineService: e, cancel: cancel}, nil }

	command := newRootCommand(a)
	command.SetOut(io.Discard)
	command.SetErr(io.Discard)
	command.SetArgs([]string{"remove", "demo", "--purge"})

	err = execute(ctx, command)
	require.ErrorIs(t, err, context.Canceled)
	assert.NotContains(t, err.Error(), "did not finish")

	assert.Equal(t, []desired.Instance{{Recipe: "demo", Owner: "ze0s"}}, readDesired(t, f))
	assert.Equal(t, host.UnitActive, f.Unit(testUnit).Active)
}

// A remove that fails partway leaves the entry out, so the next apply takes
// the rest and does not install it again.
func TestRemove_Desired_Partway(t *testing.T) {
	a, f := newTestApp(t)
	mustRun(t, a, "install", "demo", "--owner=ze0s")

	// A directory in place of the config file stops the purge after the
	// unit went.
	require.NoError(t, f.Remove(testConfig+"/config.toml"))
	require.NoError(t, f.MkdirAll(testConfig+"/config.toml/kept", 0o755))

	_, err := run(t, a, "remove", "demo", "--purge")
	require.ErrorContains(t, err, "the remove of ze0s/demo did not finish: brrito remove demo --purge takes the rest, and a brrito apply before it keeps the config and data: ")
	assert.Empty(t, readDesired(t, f))

	out := mustRun(t, a, "apply")
	assert.True(t, strings.HasSuffix(out, "ze0s/demo is removed\n"), out)
	assert.NotContains(t, out, "is installed")
	assert.Empty(t, listed(t, a))
}

func TestApply(t *testing.T) {
	a, f := newTestApp(t)
	writeDesired(t, f, desiredPath, `
schema = 1

[[instance]]
recipe = "demo"
owner  = "ze0s"

[[instance]]
recipe = "torrent"
owner  = "ze0s"
set    = { libtorrent = "1.2" }
`)

	// The newest version with the variant is what an instance gets, as with
	// brrito install.
	out := mustRun(t, a, "apply")
	assert.Contains(t, out, "ze0s/demo 2.0.0 is installed\n")
	assert.Contains(t, out, "ze0s/torrent 5.3.0 libtorrent=1.2 is installed\n")

	// A second apply changes nothing.
	assert.Equal(t, `wait up to 1m for http://127.0.0.1:7474/healthz
ze0s/demo 2.0.0 is up to date
ze0s/torrent 5.3.0 libtorrent=1.2 is up to date
`, mustRun(t, a, "apply"))

	// An instance the file stops listing goes, and its config stays.
	writeDesired(t, f, desiredPath, "schema = 1\n\n[[instance]]\nrecipe = \"torrent\"\nowner = \"ze0s\"\nset = { libtorrent = \"1.2\" }\n")

	assert.Equal(t, `ze0s/torrent 5.3.0 libtorrent=1.2 is up to date
remove ze0s/demo
`, mustRun(t, a, "apply", "--dry-run"))

	out = mustRun(t, a, "apply")
	assert.True(t, strings.HasSuffix(out, "keep file /home/ze0s/.config/demo/config.toml\nkeep dir /home/ze0s/.config/demo\ndelete artifact /var/lib/brrito/instances/ze0s/demo/current\nkeep package ca-certificates\nze0s/demo is removed\n"), out)

	_, err := f.Stat(testConfig + "/config.toml")
	require.NoError(t, err)

	assert.Equal(t, []string{"torrent"}, listed(t, a))
}

// listed returns the names of the instances brrito list prints.
func listed(t *testing.T, a *app) []string {
	t.Helper()

	rows := lines(mustRun(t, a, "list"))[1:]
	names := make([]string, 0, len(rows))

	for _, line := range rows {
		names = append(names, strings.Fields(line)[0])
	}

	return names
}

func TestApply_DryRun(t *testing.T) {
	a, f := newTestApp(t)
	writeDesired(t, f, "/root/brrito.toml", "schema = 1\n\n[[instance]]\nrecipe = \"demo\"\nowner = \"ze0s\"\n")

	assert.Equal(t, "ze0s/demo 2.0.0\n"+indent(wantSteps), mustRun(t, a, "apply", "--config=/root/brrito.toml", "--dry-run"))

	// It writes nothing, not even the file --config names.
	_, err := f.Stat(stateDir)
	require.ErrorIs(t, err, fs.ErrNotExist)

	_, err = f.Stat(desiredPath)
	require.ErrorIs(t, err, fs.ErrNotExist)

	out := mustRun(t, a, "apply", "--config=/root/brrito.toml", "--dry-run", "--output=json")
	assert.Contains(t, out, `"owner":"ze0s","name":"demo","recipe":"demo","source":"prebuilt","version":"2.0.0"`)
}

func indent(text string) string {
	var b strings.Builder

	for _, line := range lines(text) {
		b.WriteString("  " + line + "\n")
	}

	return b.String()
}

func TestApply_DryRun_JSONRemove(t *testing.T) {
	a, f := newTestApp(t)
	mustRun(t, a, "install", "demo", "--owner=ze0s")
	writeDesired(t, f, desiredPath, "schema = 1\n")

	assert.JSONEq(t, `{"owner":"ze0s","name":"demo","remove":true}`, mustRun(t, a, "apply", "--dry-run", "--output=json"))
}

func TestApply_Config(t *testing.T) {
	a, f := newTestApp(t)
	writeDesired(t, f, "/root/brrito.toml", "schema = 1\n\n[[instance]]\nrecipe = \"demo\"\nowner = \"ze0s\"\nset = { port = 7480 }\n")

	mustRun(t, a, "apply", "--config=/root/brrito.toml")

	// The file becomes the machine's.
	assert.Equal(t, []desired.Instance{{Recipe: "demo", Owner: "ze0s", Set: map[string]string{"port": "7480"}}}, readDesired(t, f))

	// A broken file changes nothing.
	writeDesired(t, f, "/root/brrito.toml", "schema = 1\n\n[[instance]]\nrecipe = \"demo\"\n")

	_, err := run(t, a, "apply", "--config=/root/brrito.toml")
	require.EqualError(t, err, "invalid /root/brrito.toml: invalid instance 1: no owner")
	assert.Equal(t, "7480", readDesired(t, f)[0].Set["port"])
}

func TestApply_FirstFile(t *testing.T) {
	a, f := newTestApp(t)
	mustRun(t, a, "install", "demo", "--owner=ze0s")
	mustRun(t, a, "install", "demo", "--owner=ze0s", "--name=second")
	mustRun(t, a, "install", "torrent", "--owner=ze0s", "--version=5.3.0", "--set=libtorrent=1.2")

	// A machine that brrito set up before it kept the file.
	require.NoError(t, f.Remove(desiredPath))

	assert.Equal(t, `wait up to 1m for http://127.0.0.1:7474/healthz
ze0s/demo 2.0.0 is up to date
wait up to 1m for http://127.0.0.1:7475/healthz
ze0s/second 2.0.0 is up to date
ze0s/torrent 5.3.0 libtorrent=1.2 is up to date
`, mustRun(t, a, "apply"))

	// What the recipe makes of a value left out stays out: the first port,
	// and not the one taken past it. So does the version, which would hold
	// every instance on what it runs through each upgrade.
	assert.Equal(t, []desired.Instance{
		{Recipe: "demo", Owner: "ze0s"},
		{Recipe: "demo", Owner: "ze0s", Name: "second", Set: map[string]string{"port": "7475"}},
		{Recipe: "torrent", Owner: "ze0s", Set: map[string]string{"libtorrent": "1.2"}},
	}, readDesired(t, f))
}

func TestApply_FailedKeepsUnlisted(t *testing.T) {
	a, f := newTestApp(t)
	mustRun(t, a, "install", "demo", "--owner=ze0s")

	// A file that lists a new instance and leaves out the one that is
	// there, as a typo in a name does.
	writeDesired(t, f, desiredPath, `
schema = 1

[[instance]]
recipe = "demo"
owner  = "ze0s"
name   = "second"

[[instance]]
recipe = "nope"
owner  = "ze0s"
`)

	// A dry run shows the same.
	out, err := run(t, a, "apply", "--dry-run")
	require.ErrorContains(t, err, "removed none of ze0s/demo, which /etc/brrito/brrito.toml does not list, since not every instance applied")
	assert.NotContains(t, out, "remove ze0s/demo")

	_, err = run(t, a, "apply")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "could not find recipe")
	assert.Contains(t, err.Error(), "removed none of ze0s/demo, which /etc/brrito/brrito.toml does not list, since not every instance applied")

	assert.Equal(t, []string{"demo", "second"}, listed(t, a))
}

func TestApply_SecretEnv(t *testing.T) {
	a, f := newTestApp(t)
	mustRun(t, a, "install", "keeper", "--owner=ze0s")

	kept := mustRun(t, a, "secret", "keeper", "password")

	writeDesired(t, f, desiredPath, `
schema = 1

[[instance]]
recipe = "keeper"
owner  = "ze0s"

[[instance]]
recipe = "keeper"
owner  = "ze0s"
name   = "keeper2"
`)

	// The environment gives the new instance its password, and the one that
	// is installed keeps its own.
	a.environ = []string{"BRRITO_SECRET_PASSWORD=from-the-environment"}

	mustRun(t, a, "apply")
	assert.Equal(t, kept, mustRun(t, a, "secret", "keeper", "password"))
	assert.Equal(t, "from-the-environment\n", mustRun(t, a, "secret", "keeper2", "password"))

	// So does one that a remove without --purge left its secrets, when the
	// file lists it again.
	mustRun(t, a, "remove", "keeper")
	mustRun(t, a, "install", "keeper", "--owner=ze0s")
	assert.Equal(t, kept, mustRun(t, a, "secret", "keeper", "password"))

	assert.Equal(t, state.Key{Owner: "ze0s", Name: "keeper2"}, desired.Instance{Recipe: "keeper", Owner: "ze0s", Name: "keeper2"}.Key())
}

// cancelAfterInstall cancels the command's context once the first install
// ends, as a Ctrl-C during it does.
type cancelAfterInstall struct {
	engineService

	cancel func()
}

func (c cancelAfterInstall) Install(ctx context.Context, req engine.Request) (*engine.Plan, error) {
	defer c.cancel()

	return c.engineService.Install(ctx, req)
}

// A canceled apply starts no other instance, and removes none.
func TestApply_Canceled(t *testing.T) {
	tests := []struct {
		name    string
		entries string
		wantErr []string
	}{
		{
			name:    "before_an_instance",
			entries: "\n[[instance]]\nrecipe = \"keeper\"\nowner = \"ze0s\"\n",
			wantErr: []string{
				"applied none of ze0s/keeper: context canceled",
				"removed none of ze0s/demo, which /etc/brrito/brrito.toml does not list, since not every instance applied",
			},
		},
		{
			name:    "before_the_removes",
			wantErr: []string{"removed none of ze0s/demo: context canceled"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a, f := newTestApp(t)
			mustRun(t, a, "install", "demo", "--owner=ze0s")

			writeDesired(t, f, desiredPath, "schema = 1\n\n[[instance]]\nrecipe = \"demo\"\nowner = \"ze0s\"\nname = \"second\"\n"+tt.entries)

			e, err := a.engine()
			require.NoError(t, err)

			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()

			a.engine = func() (engineService, error) { return cancelAfterInstall{engineService: e, cancel: cancel}, nil }

			command := newRootCommand(a)
			command.SetOut(io.Discard)
			command.SetErr(io.Discard)
			command.SetArgs([]string{"apply"})

			err = execute(ctx, command)
			require.ErrorIs(t, err, context.Canceled)

			for _, want := range tt.wantErr {
				assert.ErrorContains(t, err, want)
			}

			a.engine = func() (engineService, error) { return e, nil }
			assert.Equal(t, []string{"demo", "second"}, listed(t, a))
		})
	}
}
