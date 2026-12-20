package recipe

import (
	"regexp"
	"slices"
	"strings"

	"github.com/autobrr/brrito/pkg/errors"
)

// Variables every recipe can use. A recipe never spells out a path: it builds
// each one from these, so the engine decides where an instance lives.
const (
	// VarInstance is the instance's name.
	VarInstance = "instance"
	// VarOwner is the user the instance runs as, and VarHome that user's home.
	VarOwner = "owner"
	VarHome  = "home"
	// VarConfigDir is where the instance keeps its config and its own data.
	VarConfigDir = "config_dir"
	// VarBin is the directory holding the executables of the installed version.
	VarBin = "bin"
	// VarFiles is the directory holding the download of the installed
	// version as it was unpacked, for an app that is more than its
	// executables, such as a tree of PHP files a proxy serves. It is root's
	// and anyone reads it, as the executables are.
	VarFiles = "files"
	// VarVersion is the installed version.
	VarVersion = "version"
	// VarBaseURL is the path a proxy serves the instance under, such as
	// /autobrr, and empty when no proxy does. Only a recipe with a route has
	// it. An app is told its base URL with it, and answers at
	// {{base_url}}/ either way.
	VarBaseURL = "base_url"
	// VarRoutePath is the base URL with a slash after it, such as /autobrr/,
	// for an app that wants its base URL so. It is empty when no proxy
	// serves the instance, where {{base_url}}/ is a lone slash.
	VarRoutePath = "route_path"
	// VarPHPSocket is the Unix socket the proxy hands the .php files of the
	// instance's route to, which the app has its PHP-FPM listen on. Only a
	// recipe with route.php has it. It is in a directory in /run that
	// systemd makes for the unit, the owner's, which anyone passes through
	// and no one else lists. A port on loopback would let every user of the
	// machine run a script as the owner, since FastCGI has no login.
	VarPHPSocket = "php_socket"
	// VarProxyUser is the user the proxy runs as, whom PHP-FPM lets open
	// the socket beside its owner, as with listen.acl_users. It is empty
	// when no proxy serves the instance. Only a recipe with route.php has
	// it.
	VarProxyUser = "proxy_user"
	// VarDataRoot is the directory an instance in a container sees its
	// owner's data in, at the path it has on the machine. Only what the
	// container starts with has it: its arguments and its environment.
	VarDataRoot = "data_root"
)

// Prefixes of the variables a recipe declares itself.
const (
	prefixInput   = "inputs."
	prefixVariant = "variants."
	prefixExtra   = "extra."
	prefixSecret  = "secrets."
	// prefixConfigDirOf starts the variable that holds the config directory
	// of the instance an instance input names.
	prefixConfigDirOf = "config_dir_of."
)

var engineVariables = []string{VarInstance, VarOwner, VarHome, VarConfigDir, VarBin, VarFiles, VarVersion}

var (
	rxpExpression = regexp.MustCompile(`\{\{([^{}]*)\}\}`)
	rxpVariable   = regexp.MustCompile(`^[a-z][a-z0-9_]*(\.[a-z][a-z0-9_]*)?$`)
)

// VarInput is the name of the variable that holds an input's value.
func VarInput(name string) string {
	return prefixInput + name
}

// VarConfigDirOf is the name of the variable that holds the config directory
// of the instance an instance input names. The app finds what that instance
// keeps there, such as the socket of an rTorrent. It is the same owner's,
// so the app reaches it.
func VarConfigDirOf(input string) string {
	return prefixConfigDirOf + input
}

// IsInstanceName reports whether name can be the name of an instance, which
// follows the rule for a recipe's name.
func IsInstanceName(name string) bool {
	return rxpRecipeName.MatchString(name)
}

// VarExtra is the name of the variable that holds the directory an extra
// download of the installed version is unpacked in. It is root's and anyone
// reads it, as {{files}} is.
func VarExtra(name string) string {
	return prefixExtra + name
}

// VarVariant is the name of the variable that holds a variant's value.
func VarVariant(name string) string {
	return prefixVariant + name
}

// VarSecret is the name of the variable that holds a secret, in the form the
// recipe names for it.
func VarSecret(name string) string {
	return prefixSecret + name
}

// Variables returns the names text refers to as {{name}}, each once, in
// order of first use. Anything else between double braces is an error, since
// templates substitute values and do nothing more.
func Variables(text string) ([]string, error) {
	var names []string

	for _, match := range rxpExpression.FindAllStringSubmatch(text, -1) {
		name := strings.TrimSpace(match[1])
		if !rxpVariable.MatchString(name) {
			return nil, errors.New("unsupported template expression '%s': only {{variable}} is supported", match[0])
		}

		if !slices.Contains(names, name) {
			names = append(names, name)
		}
	}

	// What is left after the valid expressions is an opening that never
	// closed. A space stands in for each expression, so that a brace before
	// one and a brace after it do not meet and read as an opening.
	if rest := rxpExpression.ReplaceAllString(text, " "); strings.Contains(rest, "{{") {
		return nil, errors.New("unclosed template expression: '{{' without a matching '}}'")
	}

	return names, nil
}

// Render replaces every {{name}} in text with its value. A name without a
// value is an error, so a typo never ends up in a config file.
func Render(text string, values map[string]string) (string, error) {
	names, err := Variables(text)
	if err != nil {
		return "", err
	}

	for _, name := range names {
		if _, ok := values[name]; !ok {
			return "", errors.New("unknown template variable '%s'", name)
		}
	}

	return rxpExpression.ReplaceAllStringFunc(text, func(expression string) string {
		return values[strings.TrimSpace(expression[2:len(expression)-2])]
	}), nil
}
