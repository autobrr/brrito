package engine

import (
	"fmt"
	"maps"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/autobrr/brrito/internal/recipe"
	"github.com/autobrr/brrito/pkg/errors"
)

// unitTemplate is the service every native instance runs as.
//
// Type=exec makes a start fail when the program cannot be run at all, where
// the default would report success and fail a moment later. An app that
// tells systemd when it is ready gets Type=notify, and its start fails when
// it gives up before that. The app runs as its owner, or as the user brrito
// made for it, and never as root.
//
// Restart=always starts the app again after it exits on its own, a clean
// exit included. Sonarr 4 restarts from its web UI by starting a copy of
// itself and exiting 0, and systemd stops the copy with the rest of the unit.
// A stop from systemctl or brrito is not restarted.
const unitTemplate = `# Written by brrito. A change made here is undone by the next apply.
[Unit]
Description={{description}} ({{instance}})
After=network-online.target
Wants=network-online.target

[Service]
Type={{type}}
User={{owner}}
{{own}}{{environment}}ExecStart={{exec}}
{{reload}}Restart=always
RestartSec=5

[Install]
WantedBy=multi-user.target
`

// rxpExpression matches what recipe.Render replaces.
var rxpExpression = regexp.MustCompile(`\{\{[^{}]*\}\}`)

// unitText renders the instance's unit file.
func (i *instance) unitText() (string, error) {
	command, err := i.commandLine(i.recipe.Service.Exec)
	if err != nil {
		return "", err
	}

	reload := ""
	if i.recipe.Service.Reload != "" {
		line, err := i.commandLine(i.recipe.Service.Reload)
		if err != nil {
			return "", err
		}

		reload = "ExecReload=" + line + "\n"
	}

	environment, err := i.unitEnvironment()
	if err != nil {
		return "", err
	}

	serviceType := "exec"
	if i.recipe.Service.Notify {
		serviceType = "notify"
	}

	owner := i.key.Owner
	if i.recipe.User != nil {
		owner = i.recipe.User.Name
	}

	text, err := recipe.Render(unitTemplate, map[string]string{
		"description": unitValue(i.recipe.Description),
		"instance":    unitValue(i.key.Name),
		"type":        serviceType,
		"owner":       unitValue(owner),
		"own":         i.unitOwn(),
		"environment": environment,
		"exec":        command,
		"reload":      reload,
	})
	if err != nil {
		return "", errors.Wrap(err, "could not render unit of instance: %s", i.key)
	}

	return text, nil
}

// unitOwn renders what the unit of an app with a user of its own has on
// top: the capabilities its recipe gives it and no other, and a directory
// in /run that is the user's and its group's alone, named as the unit is.
// The app has no other place for a socket that only it may open. systemd
// makes the directory at each start and takes it away at each stop.
func (i *instance) unitOwn() string {
	if i.recipe.User == nil {
		return i.unitSocket()
	}

	var lines strings.Builder

	// The capabilities are all the app can ever hold: the bounding set
	// keeps what it starts from getting another, and NoNewPrivileges keeps
	// a setuid program or a file's own capabilities from giving it more.
	if capabilities := strings.Join(i.recipe.Service.Capabilities, " "); capabilities != "" {
		lines.WriteString("AmbientCapabilities=" + capabilities + "\n")
		lines.WriteString("CapabilityBoundingSet=" + capabilities + "\n")
		lines.WriteString("NoNewPrivileges=yes\n")
	}

	lines.WriteString("RuntimeDirectory=" + unitValue(strings.TrimSuffix(unitName(i.key), ".service")) + "\n")
	lines.WriteString("RuntimeDirectoryMode=0750\n")

	return lines.String()
}

// unitSocket renders what the unit of an app whose route serves a directory
// has on top: a directory in /run for the socket its PHP-FPM listens on,
// named as the unit is. It is the owner's, and anyone passes through it
// without reading what it holds, as the proxy's user has to reach the
// socket. Who opens the socket is PHP-FPM's to say, in what it puts on it.
func (i *instance) unitSocket() string {
	if i.recipe.Route == nil || i.recipe.Route.PHP == nil {
		return ""
	}

	return "RuntimeDirectory=" + unitValue(filepath.Base(i.runtimeDir())) + "\nRuntimeDirectoryMode=0711\n"
}

// commandLine renders a command line of the service: the one that starts
// it, or the one that has it read its config again. The recipe writes it
// in systemd's syntax, and every value that goes in is escaped to stay one
// literal piece of the word it lands in. Tried on systemd 262.
//
// systemd splits the line at spaces and quotes, reads C escapes and %
// specifiers, and expands $VAR and ${VAR} in the arguments. It leaves a $ in
// the program's path as it is, so the program's word is escaped without that.
func (i *instance) commandLine(line string) (string, error) {
	exec := strings.ReplaceAll(line, "%", "%%")

	// The program's word ends at the first space outside an expression.
	masked := rxpExpression.ReplaceAllStringFunc(exec, func(expression string) string {
		return strings.Repeat("x", len(expression))
	})

	end := strings.IndexFunc(masked, unicode.IsSpace)
	if end < 0 {
		end = len(exec)
	}

	program, err := recipe.Render(exec[:end], escaped(i.values, execProgram))
	if err != nil {
		return "", errors.Wrap(err, "could not render service of recipe: %s", i.recipe.Name)
	}

	args, err := recipe.Render(exec[end:], escaped(i.values, execArgument))
	if err != nil {
		return "", errors.Wrap(err, "could not render service of recipe: %s", i.recipe.Name)
	}

	return program + args, nil
}

func escaped(values map[string]string, escape func(string) string) map[string]string {
	out := make(map[string]string, len(values))
	for name, value := range values {
		out[name] = escape(value)
	}

	return out
}

// execArgument escapes a value for an argument of the command line. On top
// of what the program's path needs, a $ is doubled, and a ; goes in as a hex
// escape, since a ; that makes up a word ends the command.
func execArgument(value string) string {
	return strings.NewReplacer("$", "$$", ";", `\x3b`).Replace(execProgram(value))
}

// execProgram escapes a value for the program's path.
func execProgram(value string) string {
	var b strings.Builder

	for _, r := range value {
		switch {
		case r == '\\':
			b.WriteString(`\\`)
		case r == '"':
			b.WriteString(`\"`)
		case r == '\'':
			b.WriteString(`\'`)
		case r == ' ':
			b.WriteString(`\s`)
		case r == '%':
			b.WriteString("%%")
		case r < ' ' || r == 0x7f:
			fmt.Fprintf(&b, `\x%02x`, r)
		default:
			b.WriteRune(r)
		}
	}

	return b.String()
}

// unitEnvironment renders the service's environment as one Environment= line
// per variable. They go in name order, so the unit comes out the same on
// every run and only a real change rewrites it.
//
// A variable made of the route is left out while there is no route, so the
// app keeps the base URL its own config gives it. Any other value goes in as
// it is, an empty one too.
func (i *instance) unitEnvironment() (string, error) {
	var lines strings.Builder

	for _, name := range slices.Sorted(maps.Keys(i.recipe.Service.Env)) {
		value, err := recipe.Render(i.recipe.Service.Env[name], i.values)
		if err != nil {
			return "", errors.Wrap(err, "could not render service env %s of recipe: %s", name, i.recipe.Name)
		}

		if value == "" && usesRoute(i.recipe.Service.Env[name]) {
			continue
		}

		lines.WriteString("Environment=" + unitQuoted(name+"="+value) + "\n")
	}

	return lines.String(), nil
}

// usesRoute reports whether a text takes a variable of the route, which is
// empty for an instance no proxy serves.
func usesRoute(text string) bool {
	names, _ := recipe.Variables(text)

	return slices.ContainsFunc(names, func(name string) bool {
		return name == recipe.VarBaseURL || name == recipe.VarRoutePath || name == recipe.VarProxyUser
	})
}

// unitQuoted puts a value in double quotes, which systemd needs around one
// that holds a space. Inside them a backslash starts an escape and a quote
// ends the value, so both are escaped.
func unitQuoted(value string) string {
	value = strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(value)

	return `"` + unitValue(value) + `"`
}

// unitValue makes a value safe to put in a unit file. systemd reads % as the
// start of a specifier such as %h, and a line break would start a new
// setting.
func unitValue(value string) string {
	value = strings.NewReplacer("\r", " ", "\n", " ").Replace(value)

	return strings.ReplaceAll(value, "%", "%%")
}
