//go:build e2e

package e2e

import (
	"encoding/json/v2"
	"slices"
	"strings"
	"testing"

	"github.com/autobrr/brrito/internal/incus"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	owner     = "seedbox"
	ownerHome = "/home/" + owner

	autobrrDir     = "/var/lib/brrito/instances/" + owner + "/autobrr"
	autobrrState   = autobrrDir + "/state.json"
	autobrrJournal = autobrrDir + "/journal.json"
	autobrrConfig  = ownerHome + "/.config/autobrr"

	autobrr2Dir     = "/var/lib/brrito/instances/" + owner + "/autobrr2"
	autobrr2Journal = autobrr2Dir + "/journal.json"
	autobrr2Config  = ownerHome + "/.config/autobrr2"
)

// instanceStatus is the part of `brrito status` and `brrito list` the tests read.
type instanceStatus struct {
	Name    string            `json:"name"`
	Owner   string            `json:"owner"`
	Source  string            `json:"source"`
	Version string            `json:"version"`
	Inputs  map[string]string `json:"inputs"`
	Unit    string            `json:"unit"`
	Enabled bool              `json:"enabled"`
	Active  string            `json:"active"`
	Health  *struct {
		OK     bool   `json:"ok"`
		Detail string `json:"detail"`
	} `json:"health"`
}

// doctorReport is the part of `brrito doctor` the tests read.
type doctorReport struct {
	Name  string       `json:"name"`
	OK    bool         `json:"ok"`
	Steps []doctorStep `json:"steps"`
}

type doctorStep struct {
	Action string `json:"action"`
	Kind   string `json:"kind"`
	ID     string `json:"id"`
}

// sh runs a shell script in the instance that has to succeed, and returns
// what it printed.
func sh(t *testing.T, instance *incus.Instance, script string) string {
	t.Helper()

	res, err := instance.Exec(t.Context(), "bash", "-c", script)
	require.NoError(t, err, "stdout: %s", res.Stdout)

	return strings.TrimSpace(res.Stdout)
}

// brrito runs a brrito command in the instance that has to succeed, and returns
// what it printed.
func brrito(t *testing.T, instance *incus.Instance, args ...string) string {
	t.Helper()

	res, err := instance.Exec(t.Context(), append([]string{"brrito"}, args...)...)
	require.NoError(t, err, "stdout: %s", res.Stdout)

	return res.Stdout
}

func status(t *testing.T, instance *incus.Instance, name string) instanceStatus {
	t.Helper()

	var got instanceStatus
	require.NoError(t, json.Unmarshal([]byte(brrito(t, instance, "status", name, "--output=json")), &got))

	return got
}

// assertUp checks that an instance runs under systemd and answers.
func assertUp(t *testing.T, instance *incus.Instance, name string) {
	t.Helper()

	got := status(t, instance, name)

	assert.Equal(t, "active", got.Active, "unit of %s", name)
	assert.True(t, got.Enabled, "unit of %s starts at boot", name)

	if assert.NotNil(t, got.Health, "health of %s", name) {
		assert.True(t, got.Health.OK, "health of %s: %s", name, got.Health.Detail)
	}
}

// killMidApply runs brrito with args in the background and kills it with
// SIGKILL as soon as the shell test until holds. An apply removes its journal
// when it commits, so a journal that is still there after the kill shows the
// kill came in the middle of the apply.
func killMidApply(t *testing.T, instance *incus.Instance, until, journal string, args ...string) {
	t.Helper()

	// brrito's output goes to a file, so that the test log says why when brrito
	// ends on its own.
	sh(t, instance, `
log=$(mktemp)

brrito `+strings.Join(args, " ")+` >"$log" 2>&1 &
pid=$!

until `+until+`; do
	kill -0 "$pid" 2>/dev/null || { echo "brrito ended before it could be killed:" >&2; cat "$log" >&2; exit 3; }
	sleep 0.01
done

kill -KILL "$pid" || { echo "brrito ended before it could be killed" >&2; exit 4; }
wait "$pid"
[ "$?" -eq 137 ] || { echo "brrito was not killed" >&2; exit 5; }

[ -e `+journal+` ] || { echo "brrito committed before it was killed:" >&2; cat "$log" >&2; exit 6; }

rm -f "$log"
`)
}

// files lists every path where an install may leave something behind.
func files(t *testing.T, instance *incus.Instance) []string {
	t.Helper()

	// A directory that is missing makes find fail, and what it found is
	// still the answer.
	out := sh(t, instance, "find /etc /home /opt /root /srv /usr/local /var/lib/brrito -xdev 2>/dev/null | sort; true")

	return strings.Split(out, "\n")
}

// step runs one part of a test that the parts after it build on, and ends
// the test when it fails.
func step(t *testing.T, name string, fn func(t *testing.T)) {
	t.Helper()

	if !t.Run(name, fn) {
		t.FailNow()
	}
}

// TestAutobrr takes one machine through the life of an install: a first try
// that is killed, the install itself, a second instance, a restart, a changed
// input, a change that is killed, drift and its repair, a unit systemd has
// not read, an app that exits at its start, and removal.
func TestAutobrr(t *testing.T) {
	eachSource(t, testAutobrr)
}

func testAutobrr(t *testing.T, src source) {
	instance := src.machine(t)
	autobrr2Unit := src.unitFile("autobrr2")

	before := files(t, instance)
	brokenLinks := sh(t, instance, "find /etc/systemd/system -xtype l | sort")

	step(t, "killed_mid_install", func(t *testing.T) {
		// An apply opens its journal and puts the instance on record before
		// its first step. The kill lands right after that, before the
		// download or the pull is done, so nothing of the app is on the
		// machine yet.
		killMidApply(t, instance, "[ -e "+autobrrState+" ]", autobrrJournal, src.args("install", "autobrr", "--owner", owner)...)

		// The half of an install is on record, so it shows and can be removed.
		list := listed(t, instance)
		require.Len(t, list, 1)
		assert.Equal(t, "autobrr", list[0].Name)
	})

	step(t, "install_converges", func(t *testing.T) {
		src.install(t, instance, "autobrr", "--owner", owner)

		assertUp(t, instance, "autobrr")

		sh(t, instance, "! test -e "+autobrrJournal)

		// The app runs as its owner, and only the owner reads its config.
		runsAs(t, instance, "autobrr", owner)
		assert.Equal(t, owner+" 700", sh(t, instance, "stat --format='%U %a' "+autobrrConfig))
		assert.Equal(t, owner+" 600", sh(t, instance, "stat --format='%U %a' "+autobrrConfig+"/config.toml"))

		// What the app writes reaches the journal, and logs reads it back.
		assert.Contains(t, brrito(t, instance, "logs", "autobrr", "--lines=1000"), "starting api server")

		// A second run finds nothing to do, and needs no source named.
		assert.Contains(t, brrito(t, instance, "install", "autobrr", "--owner", owner), "is up to date")

		brrito(t, instance, "doctor")
	})

	step(t, "second_instance", func(t *testing.T) {
		src.install(t, instance, "autobrr", "--owner", owner, "--name", "autobrr2")

		assertUp(t, instance, "autobrr")
		assertUp(t, instance, "autobrr2")

		// The second one got a port of its own without being given one.
		assert.Equal(t, "7474", status(t, instance, "autobrr").Inputs["port"])
		assert.Equal(t, "7475", status(t, instance, "autobrr2").Inputs["port"])
	})

	step(t, "restart", func(t *testing.T) {
		show := func(unit, property string) string {
			return sh(t, instance, "systemctl show "+unit+" --property="+property+" --value")
		}

		mainPID := func(unit string) string {
			return show(unit, "MainPID")
		}

		first, second := mainPID("brrito-autobrr.service"), mainPID("brrito-autobrr2.service")

		// The closing line comes once the app answers again, so it is up
		// the moment the command returns.
		assert.Contains(t, brrito(t, instance, "restart", "autobrr"), owner+"/autobrr is restarted")
		assertUp(t, instance, "autobrr")

		assert.NotEqual(t, first, mainPID("brrito-autobrr.service"), "the app runs the process it ran before")
		assert.Equal(t, second, mainPID("brrito-autobrr2.service"), "the other instance restarted too")

		// A restart starts an app that was stopped.
		sh(t, instance, "systemctl stop brrito-autobrr.service")
		brrito(t, instance, "restart", "autobrr")
		assertUp(t, instance, "autobrr")

		// systemd refuses the sixth start of a unit within ten seconds, and
		// leaves it failed. The ten seconds are made an hour here, so that a
		// slow machine reaches the limit too.
		window := "/run/systemd/system/brrito-autobrr.service.d"
		sh(t, instance, "mkdir "+window+` && printf '[Unit]\nStartLimitIntervalSec=1h\n' >`+window+"/window.conf && systemctl daemon-reload")
		require.Equal(t, "1h", show("brrito-autobrr.service", "StartLimitIntervalUSec"))

		// Ten starts are asked for, so the last of them are refused whatever
		// came of the first.
		sh(t, instance, "for _ in $(seq 10); do systemctl restart brrito-autobrr.service; done 2>/dev/null; true")

		if !assert.Equal(t, "failed", show("brrito-autobrr.service", "ActiveState"), "systemd started the unit ten times in a row") {
			t.Log(sh(t, instance, "systemctl status brrito-autobrr.service --no-pager --lines=0; journalctl --unit brrito-autobrr.service --no-pager --lines=80; true"))
		}

		_, err := instance.Exec(t.Context(), "systemctl", "start", "brrito-autobrr.service")
		require.Error(t, err, "systemd started a unit that is over its limit")

		// The result systemd keeps is the limit's after a stop that went
		// well. A container that ended its last run with an error keeps
		// that of the stop, so the result of one is only printed.
		if result := show("brrito-autobrr.service", "Result"); src == prebuilt {
			assert.Equal(t, "start-limit-hit", result)
		} else {
			t.Logf("the refused start of the container left the result %s", result)
		}

		// A restart is never the one refused.
		brrito(t, instance, "restart", "autobrr")
		assertUp(t, instance, "autobrr")

		sh(t, instance, "rm --recursive "+window+" && systemctl daemon-reload")

		brrito(t, instance, "doctor")
	})

	step(t, "changed_input", func(t *testing.T) {
		// The config is seeded: brrito wrote it once and leaves it alone. A new
		// port reaches autobrr all the same, through what it is started
		// with, and the health check asks on the port that is on record.
		config := sh(t, instance, "sha256sum "+autobrr2Config+"/config.toml")

		brrito(t, instance, "install", "autobrr", "--owner", owner, "--name", "autobrr2", "--set", "port=7480")

		assertUp(t, instance, "autobrr2")
		assert.Equal(t, "7480", status(t, instance, "autobrr2").Inputs["port"])
		assert.Contains(t, src.environment(t, instance, "autobrr2"), "AUTOBRR__PORT=7480")
		assert.Equal(t, config, sh(t, instance, "sha256sum "+autobrr2Config+"/config.toml"), "the seeded config changed")

		// The first instance is where it was.
		assertUp(t, instance, "autobrr")
	})

	step(t, "killed_mid_change", func(t *testing.T) {
		// The first kill came before anything of the app was on the machine.
		// This one comes once the unit file holds a new port. systemd may not
		// have read the file yet, may still run the app on the old port, or
		// may run it on the new one with nobody waiting for it to answer. The
		// journal tells the next run that the app has to start over.
		change := []string{"install", "autobrr", "--owner", owner, "--name", "autobrr2", "--set", "port=7481"}

		killMidApply(t, instance, "grep -qs AUTOBRR__PORT=7481 "+autobrr2Unit, autobrr2Journal, change...)

		res, err := instance.Exec(t.Context(), "brrito", "doctor")
		require.Error(t, err, "doctor finds nothing wrong after the kill: %s", res.Stdout)
		assert.Equal(t, 1, res.ExitCode)

		// A restart would run the app on whatever the kill left.
		res, err = instance.Exec(t.Context(), "brrito", "restart", "autobrr2")
		require.Error(t, err, "a restart went ahead after the kill: %s", res.Stdout)
		assert.Equal(t, 1, res.ExitCode)
		assert.Contains(t, res.Stderr, "brrito repair autobrr2 finishes it")

		// Running the same command again finishes the change.
		brrito(t, instance, change...)

		assertUp(t, instance, "autobrr2")
		assert.Equal(t, "7481", status(t, instance, "autobrr2").Inputs["port"])
		sh(t, instance, "! test -e "+autobrr2Journal)
		brrito(t, instance, "doctor")
	})

	step(t, "doctor_and_repair", func(t *testing.T) {
		sh(t, instance, "rm "+autobrr2Unit)

		res, err := instance.Exec(t.Context(), "brrito", "doctor", "--output=json")
		require.Error(t, err)
		assert.Equal(t, 1, res.ExitCode)

		var reports []doctorReport
		require.NoError(t, json.Unmarshal([]byte(res.Stdout), &reports))

		reports = slices.DeleteFunc(reports, func(report doctorReport) bool {
			return report.Name == machinePodman
		})
		require.Len(t, reports, 2)

		assert.Equal(t, "autobrr", reports[0].Name)
		assert.True(t, reports[0].OK)

		assert.Equal(t, "autobrr2", reports[1].Name)
		assert.False(t, reports[1].OK)

		// The unit is what doctor finds missing, and nothing else is wrong.
		var problems []doctorStep

		for _, step := range reports[1].Steps {
			if step.Action != "none" {
				problems = append(problems, step)
			}
		}

		assert.Equal(t, []doctorStep{{Action: "create", Kind: "unit", ID: "brrito-autobrr2.service"}}, problems)

		brrito(t, instance, "repair", "autobrr2")

		sh(t, instance, "test -e "+autobrr2Unit)
		assertUp(t, instance, "autobrr2")
		brrito(t, instance, "doctor")
	})

	step(t, "unit_not_reloaded", func(t *testing.T) {
		property := func(name string) string {
			return sh(t, instance, "systemctl show brrito-autobrr2.service --value --property="+name)
		}

		// A unit file newer than what systemd read is what a brrito leaves
		// that was killed between the write and the reload. The file is
		// right, and systemd would still start what the old one said.
		sh(t, instance, "touch "+autobrr2Unit)
		assert.Equal(t, "yes", property("NeedDaemonReload"))

		res, err := instance.Exec(t.Context(), "brrito", "doctor")
		require.Error(t, err)
		assert.Equal(t, 1, res.ExitCode)

		started := property("ExecMainStartTimestampMonotonic")

		brrito(t, instance, "repair", "autobrr2")

		// The repair had systemd read the file, and started the app over.
		assert.Equal(t, "no", property("NeedDaemonReload"))
		assert.NotEqual(t, started, property("ExecMainStartTimestampMonotonic"))

		assertUp(t, instance, "autobrr2")
		brrito(t, instance, "doctor")
	})

	step(t, "exits_at_its_start", func(t *testing.T) {
		// A directory sits where autobrr opens its database, so autobrr
		// exits as soon as it starts. systemd reports a unit active in the
		// moment it started one, natively and in a container, so the wait
		// for the app is what tells.
		config := ownerHome + "/.config/autobrr3"
		sh(t, instance, "install --directory --owner="+owner+" --group="+owner+" --mode=700 "+config+" "+config+"/autobrr.db")

		res, err := instance.Exec(t.Context(), src.args("brrito", "install", "autobrr", "--owner", owner, "--name", "autobrr3")...)
		require.Error(t, err, "stdout: %s", res.Stdout)
		assert.Equal(t, 1, res.ExitCode)
		assert.Contains(t, res.Stderr, "instance "+owner+"/autobrr3 stopped before it became healthy")

		// The install took back what it made, and left what was there.
		assert.Len(t, listed(t, instance), 2)
		sh(t, instance, "! test -e "+src.unitFile("autobrr3"))
		assert.Empty(t, sh(t, instance, "systemctl list-units --all --no-legend 'brrito-autobrr3*'"))
		assert.Equal(t, "autobrr.db", sh(t, instance, "ls -A "+config))

		if src == image {
			assert.Empty(t, sh(t, instance, "podman ps --all --quiet --filter name=^brrito-autobrr3$"))
		}

		sh(t, instance, "rmdir "+config+"/autobrr.db "+config)

		assertUp(t, instance, "autobrr")
		assertUp(t, instance, "autobrr2")
		brrito(t, instance, "doctor")
	})

	step(t, "remove", func(t *testing.T) {
		// Someone deleted a unit file and had systemd read its files again.
		// The app runs on. systemd no longer says the unit starts at boot.
		// Natively the link that makes it do so is still there, and a remove
		// takes the app and the link. A container's unit had none: Podman
		// made the unit and what starts it of the file that is gone.
		sh(t, instance, "rm "+autobrr2Unit+" && systemctl daemon-reload")
		if src == prebuilt {
			sh(t, instance, "test -L /etc/systemd/system/multi-user.target.wants/brrito-autobrr2.service")
		}

		// Without a purge the config stays for a later install.
		brrito(t, instance, "remove", "autobrr2")
		sh(t, instance, "test -e "+autobrr2Config+"/config.toml")

		brrito(t, instance, "remove", "autobrr", "--purge")
		sh(t, instance, "! test -e "+autobrrConfig)

		// A remove leaves the artifacts and the images for the next install.
		// A gc takes what brrito put there, now that no instance uses it.
		if src == image {
			sh(t, instance, "grep --quiet 'sha256:' /var/lib/brrito/images.json")

			swept := brrito(t, instance, "gc")
			assert.Contains(t, swept, "removed image ghcr.io/autobrr/autobrr@sha256:")
			assert.NotContains(t, swept, "left image")
			assert.Empty(t, strings.TrimSpace(sh(t, instance, "podman images --quiet")))
			sh(t, instance, "! grep 'sha256:' /var/lib/brrito/images.json")
		} else {
			assert.Contains(t, brrito(t, instance, "gc"), "removed artifact /opt/brrito/store/autobrr/")
			assert.Empty(t, sh(t, instance, "ls -A /opt/brrito/store"))
		}

		assert.Contains(t, brrito(t, instance, "gc"), "nothing to remove")

		src.leave(t, instance)

		assert.Equal(t, "[]", strings.TrimSpace(brrito(t, instance, "list", "--output=json")))

		// systemd knows of no unit of brrito's any more, loaded or on disk,
		// and no link to one is left dangling.
		assert.Empty(t, sh(t, instance, "systemctl list-units --all --no-legend 'brrito-*'"))
		// Listing unit files exits 1 when none matches, so the output is the
		// answer, and an error message counts as output.
		assert.Empty(t, sh(t, instance, "systemctl list-unit-files --no-legend 'brrito-*' 2>&1 || true"))
		assert.Equal(t, brokenLinks, sh(t, instance, "find /etc/systemd/system -xtype l | sort"))

		// What brrito keeps for itself: the locks, the place for instances,
		// downloads and artifacts for the next install, the record of the
		// images it pulled, which a machine that pulled none has too, and a
		// brrito.toml that lists no app. An image is Podman's to keep, so an
		// install from one downloads nothing.
		own := "cache\ndesired.lock\nimages.json\ninstances\nlock"
		if src == image {
			own = "desired.lock\nimages.json\ninstances\nlock"
		}

		assert.Equal(t, own, sh(t, instance, "ls -A /var/lib/brrito"))
		assert.Empty(t, sh(t, instance, "ls -A /var/lib/brrito/instances"))
		assert.Equal(t, "0", sh(t, instance, "grep --count --fixed-strings '[[instance]]' /etc/brrito/brrito.toml || true"))

		assertNoStrays(t, before, files(t, instance))
	})
}

// assertNoStrays compares the machine after the removes with the machine
// before the first install.
func assertNoStrays(t *testing.T, before, after []string) {
	t.Helper()

	under := func(name, dir string) bool {
		return name == dir || strings.HasPrefix(name, dir+"/")
	}

	// brrito's own directories are checked on their own.
	own := func(name string) bool {
		return under(name, "/opt/brrito") || under(name, "/var/lib/brrito") || under(name, "/etc/brrito")
	}

	kept := func(name string) bool {
		return own(name) ||
			// The directory above an app's config is the owner's, and brrito
			// leaves it once it made it.
			name == ownerHome+"/.config" ||
			// The remove without a purge kept this one on purpose.
			under(name, autobrr2Config)
	}

	var strays []string

	for _, name := range after {
		if !slices.Contains(before, name) && !kept(name) {
			strays = append(strays, name)
		}
	}

	assert.Empty(t, strays, "paths an install left behind")

	var gone []string

	for _, name := range before {
		// The Podman a test from an image starts with is removed at its end.
		if !slices.Contains(after, name) && !under(name, "/var/lib/brrito/instances/@machine") {
			gone = append(gone, name)
		}
	}

	assert.Empty(t, gone, "paths that were there before the install")
}
