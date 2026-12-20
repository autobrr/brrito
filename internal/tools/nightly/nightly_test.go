package main

import (
	"bytes"
	"encoding/json/v2"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/autobrr/brrito/internal/catalog"
	"github.com/autobrr/brrito/internal/tools/nightly/record"
	"github.com/autobrr/brrito/recipes"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCause(t *testing.T) {
	cases := []struct {
		name, step, detail, want string
	}{
		{"a download's 404", "install", "could not download: https://x/y.tar.gz: the server answered 404 Not Found", causeUpstream},
		{"a download's 503 at upgrade", "upgrade", "could not download: https://x: the server answered 503 Service Unavailable", causeUpstream},
		{"a hash that differs", "install", "could not verify download: https://x: sha256 is ab, expected cd", causeUpstream},
		{"a stalled download", "install", "could not download: https://x: the server sent nothing for 30s", causeUpstream},
		{"retries given up", "upgrade", "could not download: https://x: gave up after 4 attempts: read: connection reset by peer", causeUpstream},
		{"a registry's missing manifest", "install", "could not pull image: ghcr.io/a@sha256:1: Error: initializing source docker://ghcr.io/a: reading manifest: manifest unknown", causeUpstream},
		{"a rate limit", "install", "could not pull image: docker.io/a: toomanyrequests: You have reached your pull rate limit", causeUpstream},
		{"apt's mirror", "machine", "E: Failed to fetch http://deb.debian.org/debian/pool/main/c/ca.deb  404  Not Found [IP: 1.2.3.4 80]", causeUpstream},
		{"apt's hash", "route", "could not install packages: nginx: E: Hash Sum mismatch", causeUpstream},
		{"no DNS", "install", "could not download: https://x: dial tcp: lookup github.com: no such host", causeUpstream},
		{"the runner's network", "machine", "the machine never reached github.com", causeUpstream},
		{"a status apt prints", "machine", "Err:1 http://archive.ubuntu.com noble InRelease\n  502  Bad Gateway [IP: 1.2.3.4 80]", causeUpstream},
		{"a health check that fails", "install", "sonarr did not answer on http://127.0.0.1:8989/ping within 1m0s", causeBrrito},
		{"an upgrade that did not move", "upgrade", "the version is 4.0 after the upgrade, and the lock's newest is 5.0", causeBrrito},
		{"a route's 404 is brrito's own", "route", "/sonarr/ answered 404 (Not Found) with the login of nginx", causeBrrito},
		{"a network error outside a fetch step", "restart", "dial tcp 127.0.0.1:8989: connection refused", causeBrrito},
		{"a step that leaves files", "remove", "the purge left /etc/sonarr", causeBrrito},
		{"no certificates", "install", "could not download: https://x: the machine has no CA certificates to check the server against, which the ca-certificates package installs: i/o timeout", causeBrrito},
		{"a failure outside the steps", "", "the subtest failed before the recipe's first step: could not download", causeBrrito},
		{"no such package", "install", "apt has no package named libfoo1", causeBrrito},
		{"an app that never came up", "install", "could not install sonarr: instance sonarr did not become healthy within 2m0s: could not reach: http://127.0.0.1:8989/ping: dial tcp 127.0.0.1:8989: connect: connection refused", causeBrrito},
		{"a refused connection on the machine", "route", "Get \"http://127.0.0.1/sonarr\": dial tcp 127.0.0.1:80: connect: connection refused", causeBrrito},
		{"the unreachable registry check", "upgrade", "brrito upgrade failed with ghcr.io unreachable, but not on the pull:\nError: initializing source docker://ghcr.io/hotio/sonarr: pinging container registry ghcr.io: dial tcp: connection refused", causeBrrito},
		{"a download it could not read back", "install", "could not verify download: https://x: open /var/lib/brrito/store/tmp: permission denied", causeBrrito},
		{"apt's warning beside another failure", "install", "W: Failed to fetch http://x/InRelease  Temporary failure\ncould not render template: sonarr.service: no key home", causeBrrito},
		{"a blob the registry failed", "install", "could not pull image: x: Error: copying system image: fetching blob: received unexpected HTTP status: 503 Service Unavailable", causeUpstream},
		{"a stream cut short", "upgrade", "could not download: https://x: unexpected EOF", causeUpstream},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			assert.Equal(t, c.want, cause(c.step, c.detail))
		})
	}
}

func fixtureCells(t *testing.T) []cell {
	t.Helper()

	records, err := record.ReadAll("testdata/results")
	require.NoError(t, err)
	require.Len(t, records, 7)

	return cells(realCatalog(t), records)
}

func realCatalog(t *testing.T) *catalog.Catalog {
	t.Helper()

	c, err := catalog.NewCatalog(recipes.FS)
	require.NoError(t, err)

	return c
}

func cellOf(t *testing.T, cells []cell, recipe, source, release, arch string) cell {
	t.Helper()

	i := slices.IndexFunc(cells, func(c cell) bool {
		return c.Recipe == recipe && c.Source == source && c.Release == release && c.Arch == arch
	})
	require.GreaterOrEqual(t, i, 0, "no cell of %s %s on %s %s", recipe, source, release, arch)

	return cells[i]
}

func TestCells(t *testing.T) {
	cells := fixtureCells(t)

	qui := cellOf(t, cells, "qui", "prebuilt", "debian-13", "amd64")
	assert.Equal(t, record.Fail, qui.Result)
	assert.Equal(t, "install", qui.Step)
	assert.Equal(t, causeUpstream, qui.Cause)

	radarr := cellOf(t, cells, "radarr", "prebuilt", "debian-13", "amd64")
	assert.Equal(t, causeBrrito, radarr.Cause)

	// The container passed and the Debian 13 VM failed: the cell failed.
	sonarr := cellOf(t, cells, "sonarr", "prebuilt", "debian-13", "amd64")
	assert.Equal(t, record.Fail, sonarr.Result)
	assert.Equal(t, "upgrade", sonarr.Step)
	assert.Equal(t, causeBrrito, sonarr.Cause)

	// No record, and the catalog says why: Podman's Quadlet.
	img := cellOf(t, cells, "sonarr", "image", "ubuntu-22.04", "amd64")
	assert.Equal(t, record.Unsupported, img.Result)
	assert.Contains(t, img.Reason, "Quadlet")

	// No record, and nothing says it does not install: its job died.
	assert.Equal(t, untested, cellOf(t, cells, "sonarr", "prebuilt", "ubuntu-26.04", "amd64").Result)

	arm := cellOf(t, cells, "sonarr", "image", "debian-13", "arm64")
	assert.Equal(t, record.Fail, arm.Result)
	assert.Equal(t, causeUpstream, arm.Cause)
	assert.Equal(t, record.Pass, cellOf(t, cells, "caddy", "prebuilt", "debian-13", "arm64").Result)

	// Every recipe with a download or an image has a cell for each column.
	for _, r := range realCatalog(t).List() {
		for _, src := range tableSources {
			if !slices.Contains(r.Source.Kinds(), src) {
				continue
			}

			for _, col := range columns() {
				cellOf(t, cells, r.Name, src, col.Release, col.Arch)
			}
		}
	}

	assert.False(t, slices.ContainsFunc(cells, func(c cell) bool { return c.Recipe == "nginx" }), "nginx installs from apt, which TestRecipe does not run")
	assert.True(t, slices.IsSortedFunc(cells, compareCells))
}

func TestCells_RecordOutsideTheColumns(t *testing.T) {
	cells := cells(realCatalog(t), []record.Record{{
		Schema: record.Schema, Recipe: "sonarr", Source: "prebuilt", Release: "ubuntu-24.04", Arch: "arm64", Result: record.Pass,
	}})

	assert.Equal(t, record.Pass, cellOf(t, cells, "sonarr", "prebuilt", "ubuntu-24.04", "arm64").Result)
	assert.Contains(t, columnsOf(cells), column{Release: "ubuntu-24.04", Arch: "arm64"})
}

func runOf(id int64, date string, cells ...cell) status {
	return status{Schema: statusSchema, Run: id, Date: date, Cells: cells}
}

func pass(source, release string) cell {
	return cell{Recipe: "sonarr", Source: source, Release: release, Arch: "amd64", Result: record.Pass}
}

func fail(source, release string) cell {
	return cell{Recipe: "sonarr", Source: source, Release: release, Arch: "amd64", Result: record.Fail}
}

// history returns n runs, newest first, each of the cells change gives the
// run of that age, 0 the newest.
func history(n int, change func(age int) []cell) []status {
	runs := make([]status, 0, n)
	for age := range n {
		runs = append(runs, runOf(int64(100-age), fmt.Sprintf("2026-12-%02d", 30-age), change(age)...))
	}

	return runs
}

func TestLevel(t *testing.T) {
	green := func(int) []cell { return []cell{pass("prebuilt", "debian-13"), pass("image", "debian-13")} }

	cases := []struct {
		name string
		runs []status
		want string
	}{
		{"seven green runs", history(7, green), levelTested},
		{"six runs", history(6, green), levelNew},
		{"an old image failure", history(7, func(age int) []cell {
			if age == 5 {
				return []cell{pass("prebuilt", "debian-13"), fail("image", "debian-13")}
			}

			return green(age)
		}), levelUnstable},
		{"a cell not run", history(7, func(age int) []cell {
			if age == 3 {
				return []cell{pass("prebuilt", "debian-13"), {Recipe: "sonarr", Source: "image", Release: "debian-13", Arch: "amd64", Result: untested}}
			}

			return green(age)
		}), levelUnstable},
		{"the image fails tonight, the default does not", history(7, func(age int) []cell {
			if age == 0 {
				return []cell{pass("prebuilt", "debian-13"), fail("image", "debian-13")}
			}

			return green(age)
		}), levelUnstable},
		{"the default failed tonight", history(7, func(age int) []cell {
			if age == 0 {
				return []cell{fail("prebuilt", "debian-13"), pass("image", "debian-13")}
			}

			return green(age)
		}), levelFailing},
		{"the default failed last night and passed tonight", history(7, func(age int) []cell {
			if age == 1 {
				return []cell{fail("prebuilt", "debian-13"), pass("image", "debian-13")}
			}

			return green(age)
		}), levelFailing},
		{"an older run that failed falls out of the seven", history(8, func(age int) []cell {
			if age == 7 {
				return []cell{fail("prebuilt", "debian-13")}
			}

			return green(age)
		}), levelTested},
		{"runs that did not see the recipe do not count", append(history(6, green), runOf(1, "2026-12-01")), levelNew},
		{"a run that left every cell untested did not see it", append(history(6, green), runOf(1, "2026-12-01",
			cell{Recipe: "sonarr", Source: "prebuilt", Release: "debian-13", Arch: "amd64", Result: untested})), levelNew},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			assert.Equal(t, c.want, level("sonarr", "prebuilt", c.runs))
		})
	}
}

func TestLevel_DefaultNotInTheTable(t *testing.T) {
	runs := history(7, func(age int) []cell {
		if age == 0 {
			return []cell{fail("image", "debian-13")}
		}

		return []cell{pass("image", "debian-13")}
	})

	assert.Equal(t, levelFailing, level("sonarr", "build", runs), "with no cell of the default, every source is the default")
}

func TestAddRun(t *testing.T) {
	runs := history(keepRuns, func(int) []cell { return nil })

	got := addRun(runs, runOf(101, "2026-12-31"))
	require.Len(t, got, keepRuns)
	assert.Equal(t, int64(101), got[0].Run)
	assert.NotContains(t, got, runs[keepRuns-1], "the oldest is dropped")

	again := addRun(got, runOf(101, "2026-12-31", pass("prebuilt", "debian-13")))
	require.Len(t, again, keepRuns)
	assert.Len(t, again[0].Cells, 1, "a re-run replaces its report")
}

func TestReadJobs(t *testing.T) {
	path := filepath.Join(t.TempDir(), "jobs.jsonl")
	require.NoError(t, os.WriteFile(path, []byte(`{"name":"test","conclusion":"success"}
{"name":"ci / e2e (debian-13, native)","conclusion":"failure"}
{"name":"ci / e2e (ubuntu-26.04-vm, build, qbittorrent)","conclusion":"timed_out"}
{"name":"ci / e2e (debian-12, native, container)","conclusion":"skipped"}
{"name":"report","conclusion":null}
`), 0o600))

	got, err := readJobs(path)
	require.NoError(t, err)
	assert.Equal(t, []string{"ci / e2e (debian-13, native)", "ci / e2e (ubuntu-26.04-vm, build, qbittorrent)"}, got)
}

// writeOld writes runs onto an empty status branch.
func writeOld(t *testing.T, out string, runs []status) {
	t.Helper()

	require.NoError(t, os.MkdirAll(filepath.Join(out, "runs"), 0o755))

	for _, s := range runs {
		data, err := encode(s)
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(filepath.Join(out, "runs", runFile(s)), data, 0o600))
	}
}

func TestRun(t *testing.T) {
	out := t.TempDir()
	ghOutput := filepath.Join(t.TempDir(), "output")
	t.Setenv("GITHUB_OUTPUT", ghOutput)
	t.Setenv("GITHUB_STEP_SUMMARY", "")

	// Six green nights of Sonarr before, and one of another schema.
	old := history(keepRuns+2, func(int) []cell { return []cell{pass("prebuilt", "debian-13")} })
	writeOld(t, out, old)
	require.NoError(t, os.WriteFile(filepath.Join(out, "runs", "2026-11-01-1.json"), []byte(`{"schema":99}`), 0o600))

	jobs := filepath.Join(t.TempDir(), "jobs.jsonl")
	require.NoError(t, os.WriteFile(jobs, []byte(`{"name":"ci / e2e (debian-13-arm64, container)","conclusion":"failure"}`+"\n"), 0o600))

	issuePath := filepath.Join(t.TempDir(), "issue.md")

	var stdout bytes.Buffer
	require.NoError(t, run([]string{
		"-results", "testdata/results", "-out", out, "-issue", issuePath, "-jobs", jobs,
		"-run", "200", "-url", "https://github.com/autobrr/brrito/actions/runs/200", "-commit", "51da9ad0123", "-date", "2026-12-31",
	}, &stdout))
	assert.Contains(t, stdout.String(), "7 records")

	data, err := os.ReadFile(filepath.Join(out, "status.json"))
	require.NoError(t, err)

	var s status
	require.NoError(t, json.Unmarshal(data, &s))
	assert.Equal(t, int64(200), s.Run)
	assert.Equal(t, []string{"ci / e2e (debian-13-arm64, container)"}, s.FailedJobs)
	assert.Equal(t, record.Fail, cellOf(t, s.Cells, "qui", "prebuilt", "debian-13", "amd64").Result)

	levels := map[string]string{}
	for _, row := range s.Recipes {
		levels[row.Name] = row.Level
	}

	assert.Equal(t, levelFailing, levels["sonarr"], "its default failed tonight in the VM")
	assert.Equal(t, levelNew, levels["qui"], "no run before saw qui")
	assert.Empty(t, levels["nginx"])

	runs, err := os.ReadDir(filepath.Join(out, "runs"))
	require.NoError(t, err)
	assert.Len(t, runs, keepRuns, "the newest 30, and nothing of another schema")

	tonight, err := os.ReadFile(filepath.Join(out, "runs", "2026-12-31-200.json"))
	require.NoError(t, err)
	assert.Equal(t, data, tonight)

	readmeText, err := os.ReadFile(filepath.Join(out, "README.md"))
	require.NoError(t, err)
	assert.Contains(t, string(readmeText), "| Recipe | Level | debian-12 | debian-13 | ubuntu-22.04 | ubuntu-24.04 | ubuntu-26.04 | debian-13 arm64 |")
	assert.Contains(t, string(readmeText), "| sonarr | Failing | ⬜ prebuilt<br>➖ image | ❌ prebuilt (brrito)<br>⬜ image |")
	assert.Contains(t, string(readmeText), "- nginx: TestRecipe runs the prebuilt and image sources, and nginx has neither")
	assert.Contains(t, string(readmeText), "[run 200](https://github.com/autobrr/brrito/actions/runs/200)")

	issueText, err := os.ReadFile(issuePath)
	require.NoError(t, err)
	upstream := strings.Index(string(issueText), "## Upstream's")
	brrito := strings.Index(string(issueText), "## brrito's")
	require.Positive(t, upstream)
	require.Positive(t, brrito)
	assert.Contains(t, string(issueText)[upstream:], "**qui** prebuilt on debian-13, install step")
	assert.Contains(t, string(issueText)[brrito:upstream], "**radarr** prebuilt on debian-13, restart step")
	assert.Contains(t, string(issueText), "- ci / e2e (debian-13-arm64, container)")

	output, err := os.ReadFile(ghOutput)
	require.NoError(t, err)
	assert.Equal(t, "red=true\ntitle=nightly: failing cells\n", string(output))
}

// everyCell writes a passing record of every cell the table expects to run.
func everyCell(t *testing.T) string {
	t.Helper()

	dir := t.TempDir()

	for _, c := range cells(realCatalog(t), nil) {
		if c.Result == record.Unsupported {
			continue
		}

		require.NoError(t, record.Write(dir, record.Record{
			Schema: record.Schema, Test: "TestRecipe/" + c.Source + "/" + c.Recipe, Recipe: c.Recipe, Source: c.Source,
			Release: c.Release, Arch: c.Arch, Result: record.Pass,
		}))
	}

	return dir
}

func reportRun(t *testing.T, results, out string, id int64, date string) (status, string) {
	t.Helper()

	ghOutput := filepath.Join(t.TempDir(), "output")
	t.Setenv("GITHUB_OUTPUT", ghOutput)
	t.Setenv("GITHUB_STEP_SUMMARY", "")

	require.NoError(t, run([]string{"-results", results, "-out", out, "-run", strconv.FormatInt(id, 10), "-commit", "c" + strconv.FormatInt(id, 10), "-date", date}, &bytes.Buffer{}))

	data, err := os.ReadFile(filepath.Join(out, "status.json"))
	require.NoError(t, err)

	var s status
	require.NoError(t, json.Unmarshal(data, &s))

	output, err := os.ReadFile(ghOutput)
	require.NoError(t, err)

	return s, string(output)
}

func TestRun_Green(t *testing.T) {
	// No status branch yet: no runs/ to read.
	out := t.TempDir()

	_, output := reportRun(t, everyCell(t), out, 1, "2026-12-21")
	assert.Contains(t, output, "red=false\n")

	_, err := os.Stat(filepath.Join(out, "runs", "2026-12-21-1.json"))
	require.NoError(t, err)
}

func TestRun_NotRunIsRed(t *testing.T) {
	_, output := reportRun(t, t.TempDir(), t.TempDir(), 1, "2026-12-21")
	assert.Contains(t, output, "red=true\n", "no result file at all, with every job green, says nothing works")

	_, output = reportRun(t, filepath.Join(t.TempDir(), "none"), t.TempDir(), 1, "2026-12-21")
	assert.Contains(t, output, "red=true\n", "nothing was downloaded")
}

func TestRun_ReRunOfAnOlderRun(t *testing.T) {
	out := t.TempDir()
	green := everyCell(t)

	reportRun(t, green, out, 10, "2026-12-20")
	reportRun(t, green, out, 11, "2026-12-21")

	// Run 10's failed jobs are run again two days later.
	s, output := reportRun(t, "testdata/results", out, 10, "2026-12-23")
	assert.Equal(t, int64(11), s.Run, "the branch shows the newest run")
	assert.Contains(t, output, "red=false\n", "and the issue follows it")

	runs, err := readRuns(filepath.Join(out, "runs"))
	require.NoError(t, err)
	require.Len(t, runs, 2)
	assert.Equal(t, int64(10), runs[1].Run)
	assert.Equal(t, record.Fail, cellOf(t, runs[1].Cells, "qui", "prebuilt", "debian-13", "amd64").Result, "run 10 has its re-run's cells")
}

func TestRun_OlderThanTheBranchKeeps(t *testing.T) {
	out := t.TempDir()
	writeOld(t, out, history(keepRuns, func(int) []cell { return []cell{pass("prebuilt", "debian-13")} }))

	err := run([]string{"-results", "testdata/results", "-out", out, "-run", "5", "-commit", "a", "-date", "2026-11-01"}, &bytes.Buffer{})
	require.ErrorContains(t, err, "older than the 30 runs")
}

func TestIssue_Long(t *testing.T) {
	cells := make([]cell, 0, issueLines+25)

	for i := range issueLines + 25 {
		cells = append(cells, cell{
			Recipe: fmt.Sprintf("app%03d", i), Source: "prebuilt", Release: "debian-13", Arch: "amd64", Result: record.Fail,
			Step: "install", Cause: causeBrrito, Detail: strings.Repeat("x", 2000),
		})
	}

	body := issue(status{Run: 1, Date: "2026-12-21", Commit: "abc", Cells: cells}, "https://github.com/autobrr/brrito")
	assert.Less(t, len(body), 40000)
	assert.Contains(t, body, "- and 25 more, in the table")
	assert.NotContains(t, body, "app084")
}

func TestRun_Arguments(t *testing.T) {
	err := run([]string{"-results", "testdata/results"}, &bytes.Buffer{})
	require.ErrorContains(t, err, "required")

	err = run([]string{"-results", "testdata/results", "-out", t.TempDir(), "-run", "1", "-commit", "a", "-date", "20 Dec"}, &bytes.Buffer{})
	require.ErrorContains(t, err, "-date")
}

func TestInline(t *testing.T) {
	assert.Equal(t, "`could not install … E: 404 | x`", inline("could not install\nmiddle\nE: 404 | x\n"))
	assert.Equal(t, `\|`, tableText("|")[1:3])

	long := inline(strings.Repeat("é", detailLength+10))
	assert.Len(t, []rune(long), detailLength+3, "cut by characters, with the backticks and the ellipsis")
}
