package engine

import (
	"io/fs"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/autobrr/brrito/internal/recipe"
	"github.com/autobrr/brrito/internal/resource"
	"github.com/autobrr/brrito/pkg/errors"
)

const (
	// containerStop is how long a container gets to end after it is told
	// to, before Podman kills it. It is the time systemd gives a native
	// unit, so an app has as long to write out what it holds on both.
	// Podman's own is 10 seconds, after which the unit reads as failed.
	containerStop = 90
	// localtime is the machine's time zone, as a file.
	localtime = "/etc/localtime"
	// unitStop is how long systemd waits for the stop of the container's
	// unit. It has to outlast containerStop: a wait that ends first has
	// systemd kill Podman in the middle of the stop.
	unitStop = containerStop + 10
)

// quadletTemplate is the Quadlet file of an instance in a container, of
// which Podman makes the service the instance runs as.
//
// The container is on the machine's own network, so the app binds what the
// recipe has it bind, as it does natively: a port on 127.0.0.1 is closed to
// other machines, and one on every address is open to them. Podman's own
// network would publish a port on 127.0.0.1 and still leave it open to a
// machine on the same network segment.
//
// A comment starts with a number sign. Podman 4.9 cannot read a file with
// one that starts with a semicolon.
const quadletTemplate = `# Written by brrito. A change made here is undone by the next apply.
[Unit]
Description={{description}} ({{instance}})
After=network-online.target
Wants=network-online.target

[Container]
Image={{image}}
ContainerName={{container}}
Network=host
{{timezone}}{{user}}{{volumes}}{{environment}}{{exec}}{{entrypoint}}PodmanArgs=--stop-timeout={{stop}}

[Service]
Restart=always
RestartSec=5
TimeoutStopSec={{timeout}}

[Install]
WantedBy=multi-user.target
`

// resolveDataRoot sets the directory an instance in a container sees its
// owner's data in: what the request sets, then what state recorded, then
// the owner's home. It returns what the request sets without the setting.
//
// The app sees the directory at the path it has on the machine, in one
// mount, so a path it hands to another app means the same there, and a move
// within the directory stays a rename.
func (e *Engine) resolveDataRoot(i *instance, set map[string]string) (map[string]string, error) {
	asked, isAsked := set[recipe.SetDataRoot]

	if !i.contained() {
		if isAsked && i.recipe.Source.Image != nil {
			return nil, errors.Invalid("%s is where a container sees its owner's data, and instance %s runs on the machine itself", recipe.SetDataRoot, i.key)
		}

		return set, nil
	}

	// The config directory is mounted too, and is made of the home.
	if err := recipe.CheckMount(i.configDir()); err != nil {
		return nil, errors.Invalid("instance %s cannot run in a container: its config directory '%s' %s", i.key, i.configDir(), err)
	}

	i.dataRoot = i.owner.Home
	if i.recorded != nil {
		if kept, ok := i.recorded.Inputs[recipe.SetDataRoot]; ok {
			i.dataRoot = kept
		}
	}

	if isAsked {
		i.dataRoot = asked

		set = maps.Clone(set)
		delete(set, recipe.SetDataRoot)
	}

	if err := e.checkDataRoot(i); err != nil {
		return nil, err
	}

	return set, nil
}

// checkDataRoot holds the data root to a directory that is there, that a
// volume can name, and that leaves the image's own config directory alone.
func (e *Engine) checkDataRoot(i *instance) error {
	root, image := i.dataRoot, i.recipe.Source.Image
	config := image.Mount(i.configDir())

	if err := recipe.CheckMount(root); err != nil {
		return errors.Invalid("%s '%s' %s", recipe.SetDataRoot, root, err)
	}

	// A config directory at its own path is the same directory through
	// either mount, in the data root or beside it.
	if !image.AtItsPath() && (within(root, config) || within(config, root)) {
		return errors.Invalid("%s '%s' and %s, where the image keeps the app's config, would be mounted one over the other", recipe.SetDataRoot, root, config)
	}

	info, err := e.host.Stat(root)

	switch {
	// Nobody set the home, so the message names what can be set.
	case errors.Is(err, fs.ErrNotExist) && root == i.owner.Home:
		return errors.Invalid("the home of %s, '%s', is not there, and a container sees its owner's data in it: make the directory, or set %s to another", i.key.Owner, root, recipe.SetDataRoot)
	case errors.Is(err, fs.ErrNotExist):
		return errors.Invalid("%s '%s' is not there: make the directory first", recipe.SetDataRoot, root)
	case err != nil:
		return errors.Wrap(err, "could not check %s of instance: %s", recipe.SetDataRoot, i.key)
	case !info.IsDir():
		return errors.Invalid("%s '%s' is not a directory", recipe.SetDataRoot, root)
	}

	return nil
}

// within reports whether a path is dir or below it.
func within(path, dir string) bool {
	return path == dir || strings.HasPrefix(path, dir+"/")
}

// setDataRoot keeps the data root with the inputs, where state has it, when
// it is not the owner's home. No template gets it.
func (i *instance) setDataRoot() {
	if i.contained() && i.dataRoot != i.owner.Home {
		i.inputs[recipe.SetDataRoot] = i.dataRoot
	}
}

// reference names the image the instance runs, for Podman and for people at
// once: the repository, the tag and the digest.
func (i *instance) reference() string {
	return i.image.Pinned()
}

// quadletText renders the Quadlet file of an instance in a container. zoned
// says the machine has a time zone for the container to take.
func (i *instance) quadletText(zoned bool) (string, error) {
	image := i.recipe.Source.Image

	environment, err := i.containerEnvironment()
	if err != nil {
		return "", err
	}

	exec, err := i.containerExec()
	if err != nil {
		return "", err
	}

	// The recipe checked the path, which needs no quoting.
	entrypoint := ""
	if image.Entrypoint != "" {
		entrypoint = "PodmanArgs=--entrypoint=" + image.Entrypoint + "\n"
	}

	uid, gid := strconv.Itoa(i.owner.UID), strconv.Itoa(i.owner.GID)

	// An image that runs as any user starts as the owner. One that switches
	// user itself starts as its image has it, and is told who to become.
	user := "User=" + uid + "\nGroup=" + gid + "\n"
	if image.Owner == recipe.ImageOwnerPUID {
		user = ""
		environment = "Environment=" + recipe.EnvPUID + "=" + uid + "\nEnvironment=" + recipe.EnvPGID + "=" + gid + "\n" + environment
	}

	// A container starts in UTC, and its app would log and plan in another
	// time than it does natively. Podman fails the start when told to take
	// the zone of a machine that has none, as a minimal image is.
	timezone := ""
	if zoned {
		timezone = "Timezone=local\n"
	}

	text, err := recipe.Render(quadletTemplate, map[string]string{
		"description": unitValue(i.recipe.Description),
		"instance":    unitValue(i.key.Name),
		"image":       i.reference(),
		"container":   strings.TrimSuffix(unitName(i.key), ".service"),
		"timezone":    timezone,
		"user":        user,
		"volumes":     i.volumes(),
		"environment": environment,
		"exec":        exec,
		"entrypoint":  entrypoint,
		"stop":        strconv.Itoa(containerStop),
		"timeout":     strconv.Itoa(unitStop),
	})
	if err != nil {
		return "", errors.Wrap(err, "could not render unit of instance: %s", i.key)
	}

	return text, nil
}

// volumes renders the directories of the machine the container sees: the
// instance's config directory, where the image keeps its config, and the
// data root at its own path.
//
// A mount that comes under the data root later, as a disk or a network share
// does, shows in the container too: Podman's own propagation would leave the
// app writing to the directory under it.
func (i *instance) volumes() string {
	image, config, root := i.recipe.Source.Image, i.configDir(), i.dataRoot

	volumes := "Volume=" + root + ":" + root + ":rslave\n"

	// A config directory the container sees at its own path, inside the
	// data root, is there through that mount. A mount of its own would part
	// the two, and a move from one to the other would be a copy.
	if image.AtItsPath() && within(config, root) {
		return volumes
	}

	return "Volume=" + config + ":" + image.Mount(config) + "\n" + volumes
}

// containerValues are the values of what the container starts with: the
// instance's, and the data root, which only a container has.
func (i *instance) containerValues() map[string]string {
	values := maps.Clone(i.values)
	values[recipe.VarDataRoot] = i.dataRoot

	return values
}

// containerEnvironment renders the container's environment as one
// Environment= line per variable, in name order.
//
// A variable made of the route is left out while there is no route, as in a
// native unit, so the app keeps the base URL its own config gives it.
func (i *instance) containerEnvironment() (string, error) {
	env, values := i.recipe.Source.Image.Env, i.containerValues()

	var lines strings.Builder

	for _, name := range slices.Sorted(maps.Keys(env)) {
		value, err := recipe.Render(env[name], values)
		if err != nil {
			return "", errors.Wrap(err, "could not render source.image env %s of recipe: %s", name, i.recipe.Name)
		}

		if value == "" && usesRoute(env[name]) {
			continue
		}

		word, err := quadletWord(name + "=" + value)
		if err != nil {
			return "", errors.Wrap(err, "could not render source.image env %s of recipe: %s", name, i.recipe.Name)
		}

		lines.WriteString("Environment=" + word + "\n")
	}

	return lines.String(), nil
}

// containerExec renders the arguments that follow the image, as one Exec=
// line, or nothing for an image that starts the app as the recipe needs it.
func (i *instance) containerExec() (string, error) {
	args := i.recipe.Source.Image.Exec
	if len(args) == 0 {
		return "", nil
	}

	words := make([]string, 0, len(args))
	values := i.containerValues()

	for n, arg := range args {
		value, err := recipe.Render(arg, values)
		if err != nil {
			return "", errors.Wrap(err, "could not render source.image exec argument %d of recipe: %s", n+1, i.recipe.Name)
		}

		// The recipe's own argument is neither, and an input's value can
		// make one of it. systemd takes a semicolon on its own for the end
		// of the command however it is quoted, and an argument that is
		// nothing would be one the recipe never meant to pass.
		if value == "" || value == ";" {
			return "", errors.Invalid("source.image exec argument %d of recipe %s comes out as '%s', which a unit file cannot pass", n+1, i.recipe.Name, value)
		}

		word, err := quadletWord(value)
		if err != nil {
			return "", errors.Wrap(err, "could not render source.image exec argument %d of recipe: %s", n+1, i.recipe.Name)
		}

		words = append(words, word)
	}

	return "Exec=" + strings.Join(words, " ") + "\n", nil
}

// quadletWord quotes a value as one word of an Exec= or Environment= line
// of a Quadlet file, so that the program in the container gets it as it is.
//
// Quadlet reads the line as systemd reads a command: it splits at spaces
// outside quotes and reads C escapes, so a backslash and a quote are
// escaped. It then writes the word onto the line that starts Podman, which
// systemd reads again: there a % starts a specifier and a $ a variable of
// the manager's own environment, and each is doubled to stay itself.
//
// A control character has no place in a unit file, where a line break
// starts a new setting.
func quadletWord(value string) (string, error) {
	if err := recipe.CheckValue(value); err != nil {
		return "", err //nolint:wrapcheck // The callers say which value.
	}

	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, "%", "%%", "$", "$$").Replace(value) + `"`, nil
}

// zoned reports whether the machine has a time zone. A link that leads
// nowhere is none.
func (e *Engine) zoned() (bool, error) {
	_, err := e.host.Stat(localtime)

	switch {
	case err == nil:
		return true, nil
	case errors.Is(err, fs.ErrNotExist):
		return false, nil
	default:
		return false, errors.Wrap(err, "could not read the machine's time zone")
	}
}

// containerUnit builds the unit of an instance in a container.
func (e *Engine) containerUnit(i *instance) (managed, error) {
	zoned, err := e.zoned()
	if err != nil {
		return nil, err
	}

	text, err := i.quadletText(zoned)
	if err != nil {
		return nil, err
	}

	return resource.NewQuadletUnit(e.host, e.host, e.host, i.unit(), []byte(text)), nil
}
