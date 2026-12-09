package engine

import (
	"maps"
	"slices"
	"strings"

	"github.com/autobrr/bale/internal/recipe"
	"github.com/autobrr/bale/pkg/errors"
)

// unitTemplate is the service every native instance runs as.
//
// Type=exec makes a start fail when the program cannot be run at all, where
// the default would report success and fail a moment later. The app runs as
// its owner and never as root.
const unitTemplate = `# Written by bale. A change made here is undone by the next apply.
[Unit]
Description={{description}} ({{instance}})
After=network-online.target
Wants=network-online.target

[Service]
Type=exec
User={{owner}}
{{environment}}ExecStart={{exec}}
Restart=on-failure
RestartSec=5

[Install]
WantedBy=multi-user.target
`

// unitText renders the instance's unit file.
func (i *instance) unitText() (string, error) {
	command, err := recipe.Render(i.recipe.Service.Exec, i.values)
	if err != nil {
		return "", errors.Wrap(err, "could not render service of recipe: %s", i.recipe.Name)
	}

	environment, err := i.unitEnvironment()
	if err != nil {
		return "", err
	}

	text, err := recipe.Render(unitTemplate, map[string]string{
		"description": unitValue(i.recipe.Description),
		"instance":    unitValue(i.key.Name),
		"owner":       unitValue(i.key.Owner),
		"environment": environment,
		"exec":        unitValue(command),
	})
	if err != nil {
		return "", errors.Wrap(err, "could not render unit of instance: %s", i.key)
	}

	return text, nil
}

// unitEnvironment renders the service's environment as one Environment= line
// per variable. They go in name order, so the unit comes out the same on
// every run and only a real change rewrites it.
func (i *instance) unitEnvironment() (string, error) {
	var lines strings.Builder

	for _, name := range slices.Sorted(maps.Keys(i.recipe.Service.Env)) {
		value, err := recipe.Render(i.recipe.Service.Env[name], i.values)
		if err != nil {
			return "", errors.Wrap(err, "could not render service env %s of recipe: %s", name, i.recipe.Name)
		}

		lines.WriteString("Environment=" + unitQuoted(name+"="+value) + "\n")
	}

	return lines.String(), nil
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
