package resource

import (
	"context"
	"io/fs"
	"strings"
	"testing"

	"github.com/autobrr/brrito/internal/host"
	"github.com/autobrr/brrito/pkg/errors"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	testProxyUnit  = "nginx.service"
	testRoute      = "/etc/nginx/brrito/routes/autobrr.conf"
	testSite       = "/etc/nginx/sites-enabled/default"
	testSiteTarget = "/etc/nginx/sites-available/default"
)

var (
	rootOwner = Owner{}

	// testProxyCheck is the command the proxy of the tests checks its
	// config with, as nginx's kind gives it.
	testProxyCheck = ProxyCheck{Command: host.Command{Name: "/usr/sbin/nginx", Args: []string{"-t", "-q"}}}
)

// testCheckOf gives the check of the proxy that runs as a unit, as the
// engine does for a resource from state.
func testCheckOf(unit string) ProxyCheck {
	if unit != testProxyUnit {
		return ProxyCheck{}
	}

	return testProxyCheck
}

// newProxyHost returns a machine with nginx installed and, if running says
// so, started. Its nginx refuses a config in which a file brrito wrote, or the
// default site while it is on, says "broken".
func newProxyHost(t *testing.T, running bool) *host.Fake {
	t.Helper()

	f := newPackagedHost(t, running)
	installPackage(t, f)

	require.NoError(t, f.MkdirAll("/etc/nginx/sites-available", 0o755))
	require.NoError(t, f.MkdirAll("/etc/nginx/sites-enabled", 0o755))
	require.NoError(t, f.WriteFile(testSiteTarget, []byte("server {}\n"), 0o644))
	require.NoError(t, f.Symlink(testSiteTarget, testSite))

	f.OnRun(func(cmd host.Command) (host.Result, error) {
		if cmd.String() != "/usr/sbin/nginx -t -q" {
			return host.Result{}, nil
		}

		for _, name := range []string{testRoute, testSite} {
			if data, err := f.ReadFile(name); err == nil && strings.Contains(string(data), "broken") {
				return host.Result{ExitCode: 1, Stderr: "nginx: [emerg] unknown directive \"broken\" in " + name + ":1\nnginx: configuration file /etc/nginx/nginx.conf test failed\n"}, nil
			}
		}

		return host.Result{}, nil
	})

	return f
}

// tests counts the times nginx was asked to test its config.
func tests(f *host.Fake) int {
	n := 0

	for _, cmd := range f.Commands() {
		if cmd.Name == "/usr/sbin/nginx" {
			n++
		}
	}

	return n
}

func newRoute(f *host.Fake, content string) *ProxyFile {
	return NewProxyFile(f, f, testProxyCheck, testProxyUnit, testRoute, []byte(content), 0o644, rootOwner)
}

func TestProxyFile(t *testing.T) {
	f := newProxyHost(t, true)
	p := newRoute(f, "location /autobrr/ {}\n")

	assert.Equal(t, KindProxyFile, p.Kind())
	assert.Equal(t, testRoute, p.ID())
	assert.False(t, p.Stays(false))

	change, err := p.Diff(t.Context())
	require.NoError(t, err)
	assert.Equal(t, Change{Action: ActionCreate}, change)

	// nginx tests the config with the file in it, and then reads it.
	require.NoError(t, p.Apply(t.Context()))
	assert.Equal(t, "location /autobrr/ {}\n", string(mustRead(t, f, testRoute)))
	assert.Equal(t, 1, tests(f))
	assert.Equal(t, 1, f.Unit(testProxyUnit).Reloads)

	info, err := f.Stat(testRoute)
	require.NoError(t, err)
	assert.Equal(t, fs.FileMode(0o644), info.Mode.Perm())
	assert.Zero(t, info.UID)

	change, err = p.Diff(t.Context())
	require.NoError(t, err)
	assert.Equal(t, Change{Action: ActionNone}, change)

	// A file that is as it should be costs nginx nothing.
	require.NoError(t, p.Apply(t.Context()))
	assert.Equal(t, 1, tests(f))
	assert.Equal(t, 1, f.Unit(testProxyUnit).Reloads)

	// State keeps the unit and the file's hash, and a file built from it
	// can be removed.
	attrs, err := p.Attrs()
	require.NoError(t, err)
	assert.Contains(t, string(attrs), `"unit":"nginx.service"`)
	assert.Contains(t, string(attrs), `"mode":"managed"`)

	loaded, err := LoadProxyFile(f, f, testCheckOf, testRoute, attrs)
	require.NoError(t, err)
	assert.Equal(t, testProxyUnit, loaded.Unit)

	change, err = loaded.Diff(t.Context())
	require.NoError(t, err)
	assert.Equal(t, Change{Action: ActionNone}, change)

	require.NoError(t, loaded.Delete(t.Context(), false))

	_, err = f.Stat(testRoute)
	require.ErrorIs(t, err, fs.ErrNotExist)
	assert.Equal(t, 2, tests(f))
	assert.Equal(t, 2, f.Unit(testProxyUnit).Reloads)
}

func mustRead(t *testing.T, f *host.Fake, name string) []byte {
	t.Helper()

	data, err := f.ReadFile(name)
	require.NoError(t, err)

	return data
}

// A file nginx refuses does not stay: nginx runs on with the config it had,
// and the next reload, brrito's or anyone's, finds that config.
func TestProxyFile_Apply_Refused(t *testing.T) {
	t.Run("a_new_file", func(t *testing.T) {
		f := newProxyHost(t, true)

		err := newRoute(f, "broken;\n").Apply(t.Context())
		require.EqualError(t, err, `nginx refuses its config with `+testRoute+`: nginx: [emerg] unknown directive "broken" in `+testRoute+`:1
nginx: configuration file /etc/nginx/nginx.conf test failed`)

		_, err = f.Stat(testRoute)
		require.ErrorIs(t, err, fs.ErrNotExist)

		// The directories it made for the file go with it.
		_, err = f.Stat("/etc/nginx/brrito")
		require.ErrorIs(t, err, fs.ErrNotExist)

		assert.Zero(t, f.Unit(testProxyUnit).Reloads)
	})

	t.Run("a_change_to_a_file", func(t *testing.T) {
		f := newProxyHost(t, true)

		require.NoError(t, newRoute(f, "location /autobrr/ {}\n").Apply(t.Context()))
		require.ErrorContains(t, newRoute(f, "broken;\n").Apply(t.Context()), "nginx refuses its config")

		assert.Equal(t, "location /autobrr/ {}\n", string(mustRead(t, f, testRoute)))
		assert.Equal(t, 1, f.Unit(testProxyUnit).Reloads)
	})

	t.Run("the_test_cannot_run", func(t *testing.T) {
		f := newProxyHost(t, true)
		f.OnRun(func(host.Command) (host.Result, error) { return host.Result{}, fs.ErrPermission })

		err := newRoute(f, "location /autobrr/ {}\n").Apply(t.Context())
		require.ErrorContains(t, err, "could not test the config of nginx")
		require.ErrorIs(t, err, fs.ErrPermission)

		_, err = f.Stat(testRoute)
		require.ErrorIs(t, err, fs.ErrNotExist)
	})
}

// A unit that does not run reads the config when it starts, so the file is
// tested and nothing is reloaded. With no nginx on the machine nothing reads
// the file, and nothing is there to test it.
func TestProxyFile_NoReload(t *testing.T) {
	t.Run("stopped", func(t *testing.T) {
		f := newProxyHost(t, false)
		p := newRoute(f, "location /autobrr/ {}\n")

		require.NoError(t, p.Apply(t.Context()))
		assert.Equal(t, 1, tests(f))
		assert.Zero(t, f.Unit(testProxyUnit).Reloads)

		require.ErrorContains(t, newRoute(f, "broken;\n").Apply(t.Context()), "nginx refuses its config")

		require.NoError(t, p.Delete(t.Context(), false))
		assert.Zero(t, f.Unit(testProxyUnit).Reloads)
	})

	t.Run("failed", func(t *testing.T) {
		f := newProxyHost(t, false)
		f.FailUnit(testProxyUnit)
		require.Error(t, f.StartUnit(t.Context(), testProxyUnit))

		require.NoError(t, newRoute(f, "location /autobrr/ {}\n").Apply(t.Context()))
		assert.Zero(t, f.Unit(testProxyUnit).Reloads)
	})

	t.Run("no_nginx", func(t *testing.T) {
		f := newProxyHost(t, true)
		p := newRoute(f, "broken;\n")

		f.RemovePackage("nginx")

		require.NoError(t, p.Apply(t.Context()))
		require.NoError(t, p.Delete(t.Context(), false))
		assert.Zero(t, tests(f))

		_, err := f.Stat(testRoute)
		require.ErrorIs(t, err, fs.ErrNotExist)
	})

	// The package is gone and its unit stays, which is nginx-common's until
	// an autoremove. Nothing reads the config, and there is no program to
	// test it with.
	t.Run("no_program", func(t *testing.T) {
		f := newProxyHost(t, false)
		f.OnRun(func(host.Command) (host.Result, error) { return host.Result{}, fs.ErrNotExist })

		p := newRoute(f, "location /autobrr/ {}\n")

		require.NoError(t, p.Apply(t.Context()))
		assert.Equal(t, "location /autobrr/ {}\n", string(mustRead(t, f, testRoute)))

		require.NoError(t, p.Delete(t.Context(), false))

		_, err := f.Stat(testRoute)
		require.ErrorIs(t, err, fs.ErrNotExist)
	})

	// Any other failure to ask nginx is an error, and an apply takes its
	// file back.
	t.Run("nginx_cannot_be_asked", func(t *testing.T) {
		f := newProxyHost(t, true)
		f.OnRun(func(host.Command) (host.Result, error) { return host.Result{}, errors.New("no memory") })

		p := newRoute(f, "location /autobrr/ {}\n")

		require.ErrorContains(t, p.Apply(t.Context()), "could not test the config of nginx")

		_, err := f.Stat(testRoute)
		require.ErrorIs(t, err, fs.ErrNotExist)
	})
}

// A file of brrito's goes even while nginx refuses its config for a file that
// is someone else's. The instance could not be removed otherwise, and nginx
// goes on with what it has in memory.
func TestProxyFile_Delete_Refused(t *testing.T) {
	f := newProxyHost(t, true)
	p := newRoute(f, "location /autobrr/ {}\n")

	require.NoError(t, p.Apply(t.Context()))
	require.NoError(t, f.WriteFile(testSiteTarget, []byte("broken;\n"), 0o644))

	reloads := f.Unit(testProxyUnit).Reloads

	require.NoError(t, p.Delete(t.Context(), false))

	_, err := f.Stat(testRoute)
	require.ErrorIs(t, err, fs.ErrNotExist)
	assert.Equal(t, reloads, f.Unit(testProxyUnit).Reloads, "nginx is not told to read a config it refuses")

	// A failure to reach systemd is still an error.
	require.NoError(t, f.WriteFile(testSiteTarget, []byte("server {}\n"), 0o644))
	require.NoError(t, p.Apply(t.Context()))
	require.NoError(t, f.StopUnit(t.Context(), testProxyUnit))
	require.NoError(t, p.Delete(t.Context(), false))
}

// An apply that was killed may have written the file and never told nginx.
// The next one tells it, though the file is as it should be.
func TestProxyFile_Reread(t *testing.T) {
	f := newProxyHost(t, true)
	p := newRoute(f, "location /autobrr/ {}\n")

	require.NoError(t, p.File.Apply(t.Context()))

	change, err := p.Diff(t.Context())
	require.NoError(t, err)
	assert.Equal(t, Change{Action: ActionNone}, change)

	require.NoError(t, p.Apply(t.Context()))
	assert.Zero(t, tests(f))
	assert.Zero(t, f.Unit(testProxyUnit).Reloads)

	p.Reread()

	require.NoError(t, p.Apply(t.Context()))
	assert.Equal(t, 1, tests(f))
	assert.Equal(t, 1, f.Unit(testProxyUnit).Reloads)

	// nginx refusing it is reported, and the file is not brrito's mistake to
	// take back: it is as it should be.
	require.NoError(t, f.WriteFile(testSiteTarget, []byte("broken;\n"), 0o644))
	require.ErrorContains(t, p.Apply(t.Context()), "nginx refuses its config with "+testRoute)
	assert.Equal(t, "location /autobrr/ {}\n", string(mustRead(t, f, testRoute)))
}

func TestProxyFile_Restore(t *testing.T) {
	t.Run("was_not_there", func(t *testing.T) {
		f := newProxyHost(t, true)
		p := newRoute(f, "location /autobrr/ {}\n")

		snapshot, err := p.Snapshot(t.Context())
		require.NoError(t, err)

		require.NoError(t, p.Apply(t.Context()))
		require.NoError(t, p.Restore(t.Context(), snapshot))

		_, err = f.Stat(testRoute)
		require.ErrorIs(t, err, fs.ErrNotExist)

		// nginx was told of the file and of its going.
		assert.Equal(t, 2, f.Unit(testProxyUnit).Reloads)
	})

	t.Run("was_another", func(t *testing.T) {
		f := newProxyHost(t, true)
		require.NoError(t, newRoute(f, "location /old/ {}\n").Apply(t.Context()))

		p := newRoute(f, "location /autobrr/ {}\n")

		snapshot, err := p.Snapshot(t.Context())
		require.NoError(t, err)

		require.NoError(t, p.Apply(t.Context()))

		// A brrito that was killed builds it again from state to undo it.
		attrs, err := p.Attrs()
		require.NoError(t, err)

		loaded, err := LoadProxyFile(f, f, testCheckOf, testRoute, attrs)
		require.NoError(t, err)
		require.NoError(t, loaded.Restore(t.Context(), snapshot))

		assert.Equal(t, "location /old/ {}\n", string(mustRead(t, f, testRoute)))
		assert.Equal(t, 3, f.Unit(testProxyUnit).Reloads)
	})

	// An apply that nginx refused took its file back already, and the undo
	// of that apply has nothing left to tell nginx.
	t.Run("as_it_was", func(t *testing.T) {
		f := newProxyHost(t, true)
		require.NoError(t, newRoute(f, "location /old/ {}\n").Apply(t.Context()))

		p := newRoute(f, "broken;\n")

		snapshot, err := p.Snapshot(t.Context())
		require.NoError(t, err)

		require.Error(t, p.Apply(t.Context()))

		asked := tests(f)

		require.NoError(t, p.Restore(t.Context(), snapshot))
		assert.Equal(t, "location /old/ {}\n", string(mustRead(t, f, testRoute)))
		assert.Equal(t, asked, tests(f))
		assert.Equal(t, 1, f.Unit(testProxyUnit).Reloads)
	})

	t.Run("nginx_refuses_what_was_there", func(t *testing.T) {
		f := newProxyHost(t, false)
		require.NoError(t, f.MkdirAll("/etc/nginx/brrito/routes", 0o755))
		require.NoError(t, f.WriteFile(testRoute, []byte("broken;\n"), 0o644))

		p := newRoute(f, "location /autobrr/ {}\n")

		snapshot, err := p.Snapshot(t.Context())
		require.NoError(t, err)

		require.NoError(t, p.Apply(t.Context()))

		// The file goes back all the same, and the error says what nginx
		// makes of it.
		require.ErrorContains(t, p.Restore(t.Context(), snapshot), "nginx refuses its config with the "+testRoute+" from before")
		assert.Equal(t, "broken;\n", string(mustRead(t, f, testRoute)))
	})
}

func TestLoadProxyFile_Errors(t *testing.T) {
	f := newProxyHost(t, true)

	_, err := LoadProxyFile(f, f, testCheckOf, testRoute, []byte(`{"unit":`))
	require.ErrorContains(t, err, "could not read proxy file from state: "+testRoute)

	_, err = LoadProxyFile(f, f, testCheckOf, testRoute, []byte(`{"unit":"nginx.service","file":{"mode":"odd"}}`))
	require.ErrorContains(t, err, "which this brrito does not know")
}

const testParked = "/etc/nginx/brrito/default-site"

func newSite(f *host.Fake) *DisabledSite {
	return NewDisabledSite(f, f, testProxyCheck, testProxyUnit, testSite, testParked)
}

// linkAt returns where the link at name points, and "" when there is none.
func linkAt(t *testing.T, f *host.Fake, name string) string {
	t.Helper()

	target, err := f.Readlink(name)
	if errors.Is(err, fs.ErrNotExist) {
		return ""
	}

	require.NoError(t, err)

	return target
}

// loadSite builds the site again from what state keeps of it, as the next
// run of brrito does.
func loadSite(t *testing.T, f *host.Fake, d *DisabledSite) *DisabledSite {
	t.Helper()

	attrs, err := d.Attrs()
	require.NoError(t, err)

	loaded, err := LoadDisabledSite(f, f, testCheckOf, testSite, attrs)
	require.NoError(t, err)

	return loaded
}

func TestDisabledSite(t *testing.T) {
	f := newProxyHost(t, true)
	require.NoError(t, f.MkdirAll("/etc/nginx/brrito", 0o755))

	d := newSite(f)

	assert.Equal(t, KindDisabledSite, d.Kind())
	assert.Equal(t, testSite, d.ID())
	assert.False(t, d.Stays(false))

	// State has all it needs before the link moves, so a brrito that is
	// killed right after loses nothing.
	attrs, err := d.Attrs()
	require.NoError(t, err)
	assert.JSONEq(t, `{"unit":"nginx.service","parked":"`+testParked+`"}`, string(attrs))

	change, err := d.Diff(t.Context())
	require.NoError(t, err)
	assert.Equal(t, Change{Action: ActionCreate}, change)

	require.NoError(t, d.Apply(t.Context()))

	// The link is kept, out of nginx's sight, and the site's file stays.
	assert.Empty(t, linkAt(t, f, testSite))
	assert.Equal(t, testSiteTarget, linkAt(t, f, testParked))
	assert.Equal(t, "server {}\n", string(mustRead(t, f, testSiteTarget)))
	assert.Equal(t, 1, f.Unit(testProxyUnit).Reloads)

	change, err = d.Diff(t.Context())
	require.NoError(t, err)
	assert.Equal(t, Change{Action: ActionNone}, change)

	require.NoError(t, d.Apply(t.Context()))
	assert.Equal(t, 1, f.Unit(testProxyUnit).Reloads)

	// A remove puts the link back.
	loaded := loadSite(t, f, d)
	require.NoError(t, loaded.Delete(t.Context(), false))

	assert.Equal(t, testSiteTarget, linkAt(t, f, testSite))
	assert.Empty(t, linkAt(t, f, testParked))
	assert.Equal(t, 2, f.Unit(testProxyUnit).Reloads)

	// A second remove, after one that failed later on, finds it done.
	asked := tests(f)

	require.NoError(t, loaded.Delete(t.Context(), false))
	assert.Equal(t, asked, tests(f))

	// A link that came back since the first apply, as when someone turned
	// the site on again, is a difference the plan shows.
	change, err = loaded.Diff(t.Context())
	require.NoError(t, err)
	assert.Equal(t, Change{Action: ActionUpdate, Differences: []Difference{{Field: "enabled", Have: "true", Want: "false"}}}, change)

	// Turned off again, the link goes over the one brrito kept.
	require.NoError(t, f.Symlink("/etc/nginx/sites-available/older", testParked))
	require.NoError(t, loaded.Apply(t.Context()))
	assert.Equal(t, testSiteTarget, linkAt(t, f, testParked))
}

// A brrito that is killed after the link moved and before state heard of it
// still has the link, which the next run finds where it was kept.
func TestDisabledSite_Killed(t *testing.T) {
	f := newProxyHost(t, true)
	require.NoError(t, f.MkdirAll("/etc/nginx/brrito", 0o755))

	d := newSite(f)

	// What state holds from before the apply.
	recorded := loadSite(t, f, d)

	require.NoError(t, d.Apply(t.Context()))

	change, err := recorded.Diff(t.Context())
	require.NoError(t, err)
	assert.Equal(t, Change{Action: ActionNone}, change)

	require.NoError(t, recorded.Delete(t.Context(), false))
	assert.Equal(t, testSiteTarget, linkAt(t, f, testSite))
}

// A site that was off before brrito is the admin's choice, and a remove leaves
// it off.
func TestDisabledSite_WasOff(t *testing.T) {
	f := newProxyHost(t, true)
	require.NoError(t, f.Remove(testSite))

	d := newSite(f)

	// The first apply is planned before the package may be there, so it
	// has a step whether or not there is a link to move.
	change, err := d.Diff(t.Context())
	require.NoError(t, err)
	assert.Equal(t, Change{Action: ActionCreate}, change)

	snapshot, err := d.Snapshot(t.Context())
	require.NoError(t, err)
	assert.JSONEq(t, `{"on":false}`, string(snapshot))

	require.NoError(t, d.Apply(t.Context()))

	change, err = d.Diff(t.Context())
	require.NoError(t, err)
	assert.Equal(t, Change{Action: ActionNone}, change)

	require.NoError(t, d.Restore(t.Context(), snapshot))
	require.NoError(t, d.Delete(t.Context(), false))

	assert.Empty(t, linkAt(t, f, testSite))
	assert.Zero(t, f.Unit(testProxyUnit).Reloads)
	assert.Zero(t, tests(f))
}

// A file in the link's place is a site the admin wrote, which brrito leaves.
func TestDisabledSite_NotALink(t *testing.T) {
	f := newProxyHost(t, true)
	require.NoError(t, f.Remove(testSite))
	require.NoError(t, f.WriteFile(testSite, []byte("server {}\n"), 0o644))

	d := newSite(f)

	const wantErr = "could not turn off site " + testSite + ": it is no link, as the package makes it, so it is yours"

	_, err := d.Diff(t.Context())
	require.ErrorContains(t, err, wantErr)

	_, err = d.Snapshot(t.Context())
	require.ErrorContains(t, err, wantErr)
	require.ErrorContains(t, d.Apply(t.Context()), wantErr)

	assert.Equal(t, "server {}\n", string(mustRead(t, f, testSite)))
}

// nginx refuses its config without the site, for a file that is not
// brrito's: the link goes back, and nginx goes on as it was.
func TestDisabledSite_Apply_Refused(t *testing.T) {
	f := newProxyHost(t, true)
	require.NoError(t, f.MkdirAll("/etc/nginx/brrito/routes", 0o755))
	require.NoError(t, f.WriteFile(testRoute, []byte("broken;\n"), 0o644))

	d := newSite(f)

	require.ErrorContains(t, d.Apply(t.Context()), "nginx refuses its config with no "+testSite)
	assert.Equal(t, testSiteTarget, linkAt(t, f, testSite))
	assert.Empty(t, linkAt(t, f, testParked))
	assert.Zero(t, f.Unit(testProxyUnit).Reloads)

	// With no place to keep the link there is nothing brrito can do.
	require.NoError(t, f.Remove(testRoute))
	require.NoError(t, f.RemoveAll("/etc/nginx/brrito"))
	require.ErrorContains(t, newSite(f).Apply(t.Context()), "could not turn off site: "+testSite)
	assert.Equal(t, testSiteTarget, linkAt(t, f, testSite))
}

func TestDisabledSite_Restore(t *testing.T) {
	f := newProxyHost(t, true)
	require.NoError(t, f.MkdirAll("/etc/nginx/brrito", 0o755))

	d := newSite(f)

	snapshot, err := d.Snapshot(t.Context())
	require.NoError(t, err)
	assert.JSONEq(t, `{"on":true}`, string(snapshot))

	// The undo of an apply turns the site back on.
	require.NoError(t, d.Apply(t.Context()))
	require.NoError(t, d.Restore(t.Context(), snapshot))
	assert.Equal(t, testSiteTarget, linkAt(t, f, testSite))
	assert.Equal(t, 2, f.Unit(testProxyUnit).Reloads)

	// And it changes nothing a second time.
	require.NoError(t, d.Restore(t.Context(), snapshot))
	assert.Equal(t, 2, f.Unit(testProxyUnit).Reloads)

	// The undo of a remove turns it off again, from a brrito that only has
	// state to go by.
	require.NoError(t, d.Apply(t.Context()))

	loaded := loadSite(t, f, d)

	off, err := loaded.Snapshot(t.Context())
	require.NoError(t, err)
	assert.JSONEq(t, `{"on":false}`, string(off))

	require.NoError(t, loaded.Delete(t.Context(), false))
	assert.Equal(t, testSiteTarget, linkAt(t, f, testSite))

	require.NoError(t, loaded.Restore(t.Context(), off))
	assert.Empty(t, linkAt(t, f, testSite))
	assert.Equal(t, testSiteTarget, linkAt(t, f, testParked))

	// A link someone put back since is left as it is.
	require.NoError(t, f.Symlink("/etc/nginx/sites-available/mine", testSite))
	require.NoError(t, loaded.Restore(t.Context(), snapshot))
	require.NoError(t, loaded.Delete(t.Context(), false))

	assert.Equal(t, "/etc/nginx/sites-available/mine", linkAt(t, f, testSite))
	assert.Empty(t, linkAt(t, f, testParked), "the link brrito kept has no place to go back to")

	_, err = LoadDisabledSite(f, f, testCheckOf, testSite, []byte(`{"unit":"nginx.service"}`))
	require.ErrorContains(t, err, "no place to keep its link")

	_, err = LoadDisabledSite(f, f, testCheckOf, testSite, []byte(`{`))
	require.ErrorContains(t, err, "could not read disabled site from state: "+testSite)

	require.ErrorContains(t, loaded.Restore(t.Context(), []byte(`{`)), "could not read snapshot of site: "+testSite)
}

// A remove leaves a config that loads, whatever became of the site while
// it was off.
func TestDisabledSite_Delete(t *testing.T) {
	// parked returns a machine whose default site brrito turned off.
	parked := func(t *testing.T) (*host.Fake, *DisabledSite) {
		t.Helper()

		f := newProxyHost(t, true)
		require.NoError(t, f.MkdirAll("/etc/nginx/brrito", 0o755))

		d := newSite(f)
		require.NoError(t, d.Apply(t.Context()))

		return f, loadSite(t, f, d)
	}

	// The site no longer loads: it stays off, and its link goes.
	t.Run("the_site_breaks_nginx", func(t *testing.T) {
		f, d := parked(t)
		require.NoError(t, f.WriteFile(testSiteTarget, []byte("broken;\n"), 0o644))

		reloads := f.Unit(testProxyUnit).Reloads

		require.NoError(t, d.Delete(t.Context(), false))
		assert.Empty(t, linkAt(t, f, testSite))
		assert.Empty(t, linkAt(t, f, testParked))
		assert.Equal(t, reloads, f.Unit(testProxyUnit).Reloads)

		require.NoError(t, d.Delete(t.Context(), false))
	})

	// Something else breaks nginx: the link goes back, as it was before
	// brrito, and nginx reads it once its config loads again.
	t.Run("another_file_breaks_nginx", func(t *testing.T) {
		f, d := parked(t)
		require.NoError(t, f.MkdirAll("/etc/nginx/brrito/routes", 0o755))
		require.NoError(t, f.WriteFile(testRoute, []byte("broken;\n"), 0o644))

		reloads := f.Unit(testProxyUnit).Reloads

		require.NoError(t, d.Delete(t.Context(), false))
		assert.Equal(t, testSiteTarget, linkAt(t, f, testSite))
		assert.Equal(t, reloads, f.Unit(testProxyUnit).Reloads)
	})

	// nginx was purged behind brrito's back, and its directories with it.
	t.Run("sites_enabled_is_gone", func(t *testing.T) {
		f, d := parked(t)
		require.NoError(t, f.RemoveAll("/etc/nginx/sites-enabled"))

		require.NoError(t, d.Delete(t.Context(), false))
		assert.Empty(t, linkAt(t, f, testParked))

		require.NoError(t, d.Delete(t.Context(), false))
	})

	// The package went, and its unit stays until an autoremove: nothing
	// reads the config, and the link goes back untested.
	t.Run("the_program_is_gone", func(t *testing.T) {
		f, d := parked(t)
		f.OnRun(func(host.Command) (host.Result, error) { return host.Result{}, fs.ErrNotExist })

		reloads := f.Unit(testProxyUnit).Reloads

		require.NoError(t, d.Delete(t.Context(), false))
		assert.Equal(t, testSiteTarget, linkAt(t, f, testSite))
		assert.Equal(t, reloads+1, f.Unit(testProxyUnit).Reloads)
	})

	t.Run("nginx_cannot_be_asked", func(t *testing.T) {
		f, d := parked(t)
		f.OnRun(func(host.Command) (host.Result, error) { return host.Result{}, errors.New("no memory") })

		require.ErrorContains(t, d.Delete(t.Context(), false), "could not test the config of nginx")
	})
}

// The kind of proxy gives the command that checks its config. Another kind
// than nginx is asked with its own, and a refusal names its program. The
// attrs are what they were before the command came from outside, so state
// from an earlier brrito loads.
func TestProxyFile_CheckOfItsKind(t *testing.T) {
	f := newProxyHost(t, true)

	// It logs as it reads its config, and the kind knows which line of
	// that says what is wrong.
	check := ProxyCheck{
		Command: host.Command{Name: "/opt/gate/bin/gate", Args: []string{"validate", "--config", "/etc/gate/gate.conf"}},
		Refusal: func(output string) string {
			_, reason, _ := strings.Cut(strings.TrimSpace(output), "error: ")

			return reason
		},
	}
	refuse := false

	f.OnRun(func(cmd host.Command) (host.Result, error) {
		if cmd.String() == check.Command.String() && refuse {
			return host.Result{ExitCode: 1, Stderr: "info: reading gate.conf\nerror: gate.conf:3: no such directive\n"}, nil
		}

		return host.Result{}, nil
	})

	p := NewProxyFile(f, f, check, testProxyUnit, testRoute, []byte("route one\n"), 0o644, rootOwner)

	require.NoError(t, p.Apply(t.Context()))
	assert.Equal(t, []host.Command{check.Command}, f.Commands())
	assert.Equal(t, 1, f.Unit(testProxyUnit).Reloads)

	attrs, err := p.Attrs()
	require.NoError(t, err)
	assert.JSONEq(t, `{"unit":"nginx.service","file":{"mode":"managed","perm":"0644","owner":{"uid":0,"gid":0},"sha256":"`+p.File.SHA256+`"}}`, string(attrs))

	refuse = true
	changed := NewProxyFile(f, f, check, testProxyUnit, testRoute, []byte("route two\n"), 0o644, rootOwner)

	err = changed.Apply(t.Context())
	require.EqualError(t, err, "gate refuses its config with "+testRoute+": gate.conf:3: no such directive")
	assert.Equal(t, "route one\n", string(mustRead(t, f, testRoute)))
	assert.Equal(t, 1, f.Unit(testProxyUnit).Reloads)
	assert.Zero(t, tests(f), "nginx is asked nothing about another proxy's file")
}

// State keeps the unit and no command. A file whose unit no proxy of this
// brrito runs as is not tested, since nothing says how: it can still be taken
// away, and the unit reads its config again.
func TestLoadProxyFile_UnknownUnit(t *testing.T) {
	f := newProxyHost(t, true)

	require.NoError(t, newRoute(f, "location /autobrr/ {}\n").Apply(t.Context()))

	attrs, err := newRoute(f, "location /autobrr/ {}\n").Attrs()
	require.NoError(t, err)

	asked := ""
	loaded, err := LoadProxyFile(f, f, func(unit string) ProxyCheck {
		asked = unit

		return ProxyCheck{}
	}, testRoute, attrs)
	require.NoError(t, err)
	assert.Equal(t, testProxyUnit, asked)

	require.NoError(t, loaded.Delete(t.Context(), false))
	assert.Equal(t, 1, tests(f), "the one test is the write's")
	assert.Equal(t, 2, f.Unit(testProxyUnit).Reloads)

	_, err = f.Stat(testRoute)
	require.ErrorIs(t, err, fs.ErrNotExist)
}

// noReload is a proxy whose unit will not read its config again, as one
// does whose config does not load.
type noReload struct {
	*host.Fake

	// cut ends the apply while the unit is asked, when it is set.
	cut context.CancelFunc
}

func (n noReload) ReloadUnit(_ context.Context, name string) error {
	if n.cut != nil {
		n.cut()
	}

	return errors.New("could not reload unit: %s: exit status 1", name)
}

// With no command to test the config with, the reload is what reads it. A
// config that was broken before keeps no file of brrito's on the machine, as
// with a proxy brrito knows, and the error names the unit.
func TestLoadProxyFile_UnknownUnitRefuses(t *testing.T) {
	f := newProxyHost(t, true)

	require.NoError(t, newRoute(f, "location /autobrr/ {}\n").Apply(t.Context()))

	attrs, err := newRoute(f, "location /autobrr/ {}\n").Attrs()
	require.NoError(t, err)

	unknown := func(string) ProxyCheck { return ProxyCheck{} }

	loaded, err := LoadProxyFile(f, noReload{Fake: f}, unknown, testRoute, attrs)
	require.NoError(t, err)

	snapshot, err := loaded.Snapshot(t.Context())
	require.NoError(t, err)

	require.NoError(t, loaded.Delete(t.Context(), false))

	_, err = f.Stat(testRoute)
	require.ErrorIs(t, err, fs.ErrNotExist)

	// Where the refusal is no reason to go on, it says who refused.
	err = loaded.Restore(t.Context(), snapshot)
	require.EqualError(t, err, "nginx.service refuses its config with the "+testRoute+" from before: could not reload unit: nginx.service: exit status 1")

	// A reload that was cut short is no refusal, and stops a delete.
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	err = settle(ctx, noReload{Fake: f, cut: cancel}, ProxyCheck{}, testProxyUnit, "no "+testRoute)
	require.ErrorContains(t, err, "could not have nginx.service take no "+testRoute)
	assert.False(t, isRefused(err))
}
