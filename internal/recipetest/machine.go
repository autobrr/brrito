package recipetest

import (
	"context"
	"encoding/json/v2"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/autobrr/brrito/internal/recipe"
	"github.com/autobrr/brrito/pkg/errors"
)

// outputLines is how much of what a failed command printed its error
// carries: the end, where the reason is.
const outputLines = 20

// execError is a command that failed on the machine, with the end of what
// it printed. The error of the exec already carries its stderr.
type execError struct {
	cause  error
	stdout string
}

func (e *execError) Error() string {
	if e.stdout == "" {
		return e.cause.Error()
	}

	return e.cause.Error() + "\n" + e.stdout
}

func (e *execError) Unwrap() error {
	return e.cause
}

// tail returns the last lines of out.
func tail(out string) string {
	lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
	if len(lines) > outputLines {
		lines = lines[len(lines)-outputLines:]
	}

	return strings.TrimSpace(strings.Join(lines, "\n"))
}

// exec runs a command on the machine that has to succeed, and returns what
// it printed.
func (t *Test) exec(ctx context.Context, command ...string) (string, error) {
	res, err := t.machine.Exec(ctx, command...)
	if err != nil {
		return res.Stdout, &execError{cause: err, stdout: tail(res.Stdout)}
	}

	return res.Stdout, nil
}

// sh runs a bash script on the machine that has to succeed, and returns what
// it printed, trimmed. args are the script's $1 and on.
func (t *Test) sh(ctx context.Context, script string, args ...string) (string, error) {
	out, err := t.exec(ctx, append([]string{"bash", "-c", script, "bash"}, args...)...)

	return strings.TrimSpace(out), err
}

// run runs a brrito command that has to succeed, and returns what it
// printed.
func (t *Test) run(ctx context.Context, args ...string) (string, error) {
	return t.exec(ctx, slices.Concat(t.brrito, args)...)
}

// try runs a brrito command that may fail, and returns its exit code with
// what it printed, stdout then stderr, where the error of a failed command
// is. err is only for a command that could not run at all.
func (t *Test) try(ctx context.Context, args ...string) (int, string, error) {
	res, err := t.machine.Exec(ctx, slices.Concat(t.brrito, args)...)
	if err != nil && res.ExitCode == 0 {
		return 0, res.Stdout + res.Stderr, errors.Wrap(err, "could not run brrito %s", args[0])
	}

	return res.ExitCode, res.Stdout + res.Stderr, nil
}

// instanceStatus is the part of brrito status the test reads.
type instanceStatus struct {
	Name    string `json:"name"`
	Version string `json:"version"`
	Unit    string `json:"unit"`
	Enabled bool   `json:"enabled"`
	Active  string `json:"active"`
	Health  *struct {
		OK     bool   `json:"ok"`
		Detail string `json:"detail"`
	} `json:"health"`
}

func (t *Test) status(ctx context.Context) (instanceStatus, error) {
	var st instanceStatus

	out, err := t.run(ctx, "status", t.recipe.Name, "--output=json")
	if err != nil {
		return st, err
	}

	if err := json.Unmarshal([]byte(out), &st); err != nil {
		return st, errors.Wrap(err, "could not read brrito status of %s", t.recipe.Name)
	}

	return st, nil
}

// up returns the status of the app once it checked that its unit runs and
// starts at boot, and that it answers its health check, for an app that has
// either. want is the version it has to run, or empty for any.
func (t *Test) up(ctx context.Context, want string) (instanceStatus, error) {
	st, err := t.status(ctx)
	if err != nil {
		return st, err
	}

	switch {
	case st.Unit != "" && st.Active != "active":
		return st, errors.New("unit %s of %s is %s, not active", st.Unit, t.recipe.Name, st.Active)
	case st.Unit != "" && !st.Enabled:
		return st, errors.New("unit %s of %s does not start at boot", st.Unit, t.recipe.Name)
	case st.Health != nil && !st.Health.OK:
		return st, errors.New("%s is not healthy: %s", t.recipe.Name, st.Health.Detail)
	case want != "" && st.Version != want:
		return st, errors.New("%s runs %s, not %s", t.recipe.Name, st.Version, want)
	}

	return st, nil
}

// files lists every path where an install may leave something behind,
// sorted. A directory that is missing makes find fail, and what it found is
// still the answer.
func (t *Test) files(ctx context.Context) ([]string, error) {
	out, err := t.sh(ctx, "find /etc /home /opt /root /srv /usr/local /var/lib/brrito -xdev 2>/dev/null | sort; true")
	if err != nil {
		return nil, err
	}

	return strings.Split(out, "\n"), nil
}

// answer is what the proxy answered: the status code, and the challenge
// of a 401, which names who asks for the login.
type answer struct {
	code      int
	challenge string
}

// ask asks the proxy on port 80 for path, with a basic auth login when
// user is set. bash speaks the HTTP, so the image needs no curl. A reload
// returns before the proxy has read its config, so port 80 can be closed
// for a moment, and the connect waits for it.
func (t *Test) ask(ctx context.Context, path, user, password string) (answer, error) {
	header := ""
	if user != "" {
		header = "Authorization: Basic " + basicAuth(user, password) + `\r\n`
	}

	out, err := t.sh(ctx, `
for try in $(seq 50); do
	if exec 3<>/dev/tcp/127.0.0.1/80; then break; fi 2>/dev/null
	sleep 0.1
done
printf 'GET %s HTTP/1.0\r\nHost: localhost\r\n%b\r\n' "$1" "$2" >&3
IFS= read -r line <&3
printf '%s\n' "${line%$'\r'}"
while IFS= read -r line <&3; do
	line=${line%$'\r'}
	[ -z "$line" ] && break
	case ${line,,} in www-authenticate:*) printf '%s\n' "${line#*:}" ;; esac
done
`, path, header)
	if err != nil {
		return answer{}, err
	}

	status, challenge, _ := strings.Cut(out, "\n")

	fields := strings.Fields(status)
	if len(fields) < 2 {
		return answer{}, errors.New("no status line from the proxy for %s: '%s'", path, status)
	}

	code, err := strconv.Atoi(fields[1])
	if err != nil {
		return answer{}, errors.Wrap(err, "could not read the status line from the proxy for %s: '%s'", path, status)
	}

	return answer{code: code, challenge: strings.TrimSpace(challenge)}, nil
}

// until asks for path until the answer satisfies ok or the time is up, and
// returns the last answer.
func (t *Test) until(ctx context.Context, wait time.Duration, path, user, password string, ok func(answer) bool) (answer, error) {
	deadline := time.Now().Add(wait)

	for {
		a, err := t.ask(ctx, path, user, password)
		if err != nil || ok(a) || time.Now().After(deadline) {
			return a, err
		}

		select {
		case <-ctx.Done():
			return a, errors.Wrap(ctx.Err(), "could not ask the proxy for %s", path)
		case <-time.After(500 * time.Millisecond):
		}
	}
}

// unitFile is the file brrito writes for a unit: the unit itself, or the
// Quadlet file Podman makes the unit of.
func (t *Test) unitFile(unit string) string {
	if t.source == recipe.SourceImage {
		return "/etc/containers/systemd/" + strings.TrimSuffix(unit, ".service") + ".container"
	}

	return "/etc/systemd/system/" + unit
}

// key is how brrito names the instance in what it prints.
func (t *Test) key() string {
	if t.recipe.Machine() {
		return t.recipe.Name
	}

	return t.owner + "/" + t.recipe.Name
}

// instanceDir is where brrito keeps the instance's state.
func (t *Test) instanceDir() string {
	owner := t.owner
	if t.recipe.Machine() {
		owner = "@machine"
	}

	return "/var/lib/brrito/instances/" + owner + "/" + t.recipe.Name
}

// configDir is the app's config directory, which a remove without a purge
// keeps. A machine's app has none in a home.
func (t *Test) configDir() string {
	if t.recipe.Machine() {
		return ""
	}

	return t.ownerHome + "/.config/" + t.recipe.Name
}

// installArgs are the arguments of brrito install for the recipe, or for a
// recipe it requires: the owner for an app that has one, and the source
// when it is not the recipe's default.
func (t *Test) installArgs(r *recipe.Recipe, source string, more ...string) []string {
	args := []string{"install", r.Name}

	if !r.Machine() {
		args = append(args, "--owner", t.owner)
	}

	if source != "" && source != r.Source.Default {
		args = append(args, "--source", source)
	}

	return append(args, more...)
}

// pins returns the versions of the lock that have a build of the test's
// source for the machine's architecture and the recipe's default variants,
// newest first.
func (t *Test) pins() []string {
	variants := t.variants()

	var versions []string

	for _, version := range t.recipe.Lock.Versions {
		if version.Has(t.source, t.arch, variants) {
			versions = append(versions, version.Version)
		}
	}

	return versions
}

// variants are the recipe's variants at their defaults, which the test
// installs, or nil for a recipe that has none.
func (t *Test) variants() map[string]string {
	if len(t.recipe.Variants) == 0 {
		return nil
	}

	variants := make(map[string]string, len(t.recipe.Variants))
	for name, variant := range t.recipe.Variants {
		variants[name] = variant.Default
	}

	return variants
}

// under reports whether name is dir or inside it.
func under(name, dir string) bool {
	return name == dir || strings.HasPrefix(name, dir+"/")
}

// names reports whether a path is the app's by its name: the route of the
// app, a file or a directory named for it.
func names(path, name string) bool {
	base := path[strings.LastIndex(path, "/")+1:]

	return base == name || strings.HasPrefix(base, name+".") || strings.Contains(path, "/"+name+"/")
}
