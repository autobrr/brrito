// Package recipe reads and checks recipes. A recipe is data: it declares what
// an app needs, and the engine decides how that becomes files, units and
// ports on a machine.
package recipe

import (
	"cmp"
	"io/fs"
	"maps"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/autobrr/brrito/internal/secret"
	"github.com/autobrr/brrito/pkg/errors"
)

// SchemaVersion is the recipe format this brrito reads.
const SchemaVersion = 1

const (
	// An app runs as its owner, who cannot listen on a port below 1024.
	lowestPort  = 1024
	highestPort = 65535
	// An app from a package starts as root, which can listen on any port.
	lowestPackagePort = 1

	// One check can take the 5 seconds host.Local gives a request, and an
	// answer counts once the next check finds the unit on the same run.
	minHealthTimeout = 10 * time.Second
	maxHealthTimeout = time.Hour
)

// configDirPath is how a recipe writes the directory every path starts at.
const configDirPath = "{{" + VarConfigDir + "}}"

var (
	// A recipe's name is also the default name of its instances, so it
	// follows the rule for instance names.
	rxpRecipeName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)
	rxpInputName  = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)
	rxpCapability = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)
	rxpEnvName    = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	rxpPerm       = regexp.MustCompile(`^0[0-7]{3}$`)
	// A variant value goes into error messages and templates, such as an
	// image tag, so it is held to what is safe in either.
	rxpVariantValue = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+-]{0,31}$`)
	// The unit a package ships, by its full name. A template such as
	// getty@.service names no service on its own, and an instance of one,
	// such as postgresql@16-main.service, is left out until a recipe needs it.
	rxpUnitName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,240}\.service$`)
)

var (
	// A repository as the distribution spec has one, with two limits. The
	// registry's name is in lower case and has a dot, which leaves out a
	// short name such as autobrr/autobrr: Podman would ask each registry the
	// machine lists for it and take the first that answers. No tag and no
	// digest fit, since neither a colon after the registry nor an @ does.
	rxpRepository = regexp.MustCompile(`^[a-z0-9]+(-+[a-z0-9]+)*(\.[a-z0-9]+(-+[a-z0-9]+)*)+(:[0-9]{1,5})?(/[a-z0-9]+((\.|__?|-+)[a-z0-9]+)*)+$`)
	// A path inside a container that brrito mounts something at. It goes
	// into a volume, where a colon parts host path, container path and
	// options.
	rxpMountPath = regexp.MustCompile(`^(/[A-Za-z0-9._-]+)+$`)
)

// The longest repository a registry takes, and the longest path brrito
// mounts at.
const (
	maxRepository = 255
	maxMountPath  = 255
)

// Docker Hub keeps an image with a one-part name under library, and Podman
// writes the name out that way, so the short spelling would name the image
// one way in the lock and another on the machine.
const dockerHub = "docker.io"

// What an image has at a fixed place of its own. A mount on one of these
// hides it, and the container does not start or starts without its program.
var (
	systemDirs  = []string{"/bin", "/boot", "/etc", "/lib", "/lib64", "/run", "/sbin", "/tmp", "/usr", "/var"}
	systemTrees = []string{"/dev", "/proc", "/sys"}
)

// brrito's own units start with this, so a package's unit may not.
const ownUnitPrefix = "brrito-"

var (
	// The name of a user brrito makes: what useradd takes without a word,
	// and a recipe's name fits.
	rxpUserName = regexp.MustCompile(`^[a-z][a-z0-9-]{0,30}$`)
	// The home of such a user is a directory of its own in /var/lib, where
	// the services of a machine keep their data.
	rxpUserHome = regexp.MustCompile(`^/var/lib/[a-z0-9][a-z0-9_.-]{0,62}$`)
)

// userHomeTaken is brrito's own directory in /var/lib.
const userHomeTaken = "/var/lib/brrito"

// capabilities are the Linux capabilities a recipe can give its service.
// The list is short on purpose: each one is a part of root's power.
var capabilities = []string{
	// CapNetBindService lets a service listen on a port below 1024.
	CapNetBindService,
}

// CapNetBindService lets a service that is not root listen on a port below
// 1024, as a proxy does on 80 and 443.
const CapNetBindService = "CAP_NET_BIND_SERVICE"

// Recipe is one app as recipe.toml declares it, with its lock file and its
// templates loaded.
type Recipe struct {
	// Schema is the version of the recipe format. A recipe of a version
	// this brrito does not read is refused before any other key is read.
	Schema int `toml:"schema"`
	// Name is the app's, in lowercase letters, digits and hyphens. An
	// instance has it as its name unless the user gives another.
	Name string `toml:"name"`
	// Description says in one line what the app is. brrito recipe list and
	// brrito init show it.
	Description string `toml:"description"`
	// Homepage is the app's site, an http or https URL.
	Homepage string `toml:"homepage"`
	// Provides names what the app is to other apps, such as "proxy", and
	// Requires what it cannot run without. They are names of capabilities and
	// never of recipes, so that another app can stand in.
	Provides []string `toml:"provides"`
	// Requires names the capabilities the app cannot run without, each
	// provided by another app of the machine.
	Requires []string `toml:"requires"`
	// Unsupported names the releases the app does not install on, each with
	// the reason, which ends the refusal a user reads. It is for an app the
	// release cannot run, such as one whose package there is too old. A key
	// with a dot goes in quotes, as in apt.release.
	Unsupported map[string]string `toml:"unsupported"`
	// Inputs are the values the user can set at install, by name, with --set
	// or in brrito.toml. A template gets one as {{inputs.<name>}}.
	Inputs map[string]Input `toml:"inputs"`
	// Variants are build options the user chooses, such as the libtorrent
	// line of a torrent client. Each value picks another artifact.
	Variants map[string]Variant `toml:"variants"`
	// Secrets are values brrito generates at the first install and keeps for
	// root alone, such as the password of the app's web UI.
	Secrets map[string]Secret `toml:"secrets"`
	// Release sets values that differ from one release to the next, keyed as
	// apt.release is and naming every release as it does. A template gets
	// one as {{release.<name>}}. It is for what carries a version of the
	// distro's in its name, such as the program of PHP-FPM: php-fpm8.4 on
	// Debian 13 and php-fpm8.3 on Ubuntu 24.04. A package name that differs
	// goes in apt.release.
	Release map[string]map[string]string `toml:"release"`
	// Apt lists the packages from the distro's repos that the app needs.
	Apt *Apt `toml:"apt"`
	// Source lists the ways to obtain the app: a download, an image, a
	// build, or a package of the distro.
	Source Source `toml:"source"`
	// User makes the app one of the machine's that brrito downloads: it has
	// no owner, and runs as a user of its own that brrito makes.
	User *User `toml:"user"`
	// Dirs are the directories brrito makes for an instance, below its
	// config directory.
	Dirs []Dir `toml:"dir"`
	// Files are the files brrito writes for an instance from the recipe's
	// templates, below its config directory.
	Files []File `toml:"file"`
	Data  *Data  `toml:"data"`
	// Service is how the app runs: the command brrito writes a unit around,
	// or the unit its package ships.
	Service *Service `toml:"service"`
	Health  *Health  `toml:"health"`
	// Route is how a proxy reaches the app. An instance gets a route when a
	// proxy is on the machine, and runs without one when none is.
	Route *Route `toml:"route"`
	// Proxy makes the app the proxy that serves the routes of the others.
	Proxy *Proxy `toml:"proxy"`
	Hooks *Hooks `toml:"hooks"`

	// Lock is the recipe's versions.lock.
	Lock *Lock `toml:"-"`
	// Digest names this revision of the recipe: a hash of every file Parse
	// read but the lock, as "sha256:" and the hash in hex.
	Digest string `toml:"-"`
	// Templates holds the content of every template a file refers to, by the
	// path the recipe gives.
	Templates map[string]string `toml:"-"`
	// Scripts holds the content of every hook's script and of the build's,
	// by the path the recipe gives.
	Scripts map[string]string `toml:"-"`
	// Patches holds the content of every patch of the build's, by the path
	// the recipe gives.
	Patches map[string]string `toml:"-"`
}

type InputType string

const (
	InputTypeString InputType = "string"
	InputTypePort   InputType = "port"
	// InputTypeInstance is the name of another instance of the same owner,
	// which the app uses, as ruTorrent uses an rTorrent.
	InputTypeInstance InputType = "instance"
)

// inputTypes are the types an input can have, in the order a message names
// them.
var inputTypes = []InputType{InputTypeString, InputTypePort, InputTypeInstance}

func (t InputType) String() string {
	return string(t)
}

// Input is a value the user can set at install.
type Input struct {
	// Type is what the value is: a string, a port, or the name of another
	// instance of the same owner.
	Type InputType `toml:"type"`
	// Description says what the input sets. brrito init shows it as the
	// help of its question.
	Description string `toml:"description"`
	// Default is what the input is when the user does not set it. An input
	// without one is required, except a port: the engine picks a free one.
	// For a port the default is a preference, and the engine takes the next
	// free port when it is taken.
	Default any `toml:"default"`
	// Ask marks an input brrito init asks for. Every other input keeps its
	// default there, and takes --set or brrito.toml to change.
	Ask bool `toml:"ask"`
	// Provides is the capability the instance an instance input names has
	// to provide, such as "rtorrent". The recipe requires it. The engine
	// refuses a name that is no instance of the same owner, or one of a
	// recipe that does not provide it, and a template gets the config
	// directory of the instance as {{config_dir_of.<input>}}.
	Provides string `toml:"provides"`
}

// DefaultString returns the default as the engine stores every input, and
// whether the input has one.
func (i Input) DefaultString() (string, bool) {
	switch v := i.Default.(type) {
	case string:
		return v, true
	case int64:
		return strconv.FormatInt(v, 10), true
	default:
		return "", false
	}
}

// Variant is a build option. The lock has an artifact per value, and the
// user picks one with --set like an input.
type Variant struct {
	// Description says in one line what the choice is. brrito init shows
	// it as the help of its question.
	Description string `toml:"description"`
	// Values lists the choices, and the lock has an artifact for each.
	Values []string `toml:"values"`
	// Default is required, so an install never has to ask. A variant added
	// to a recipe defaults to the build the recipe shipped before: instances
	// installed until then are taken to run it.
	Default string `toml:"default"`
}

// Secret is a value brrito generates at the first install, or the user gives
// it, and that the instance then keeps. A template gets it in the form the
// app reads, such as the hash of a password, so the value itself need never
// be in a file the app's user can read.
type Secret struct {
	// Description says in one line what the secret is.
	Description string `toml:"description"`
	// Form is what a template gets. Parse fills in plain when the recipe
	// names none.
	Form secret.Form `toml:"form"`
	// Length is how many characters brrito generates, for an app that wants a
	// longer value than secret.DefaultLength. A value the user gives is not
	// held to it. An instance keeps its value, so a secret generated past
	// secret.MaxBcryptLength cannot move to the bcrypt form later. It is a
	// pointer so that length = 0 is refused and not read as unset.
	Length *int `toml:"length"`
}

// Generate returns a new value for the secret, of the length the recipe
// names.
func (s Secret) Generate() string {
	if s.Length == nil {
		return secret.Generate(secret.DefaultLength)
	}

	return secret.Generate(*s.Length)
}

// Source lists the ways to obtain the app and names the one an install takes
// when the user names none. A recipe can offer a download, an image and a
// build side by side. A package is an app's one source.
type Source struct {
	// Default is the kind of source an install takes when the user names
	// none, one the recipe declares.
	Default  string    `toml:"default"`
	Prebuilt *Prebuilt `toml:"prebuilt"`
	Image    *Image    `toml:"image"`
	Build    *Build    `toml:"build"`
	Package  *Package  `toml:"package"`
}

// Kinds of source.
const (
	SourcePrebuilt = "prebuilt"
	SourceImage    = "image"
	SourceBuild    = "build"
	SourcePackage  = "package"
)

// Kinds returns the kinds of source the recipe declares, in the order an
// error names them.
func (s Source) Kinds() []string {
	var kinds []string

	if s.Prebuilt != nil {
		kinds = append(kinds, SourcePrebuilt)
	}

	if s.Image != nil {
		kinds = append(kinds, SourceImage)
	}

	if s.Build != nil {
		kinds = append(kinds, SourceBuild)
	}

	if s.Package != nil {
		kinds = append(kinds, SourcePackage)
	}

	return kinds
}

// Sources returns every kind of source brrito knows, whichever of them a
// recipe has.
func Sources() []string {
	return []string{SourcePrebuilt, SourceImage, SourceBuild, SourcePackage}
}

// Formats a prebuilt download comes in.
const (
	// FormatTarGz is a gzipped tar archive. It is the default.
	FormatTarGz = "tar.gz"
	// FormatTarXz is a tar archive compressed with xz.
	FormatTarXz = "tar.xz"
	// FormatBinary is a download that is the program itself, such as a
	// static build.
	FormatBinary = "binary"
)

// prebuiltFormats are the formats of a download, in the order a message
// names them.
var prebuiltFormats = []string{FormatTarGz, FormatTarXz, FormatBinary}

// extraFormats are the formats of an extra download, which is always a
// directory of files.
var extraFormats = []string{FormatTarGz, FormatTarXz}

// Prebuilt is a ready-made download per architecture, pinned in the lock file.
type Prebuilt struct {
	// Format is how every download in the lock holds the app. Parse fills in
	// FormatTarGz when the recipe names none.
	Format string `toml:"format"`
	// Bins are the executables inside the download, as paths relative to its
	// root. They are what {{bin}} holds. A download that a route with php
	// serves can have none, when a program of the release runs it.
	Bins []string `toml:"bins"`
	// Extra names more downloads the app runs with, which upstream publishes
	// apart from it, such as the build of ffmpeg Jellyfin calls. The lock
	// pins one of each beside every download of the app, and the instance
	// finds it unpacked in {{extra.<name>}}.
	Extra map[string]*PrebuiltExtra `toml:"extra"`
}

// PrebuiltExtra is one extra download of a prebuilt app.
type PrebuiltExtra struct {
	// Format is how every download of the extra in the lock is packed.
	// Parse fills in FormatTarGz when the recipe names none.
	Format string `toml:"format"`
}

// ExtraNames returns the names of the prebuilt source's extra downloads,
// sorted, and none for a recipe without a prebuilt source.
func (s Source) ExtraNames() []string {
	if s.Prebuilt == nil {
		return nil
	}

	return slices.Sorted(maps.Keys(s.Prebuilt.Extra))
}

// Package is the app as an apt package from the distro's own repos, such as
// nginx. It takes the version the release ships, so the recipe has no
// versions.lock.
//
// A package is installed once on a machine and sets itself up: it brings its
// own unit, its own user and its own config. So the app has one instance, no
// owner, and none of what a recipe gives an owner's app: inputs, variants,
// secrets, dirs, files and hooks.
type Package struct {
	// Name is the package that is the app. What it needs beside it comes as
	// its dependencies, and anything more goes in [apt].
	Name string `toml:"name"`
}

// ImageOwner is how the uid and gid of an instance's owner reach the app in
// a container.
type ImageOwner string

const (
	// ImageOwnerUser starts the container as the owner, for an image whose
	// app runs as any user.
	ImageOwnerUser ImageOwner = "user"
	// ImageOwnerPUID starts the container as its image has it and sets PUID
	// and PGID, for an image whose init switches to that user itself.
	ImageOwnerPUID ImageOwner = "puid"
)

// imageOwners are the ways an owner can reach an image's app.
var imageOwners = []ImageOwner{ImageOwnerUser, ImageOwnerPUID}

// The variables brrito sets for an image that takes its user from them.
const (
	EnvPUID = "PUID"
	EnvPGID = "PGID"
)

// Image is the app as an OCI image, pinned by digest in the lock file. An
// instance from one runs in a container, where every other source runs under
// a unit on the machine itself.
//
// The image brings the program and what it needs beside it, so the recipe's
// service and apt packages are not the container's. What is about the app
// and its files stays shared: inputs, secrets, dirs, files, data, health,
// the route and hooks.
type Image struct {
	// Image is the repository, such as ghcr.io/autobrr/autobrr, with no tag
	// and no digest. Every image the lock pins is of it, so a lock cannot
	// move the app to another publisher without the recipe saying so.
	Image string `toml:"image"`
	// Config is where the image keeps the app's config, such as /config. The
	// instance's config directory is mounted there. A path of a dir, a file
	// or a hook stays the one on the machine, where brrito works.
	//
	// {{config_dir}} mounts the directory at the path it has on the machine,
	// for an app that is told where its config is and that keeps paths of
	// its own in it, as a torrent client does for what it downloads. Such a
	// path then means the same to the app from either source, and to the
	// other apps on the machine. The container's arguments and environment
	// can name the directory then.
	Config string `toml:"config"`
	// Owner is how the owner's uid and gid reach the app.
	Owner ImageOwner `toml:"owner"`
	// Entrypoint is the program the container starts in place of the
	// image's own entrypoint, such as /bin/sh, for an image whose
	// entrypoint is the app and that the recipe has to start through a
	// script of its own. It is a path in the image, with no arguments.
	Entrypoint string `toml:"entrypoint"`
	// Exec holds the arguments that follow the image, in place of the
	// image's own command, and that the entrypoint starts with. An image
	// that starts the app the way the recipe needs leaves it out. Each one reaches the program as it is written
	// here: brrito does the quoting that a unit file needs, where the
	// service's exec is in systemd's own syntax.
	Exec []string `toml:"exec"`
	// Env is the environment the container starts with. It takes nothing
	// over from the service's, so all of it is in one place. A value is
	// taken as it is written, as an argument is.
	Env map[string]string `toml:"env"`
}

// User is the system user an app runs as when it belongs to nobody on the
// machine, such as a proxy brrito downloads. brrito makes the user, with no
// password and no shell to log in with, and its home, which is the user's
// alone.
//
// Such an app is installed once on a machine, as one from a package is, and
// has no owner. It keeps its version in versions.lock like any download. It
// has none of what a recipe places in an owner's home: dirs, files, data and
// hooks. What it writes goes to its home, which stays after a remove and
// goes with a purge.
type User struct {
	// Name is the user, and the group, the app runs as.
	Name string `toml:"name"`
	// Home is the user's home directory, a directory of its own in
	// /var/lib. The app finds it as $HOME.
	Home string `toml:"home"`
}

// Dir is a directory brrito makes for an instance, owned by the instance's
// owner.
type Dir struct {
	// Path starts with {{config_dir}}, the instance's config directory, or
	// is that directory itself.
	Path string `toml:"path"`
	// Perm is the directory's permission, 0755 unless set.
	Perm Perm `toml:"perm"`
}

// Data names what an app keeps that a newer version may change so that the
// version before cannot read it, such as a database it migrates at its first
// start. brrito copies these before it changes the version of an instance, and
// puts them back when the change fails.
type Data struct {
	// Files are files of the app's own making, which brrito does not write. One
	// that is not there is fine: a database's journal comes and goes.
	Files []string `toml:"files"`
}

type FileMode string

const (
	// FileModeSeed writes the file once and then leaves it to the app.
	FileModeSeed FileMode = "seed"
	// FileModeManaged keeps the engine as owner: drift is reported and repaired.
	FileModeManaged FileMode = "managed"
)

// fileModes are the modes a file can have, in the order a message names
// them.
var fileModes = []FileMode{FileModeSeed, FileModeManaged}

func (m FileMode) String() string {
	return string(m)
}

// File is a file brrito writes for an instance from a template of the
// recipe, owned by the instance's owner.
type File struct {
	// Path is below {{config_dir}}, the instance's config directory.
	Path string `toml:"path"`
	// Template is the path of the file's template inside the recipe.
	Template string `toml:"template"`
	// Format is the syntax the app reads the file in, which decides how a
	// value is escaped. Parse takes it from a .toml, .xml or .json path when the
	// recipe names none.
	Format FileFormat `toml:"format"`
	// Mode says who keeps the file: seed writes it once and leaves it to
	// the app, and managed has brrito report and repair what drifts.
	Mode FileMode `toml:"mode"`
	// Perm is the file's permission, 0644 unless set. A file that holds a
	// secret needs one that keeps all but its owner out, such as 0600.
	Perm Perm `toml:"perm"`
}

// Service is how the app runs under systemd, from any source but an image,
// which runs in a container.
type Service struct {
	// Exec is the command line that starts the app in the foreground. brrito
	// writes a unit around it.
	Exec string `toml:"exec"`
	// Unit names the unit an app from a package ships, such as
	// nginx.service, in place of Exec. brrito starts it and has it start at
	// boot, and never writes its file.
	Unit string `toml:"unit"`
	// Env is the environment the app starts with. An input goes here or into
	// Exec when a change to it has to reach an app that is already installed:
	// the engine rewrites the service on every apply, and a seeded file never.
	// A variable made of the route's base URL is left out of the service
	// while that is empty, so the app keeps what its own config says.
	Env map[string]string `toml:"env"`
	// Reload is the command line that has the running app read its config
	// again, for an app that can without a restart. It runs as the app's
	// user, and fails when the app refuses the config.
	Reload string `toml:"reload"`
	// Notify says the app tells systemd when it is ready, as sd_notify has
	// it. A start then fails when the app gives up before that, on a config
	// it cannot load for one, which an app with no health check has no
	// other way to say.
	Notify bool `toml:"notify"`
	// Capabilities are the Linux capabilities the app starts with, for an
	// app with a user of its own. An owner's app has none.
	Capabilities []string `toml:"capabilities"`
}

// CapabilityProxy is what a proxy provides: it serves the routes of the apps
// on the machine.
const CapabilityProxy = "proxy"

// CapabilityContainerRuntime is what runs an app that comes as an image.
const CapabilityContainerRuntime = "container-runtime"

// SetBasicAuth is the setting every app with a route takes beside its
// inputs, as --set basic_auth=false: whether its route sits behind the login
// of the proxy. It is on unless set to false. An app whose route says it
// asks for a login of its own has no such setting.
const SetBasicAuth = "basic_auth"

// SetDataRoot is the setting every instance that runs in a container takes
// beside its inputs, as --set data_root=/srv/media: the directory with the
// owner's downloads and library, which the container sees at the same path.
// It is the owner's home unless set.
const SetDataRoot = "data_root"

// SetBuilder is the setting every instance from a build takes beside its
// inputs, as --set builder=host: which builder compiles the app. It is the
// first of the recipe's builders the machine can run unless set, and an
// instance keeps the one it was built on.
const SetBuilder = "builder"

// SetPatches is the setting every instance from a build takes beside its
// inputs, as --set patches=/root/racing: the directory with the user's
// patches of the build. It is a directory named after the instance unless
// set, so two instances share their patches by naming the same one.
const SetPatches = "patches"

// baseURLExpression is the base URL as a template names it.
const baseURLExpression = "{{" + VarBaseURL + "}}"

// rxpBaseURLPrefix matches the base URL at the start of a text, with the
// spaces a template may put inside the braces.
var rxpBaseURLPrefix = regexp.MustCompile(`^\{\{\s*` + VarBaseURL + `\s*\}\}`)

// Route is how a proxy reaches the app: the port it listens on, on loopback.
// The proxy serves the instance under /<instance>/, and the app is told so
// through {{base_url}}.
type Route struct {
	// Port is the app's port, as one port input. A route with php has
	// none: its PHP-FPM listens on {{php_socket}}.
	Port string `toml:"port"`
	// Strip has the proxy take the base URL off the path before the app
	// gets the request. It is for an app that writes its links under its
	// base URL and still answers at the root, as autobrr and qBittorrent
	// do. An app that answers under its base URL leaves it out.
	Strip bool `toml:"strip"`
	// SkipAuth lists the paths under the route that the proxy's login is
	// not in front of, such as /api. It is for what the app guards with a
	// key of its own, which a client that is no browser sends: such a
	// client has the key and not the login. Everything under a path goes
	// with it.
	//
	// The proxy takes a Basic login out of a request to such a path, since
	// a browser sends the proxy's own there too. So this is not for an API
	// that takes a Basic login of the app's.
	SkipAuth []string `toml:"skip_auth"`
	// RequireAuth says the app has no login of its own, so the proxy's is
	// all that stands between it and whoever reaches the proxy. An
	// instance of it cannot set basic_auth=false, and the route has no
	// path that skips the login.
	RequireAuth bool `toml:"require_auth"`
	// OwnLogin says the app asks for an HTTP Basic login of its own on
	// every path, as Transmission does. A browser sends one such login to
	// a site, so the proxy's cannot be in front of the app's: the route
	// has none of the proxy's, the instance no basic_auth setting, and
	// the proxy hands the login it gets on to the app.
	OwnLogin bool `toml:"own_login"`
	// PHP makes the route one that serves a directory of the app's, in
	// place of one that hands every request to the app.
	PHP *RoutePHP `toml:"php"`
}

// RoutePHP has the proxy serve a PHP app itself: the files of a directory
// as they are, and each .php file among them through the app's PHP-FPM,
// which listens for FastCGI on the route's port.
//
// The proxy is strict about what PHP runs, whatever PHP-FPM is set to. A
// request runs a script when its path names a file in the directory that
// ends in .php, and then that file. Nothing after the name is handed on as
// path info, so /upload.jpg/x.php runs nothing, and a path that names no
// file is a 404 and never the app's index.php. A path with a part that
// starts with a dot, such as /.git/config, is a 404 too.
//
// A directory answers with its index.php, or its index.html. The app finds
// its base URL in SCRIPT_NAME and REQUEST_URI, which keep it. The proxy's
// login never reaches the app: not the Authorization header, and no
// REMOTE_USER.
//
// The app runs PHP-FPM itself, as its service, and has it listen on
// {{php_socket}} and let {{proxy_user}} open it. The route has no port.
type RoutePHP struct {
	// Root is the directory the proxy serves: {{files}}, the download as it
	// was unpacked, and a plain path below it, such as {{files}}/www.
	Root string `toml:"root"`
	// Deny lists the paths under the route that the proxy answers with a
	// 404, with or without a login, such as /conf. It is for what sits in
	// the directory and is not for a browser: the app's own config, and a
	// directory the app lets a user upload to, where a .php file would
	// otherwise run. Everything under a path goes with it.
	Deny []string `toml:"deny"`
}

// ProxyType is a kind of proxy brrito can write the config of.
type ProxyType string

const (
	// ProxyNginx is nginx as Debian and Ubuntu package it.
	ProxyNginx ProxyType = "nginx"
	// ProxyCaddy is Caddy as its project releases it, which gets its own
	// certificates.
	ProxyCaddy ProxyType = "caddy"
)

// proxyTypes are the kinds of proxy brrito drives, in the order a message
// names them.
var proxyTypes = []ProxyType{ProxyNginx, ProxyCaddy}

// The names a proxy's recipe gives the login in front of the routes.
const (
	ProxyUserInput      = "user"
	ProxyPasswordSecret = "password"
)

// The names a proxy's recipe gives what it serves https with. A proxy whose
// recipe has no domain input serves http alone.
const (
	// ProxyDomainInput is the name the machine is reached by. With one, the
	// proxy gets a certificate for it.
	ProxyDomainInput = "domain"
	// ProxyEmailInput is the address the certificate authority may write to.
	ProxyEmailInput = "email"
	// ProxyServerInput is the ACME directory URL of the authority.
	ProxyServerInput = "acme_server"
	// ProxyRedirectInput says whether port 80 sends its requests on to
	// https, as true or false.
	ProxyRedirectInput = "https_redirect"
)

// Proxy makes an app the proxy of the machine.
type Proxy struct {
	Type ProxyType `toml:"type"`
}

// Health is how the engine knows the app is up after it started the service:
// an HTTP endpoint on a port, or a Unix socket.
type Health struct {
	// HTTP is the path of an endpoint that answers 2xx once the app is ready.
	HTTP string `toml:"http"`
	// Port is the port the endpoint is on, usually an input.
	Port string `toml:"port"`
	// Socket is the path of a Unix socket the app listens on once it is
	// ready, for an app with no HTTP port, such as rTorrent. It is below
	// the config directory, and takes the place of HTTP and Port. The
	// engine connects and asks nothing, as it knows no protocol but HTTP.
	// For a route with php it can be {{php_socket}} instead, which is
	// where PHP-FPM listens and the one path outside the config directory.
	Socket string `toml:"socket"`
	// Timeout is how long the app gets to answer after its unit started. An
	// app that migrates its database before it listens needs more than the
	// engine's default on a large one.
	Timeout Duration `toml:"timeout"`
	// Login says the app has every path behind an HTTP login of its own, as
	// Transmission has. A check has no login to give, so such an app answers
	// it with 401 once it is ready, and that is the one answer that counts:
	// a 2xx is an app whose login is off.
	Login bool `toml:"login"`
}

// Hooks are scripts the engine runs against the app, for what the app takes
// through its API and not from a file, such as the first user of a web UI.
// A hook never creates files, units or users.
type Hooks struct {
	// PostInstall runs once per instance, once the app first answered its
	// health check.
	PostInstall *Hook `toml:"post_install"`
}

// Hook is one script, which the engine runs with bash as the instance's
// owner.
type Hook struct {
	// Script is the path of the script in the recipe.
	Script string `toml:"script"`
	// Env is all the script gets of an environment, besides the HOME, LC_ALL
	// and PATH the engine sets. A value can hold a secret: a process's
	// environment is for its user and root alone, where its command line is
	// for anyone.
	Env map[string]string `toml:"env"`
	// Packages are the apt packages the script calls, such as curl. The
	// script runs on the machine whatever the app runs from, so these are
	// installed for an instance in a container too, which gets none of what
	// apt lists for the program.
	Packages []string `toml:"packages"`
}

// Packages lists the apt packages the recipe's hooks call, each once.
func (h *Hooks) Packages() []string {
	var names []string

	hooks := h.Each()

	for _, name := range slices.Sorted(maps.Keys(hooks)) {
		for _, pkg := range hooks[name].Packages {
			if !slices.Contains(names, pkg) {
				names = append(names, pkg)
			}
		}
	}

	return names
}

// Each returns the recipe's hooks by name.
func (h *Hooks) Each() map[string]*Hook {
	hooks := make(map[string]*Hook, 1)

	if h != nil && h.PostInstall != nil {
		hooks[HookPostInstall] = h.PostInstall
	}

	return hooks
}

// HookPostInstall is the name of the hook that runs after the first install.
const HookPostInstall = "post_install"

// Duration is a span of time, written in a recipe as a string such as "5m".
//
// It is a struct and not a time.Duration for the reason Perm is one: into a
// number the decoder would store timeout = 300 as 300 nanoseconds.
type Duration struct {
	d    time.Duration
	text string
}

func (d *Duration) UnmarshalText(text []byte) error {
	value, err := time.ParseDuration(string(text))
	if err != nil {
		return errors.New("invalid duration '%s': must be a number and a unit in quotes, such as \"5m\"", text)
	}

	*d = Duration{d: value, text: string(text)}

	return nil
}

// Or returns the duration, or fallback when the recipe set none.
func (d Duration) Or(fallback time.Duration) time.Duration {
	if !d.set() {
		return fallback
	}

	return d.d
}

// set reports whether the recipe gave a duration. A recipe cannot write an
// empty one, which ParseDuration refuses.
func (d Duration) set() bool {
	return d.text != ""
}

// Perm is a file permission, written in a recipe as an octal string such as
// "0640".
//
// It is a struct and not a number, so that the decoder hands it every value
// as text. Into a number the decoder stores a TOML integer as it is, and
// perm = 640 would then mean mode 1200 without a word.
type Perm struct {
	mode fs.FileMode
	set  bool
}

func (p *Perm) UnmarshalText(text []byte) error {
	if !rxpPerm.Match(text) {
		return errors.New("invalid permission '%s': must be four octal digits in quotes, such as \"0640\"", text)
	}

	// The pattern leaves nothing that ParseUint refuses.
	mode, _ := strconv.ParseUint(string(text), 8, 32)

	*p = Perm{mode: fs.FileMode(mode), set: true}

	return nil
}

// Or returns the permission, or fallback when the recipe set none.
func (p Perm) Or(fallback fs.FileMode) fs.FileMode {
	if !p.set {
		return fallback
	}

	return p.mode
}

// Machine reports whether the app is installed once for the whole machine and
// belongs to no user: an app that comes as a package, and one that runs as a
// user of its own.
func (r *Recipe) Machine() bool {
	return r.Packaged() || r.User != nil
}

// Packaged reports whether the app comes as an apt package, which picks its
// version and brings its unit.
func (r *Recipe) Packaged() bool {
	return r.Source.Package != nil
}

// envTable names where the recipe sets the environment its app starts with,
// for a message that sends an author there.
func (r *Recipe) envTable() string {
	if r.Service == nil {
		return "source.image env"
	}

	return "the service's env"
}

// runs reports whether every source of the recipe has something that runs
// the app: the service of a program on the machine, or the container of an
// image.
func (r *Recipe) runs() bool {
	return r.Service != nil || r.imageOnly()
}

// imageOnly reports whether an image is the recipe's one source.
func (r *Recipe) imageOnly() bool {
	return r.Source.Image != nil && len(r.Source.Kinds()) == 1
}

// AtItsPath reports whether the container sees the instance's config
// directory at the path it has on the machine.
func (i *Image) AtItsPath() bool {
	return i.Config == configDirPath
}

// Mount returns where the container sees a config directory.
func (i *Image) Mount(configDir string) string {
	if i.AtItsPath() {
		return configDir
	}

	return i.Config
}

// Variables returns every variable the recipe may use: the engine's own, one
// per input, one per variant, one per secret and one per value it sets for
// each release. An app with no owner has
// the instance's name, and what comes from a download when it is one: the
// others all come from an owner. An app that is only an image has no
// download, and so no directory of one.
func (r *Recipe) Variables() []string {
	names := slices.Clone(engineVariables)

	switch {
	case r.Packaged():
		names = []string{VarInstance}
	case r.User != nil:
		names = []string{VarInstance, VarBin, VarFiles, VarVersion}
	case r.imageOnly():
		names = slices.DeleteFunc(names, func(name string) bool { return name == VarBin || name == VarFiles })
	}

	// The extras come with the download, so a recipe has them where it has
	// {{files}}.
	if slices.Contains(names, VarFiles) {
		names = append(names, r.extraVariables()...)
	}

	if r.Route != nil {
		names = append(names, VarBaseURL, VarRoutePath)

		if r.Route.PHP != nil {
			names = append(names, VarPHPSocket, VarProxyUser)
		}
	}

	for _, name := range slices.Sorted(maps.Keys(r.Inputs)) {
		names = append(names, VarInput(name))

		if r.Inputs[name].Type == InputTypeInstance {
			names = append(names, VarConfigDirOf(name))
		}
	}

	for _, name := range slices.Sorted(maps.Keys(r.Variants)) {
		names = append(names, VarVariant(name))
	}

	for _, name := range slices.Sorted(maps.Keys(r.Secrets)) {
		names = append(names, VarSecret(name))
	}

	for _, name := range r.releaseNames() {
		names = append(names, VarRelease(name))
	}

	return names
}

func (r *Recipe) validate() error {
	if !rxpRecipeName.MatchString(r.Name) {
		return errors.New("invalid name '%s': must be lowercase letters, digits and hyphens", r.Name)
	}

	if strings.TrimSpace(r.Description) == "" || strings.ContainsAny(r.Description, "\r\n") {
		return errors.New("description must be one line and not empty")
	}

	checks := []func() error{
		r.validateHomepage,
		r.validateCapabilities,
		r.validateUnsupported,
		r.validateRelease,
		r.validateInputs,
		r.validateVariants,
		r.validateSecrets,
		r.validateApt,
		r.validateSource,
		r.validateUser,
		r.validateDirs,
		r.validateFiles,
		r.validateData,
		r.validateLayout,
		r.validateService,
		r.validateHealth,
		r.validateRoute,
		r.validateRoutePHP,
		r.validateProxy,
		r.validateHooks,
	}
	for _, check := range checks {
		if err := check(); err != nil {
			return err
		}
	}

	return nil
}

// validateUnsupported checks the releases the recipe says it does not
// install on. The reason is the end of a message, after a colon.
func (r *Recipe) validateUnsupported() error {
	for _, release := range slices.Sorted(maps.Keys(r.Unsupported)) {
		if !slices.Contains(Releases, release) {
			return errors.New("unsupported names '%s', which is not a release brrito supports: %s", release, strings.Join(Releases, ", "))
		}

		if err := checkReason(r.Unsupported[release]); err != nil {
			return errors.Wrap(err, "unsupported %s", release)
		}
	}

	if len(r.Unsupported) == len(Releases) {
		return errors.New("unsupported names every release brrito supports, which leaves the recipe nowhere to install")
	}

	return nil
}

// maxReason keeps a reason to what fits the one line of an error.
const maxReason = 200

// checkReason holds a reason to text a terminal shows as it is written: the
// refusal prints it to whoever asked for the install.
func checkReason(reason string) error {
	switch {
	case reason == "":
		return errors.New("the reason is empty")
	case strings.TrimSpace(reason) != reason:
		return errors.New("the reason has a space around it")
	case utf8.RuneCountInString(reason) > maxReason:
		return errors.New("the reason is longer than %d characters", maxReason)
	// A line separator, a mark that turns the text around and a space with
	// no width are no control characters, and none of them prints.
	case strings.ContainsFunc(reason, func(r rune) bool { return !unicode.IsGraphic(r) }):
		return errors.New("the reason has a character that does not print, such as a line break or a tab")
	}

	return nil
}

// validateCapabilities checks what the recipe provides and requires. An app
// that needed what it provides itself would wait for itself.
func (r *Recipe) validateCapabilities() error {
	// In a fixed order, so a recipe with two mistakes fails on the same one
	// each time.
	for _, list := range []struct {
		field string
		names []string
	}{{"provides", r.Provides}, {"requires", r.Requires}} {
		for n, name := range list.names {
			if !rxpCapability.MatchString(name) {
				return errors.New("invalid %s '%s': must be a lowercase letter, then lowercase letters, digits and hyphens, at most 32 characters", list.field, name)
			}

			if slices.Contains(list.names[:n], name) {
				return errors.New("%s names '%s' twice", list.field, name)
			}
		}
	}

	for _, name := range r.Requires {
		if slices.Contains(r.Provides, name) {
			return errors.New("requires '%s', which the recipe provides itself", name)
		}
	}

	return nil
}

// RequiresFor returns the capabilities an instance of the recipe cannot run
// without when it runs from a kind of source: what the recipe requires, and
// for an image what runs a container. No kind stands for the default.
func (r *Recipe) RequiresFor(source string) []string {
	return r.RequiresWith(source, "")
}

// RequiresWith is RequiresFor for an instance whose builder is known: one
// built in a container requires what runs a container too, since an upgrade
// or a repair builds again. No builder stands for one that needs nothing.
func (r *Recipe) RequiresWith(source, builder string) []string {
	source = cmp.Or(source, r.Source.Default)

	contained := source == SourceImage || source == SourceBuild && builder == BuilderContainer
	if !contained || slices.Contains(r.Requires, CapabilityContainerRuntime) {
		return r.Requires
	}

	return append(slices.Clone(r.Requires), CapabilityContainerRuntime)
}

// RanFrom returns the kind of source an installed instance runs from, given
// what state records of it. State from before brrito ran containers records
// none, and such an instance is of the recipe's download, or of its package.
func (r *Recipe) RanFrom(recorded string) string {
	switch {
	case recorded != "":
		return recorded
	case r.Source.Prebuilt != nil:
		return SourcePrebuilt
	default:
		return r.Source.Default
	}
}

// Needs returns the capabilities an instance of the recipe comes after in an
// apply, and goes before in a remove: what it requires from its kind of
// source, and the proxy when it has a route. An app with a route runs
// without a proxy, so that one is no requirement, but a proxy that is
// installed first routes the app in the same apply.
func (r *Recipe) Needs(source string) []string {
	requires := r.RequiresFor(source)

	// Which builder a build runs on is the machine's to say, once what runs
	// a container is there or is not. So a build that can run in a
	// container comes after it.
	if build := r.Source.Build; build != nil && cmp.Or(source, r.Source.Default) == SourceBuild && slices.Contains(build.Builders, BuilderContainer) {
		requires = r.RequiresWith(source, BuilderContainer)
	}

	if r.Route == nil || slices.Contains(requires, CapabilityProxy) {
		return requires
	}

	return append(slices.Clone(requires), CapabilityProxy)
}

func (r *Recipe) validateHomepage() error {
	if r.Homepage == "" {
		return nil
	}

	u, err := url.Parse(r.Homepage)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return errors.New("homepage '%s' is not an http or https url", r.Homepage)
	}

	return nil
}

// validateInputs goes through the inputs by name, as every check of a map in
// here does: the first error is then the same one on every run.
func (r *Recipe) validateInputs() error {
	for _, name := range slices.Sorted(maps.Keys(r.Inputs)) {
		if !rxpInputName.MatchString(name) {
			return errors.New("invalid input name '%s': must be lowercase letters, digits and underscores", name)
		}

		if err := r.Inputs[name].validate(); err != nil {
			return errors.Wrap(err, "input %s", name)
		}

		if err := r.validateInstanceInput(r.Inputs[name]); err != nil {
			return errors.Wrap(err, "input %s", name)
		}
	}

	return nil
}

// validateInstanceInput checks what an input says of the instance it
// names. The recipe requires what that instance provides, so that an
// install is refused without one, an apply takes it first, and it stays
// while this app does.
func (r *Recipe) validateInstanceInput(input Input) error {
	if input.Type != InputTypeInstance {
		if input.Provides != "" {
			return errors.New("provides is for an input of type instance")
		}

		return nil
	}

	if input.Provides == "" {
		return errors.New("an input of type instance needs provides, the capability of the instance it names")
	}

	if !slices.Contains(r.Requires, input.Provides) {
		return errors.New("provides '%s', which the recipe's requires does not name", input.Provides)
	}

	// The instance is the owner's, and a container sees its config
	// directory nowhere.
	if r.Machine() || r.Source.Image != nil {
		return errors.New("an input of type instance is for an app of an owner that runs on the machine itself")
	}

	return nil
}

func (i Input) validate() error {
	value, ok := i.DefaultString()
	if i.Default != nil && !ok {
		return errors.New("default must be a string or a whole number")
	}

	// brrito init shows the description as the question's help.
	if i.Ask && (strings.TrimSpace(i.Description) == "" || strings.ContainsAny(i.Description, "\r\n")) {
		return errors.New("ask needs a description of one line, which brrito init shows with the question")
	}

	if !slices.Contains(inputTypes, i.Type) {
		return errors.New("unknown type '%s': must be %s", i.Type, orList(inputTypes))
	}

	switch i.Type {
	case InputTypeString:
		if _, isString := i.Default.(string); i.Default != nil && !isString {
			return errors.New("default of a string input must be a string")
		}

		if err := CheckValue(value); err != nil {
			return errors.Wrap(err, "invalid default")
		}
	case InputTypePort:
		if !ok {
			return nil
		}

		if !isPort(value, lowestPort) {
			return errors.New("default '%s' is not a port between %d and %d", value, lowestPort, highestPort)
		}
	case InputTypeInstance:
		return i.validateInstanceDefault()
	}

	return nil
}

// validateInstanceDefault checks the instance an instance input names when
// the install names none.
func (i Input) validateInstanceDefault() error {
	if i.Default == nil {
		return nil
	}

	name, isString := i.Default.(string)
	if !isString {
		return errors.New("default of an instance input must be a string")
	}

	if !IsInstanceName(name) {
		return errors.New("default '%s' is no name of an instance: lowercase letters, digits and hyphens", name)
	}

	return nil
}

func (r *Recipe) validateVariants() error {
	for _, name := range slices.Sorted(maps.Keys(r.Variants)) {
		if !rxpInputName.MatchString(name) {
			return errors.New("invalid variant name '%s': must be lowercase letters, digits and underscores", name)
		}

		// --set names an input or a variant, so one name cannot be both.
		if _, ok := r.Inputs[name]; ok {
			return errors.New("variant '%s' has the name of an input", name)
		}

		if err := r.Variants[name].validate(); err != nil {
			return errors.Wrap(err, "variant %s", name)
		}
	}

	return nil
}

func (v Variant) validate() error {
	if strings.ContainsAny(v.Description, "\r\n") {
		return errors.New("description must be one line")
	}

	if len(v.Values) == 0 {
		return errors.New("lists no values")
	}

	for i, value := range v.Values {
		if !rxpVariantValue.MatchString(value) {
			return errors.New("invalid value '%s': must be letters, digits and any of . _ + -", value)
		}

		if slices.Contains(v.Values[:i], value) {
			return errors.New("value '%s' is listed twice", value)
		}
	}

	if !slices.Contains(v.Values, v.Default) {
		return errors.New("default '%s' is not one of the values: %s", v.Default, strings.Join(v.Values, ", "))
	}

	return nil
}

func (r *Recipe) validateSecrets() error {
	for _, name := range slices.Sorted(maps.Keys(r.Secrets)) {
		if !rxpInputName.MatchString(name) {
			return errors.New("invalid secret name '%s': must be lowercase letters, digits and underscores", name)
		}

		s := r.Secrets[name]

		if strings.ContainsAny(s.Description, "\r\n") {
			return errors.New("secret %s: description must be one line", name)
		}

		if err := s.Form.Validate(); err != nil {
			return errors.Wrap(err, "secret %s", name)
		}

		if s.Length == nil {
			continue
		}

		// Fewer characters than the default would hold fewer random bits
		// than every other secret brrito makes. The bcrypt bound comes first,
		// as the one a bcrypt secret past both has to meet.
		switch {
		case *s.Length < secret.DefaultLength:
			return errors.New("secret %s: length %d must be from %d to %d", name, *s.Length, secret.DefaultLength, secret.MaxLength)
		case s.Form == secret.FormBcrypt && *s.Length > secret.MaxBcryptLength:
			return errors.New("secret %s: length %d is more than the %d characters a bcrypt hash takes", name, *s.Length, secret.MaxBcryptLength)
		case *s.Length > secret.MaxLength:
			return errors.New("secret %s: length %d must be from %d to %d", name, *s.Length, secret.DefaultLength, secret.MaxLength)
		}
	}

	return nil
}

func (r *Recipe) validateSource() error {
	kinds := r.Source.Kinds()
	if len(kinds) == 0 {
		return errors.New("source has no kind: declare [source.prebuilt], [source.image], [source.build] or [source.package]")
	}

	// A package sets the app up for the whole machine, under its own unit
	// and its own user. No other source of the same recipe could stand in
	// for that.
	if r.Source.Package != nil && len(kinds) > 1 {
		return errors.New("source declares %s and package, and an app from a package has that one source", strings.Join(kinds[:len(kinds)-1], " and "))
	}

	if !slices.Contains(kinds, r.Source.Default) {
		return errors.New("source default '%s' is not a kind this recipe declares", r.Source.Default)
	}

	if r.Source.Prebuilt != nil {
		if err := r.validatePrebuilt(); err != nil {
			return err
		}
	}

	if r.Source.Image != nil {
		if err := r.validateImage(); err != nil {
			return err
		}
	}

	if r.Source.Build != nil {
		if err := r.validateBuild(); err != nil {
			return err
		}
	}

	if r.Source.Package != nil {
		return r.validatePackage()
	}

	return nil
}

func (r *Recipe) validatePrebuilt() error {
	// A download a proxy serves as a directory, such as a tree of PHP
	// files, need not hold a program: the release's PHP-FPM runs it.
	if len(r.Source.Prebuilt.Bins) == 0 && (r.Route == nil || r.Route.PHP == nil) {
		return errors.New("source.prebuilt lists no bins")
	}

	if !slices.Contains(prebuiltFormats, r.Source.Prebuilt.Format) {
		return errors.New("source.prebuilt format '%s' is not %s", r.Source.Prebuilt.Format, orList(prebuiltFormats))
	}

	// The download becomes the one bin, under the bin's name.
	if bins := r.Source.Prebuilt.Bins; r.Source.Prebuilt.Format == FormatBinary && (len(bins) != 1 || strings.Contains(bins[0], "/")) {
		return errors.New("source.prebuilt format binary takes one bin, the file name the download gets")
	}

	if err := r.validateExtras(); err != nil {
		return err
	}

	return checkBins("source.prebuilt", "the download", r.Source.Prebuilt.Bins)
}

// validateExtras checks the extra downloads of the prebuilt source.
func (r *Recipe) validateExtras() error {
	for _, name := range r.Source.ExtraNames() {
		extra := r.Source.Prebuilt.Extra[name]

		if !rxpExtraName.MatchString(name) {
			return errors.New("source.prebuilt extra '%s' must be named with a lowercase letter, then lowercase letters, digits and underscores, at most 32 characters", name)
		}

		if extra == nil || !slices.Contains(extraFormats, extra.Format) {
			return errors.New("source.prebuilt extra %s format '%s' is not %s", name, extra.formatOr(), orList(extraFormats))
		}
	}

	// A build or a custom download of the app would come without them, and
	// the service that names one would start without it.
	if len(r.Source.ExtraNames()) > 0 && r.Source.Build != nil {
		return errors.New("source.prebuilt has an extra download, and a build of the recipe would have none: a recipe with [source.build] has no extras")
	}

	return nil
}

// formatOr returns the extra's format, or nothing for a table that is not
// there.
func (e *PrebuiltExtra) formatOr() string {
	if e == nil {
		return ""
	}

	return e.Format
}

// rxpExtraName is the name of an extra download, which is a directory in
// the store and a variable of the recipe's.
var rxpExtraName = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`)

// checkBins holds the bins of a source to plain paths relative to the root
// they are found in, each with a file name of its own.
func checkBins(table, root string, bins []string) error {
	names := make(map[string]string, len(bins))

	for _, bin := range bins {
		if !isPlainPath(bin) {
			return errors.New("%s bin '%s' must be a plain path relative to %s", table, bin, root)
		}

		// Every bin is linked into {{bin}} under its file name.
		name := path.Base(bin)
		if other, ok := names[name]; ok {
			return errors.New("%s bins '%s' and '%s' have the same file name", table, other, bin)
		}

		names[name] = bin
	}

	return nil
}

// isPlainPath reports whether p is a relative path written the one way
// path.Clean writes it, which reaches nothing above where it starts.
// path.Clean turns an empty path into a dot, so the dot is the one name the
// comparison does not catch.
func isPlainPath(p string) bool {
	return p != "." && !path.IsAbs(p) && path.Clean(p) == p && !strings.HasPrefix(p, "..")
}

// hostVariables are the engine's variables that hold a path on the machine
// which a container of the recipe's image does not have, so that what the
// container reads may not use one. It has the config directory at the
// path the image names, unless the recipe mounts it at its own.
func (r *Recipe) hostVariables() []string {
	if r.Source.Image.AtItsPath() {
		return append([]string{VarBin, VarFiles, VarHome}, r.extraVariables()...)
	}

	return append([]string{VarBin, VarFiles, VarConfigDir, VarHome}, r.extraVariables()...)
}

// extraVariables returns the variables of the prebuilt source's extra
// downloads.
func (r *Recipe) extraVariables() []string {
	names := r.Source.ExtraNames()
	for n, name := range names {
		names[n] = VarExtra(name)
	}

	return names
}

// validateImage checks the image an app can run from, and what the container
// starts with.
func (r *Recipe) validateImage() error {
	image := r.Source.Image

	if r.User != nil {
		return errors.New("source.image does not go with user: an app with no owner runs on the machine itself")
	}

	if err := validateRepository(image.Image); err != nil {
		return err
	}

	if !image.AtItsPath() {
		if err := validateMountPath(image.Config); err != nil {
			return err
		}
	}

	// Where the owner's data is mounted is set as an input is, with a name
	// every instance in a container shares.
	if _, ok := r.Inputs[SetDataRoot]; ok {
		return errors.New("input '%s' has the name of the setting every app from an image takes", SetDataRoot)
	}

	if _, ok := r.Variants[SetDataRoot]; ok {
		return errors.New("variant '%s' has the name of the setting every app from an image takes", SetDataRoot)
	}

	if !slices.Contains(imageOwners, image.Owner) {
		return errors.New("source.image owner '%s' must be %s, for an image that runs as any user, or %s, for one that takes %s and %s", image.Owner, ImageOwnerUser, ImageOwnerPUID, EnvPUID, EnvPGID)
	}

	// Quadlet has an Entrypoint key from Podman 5 on, and Ubuntu 24.04
	// ships 4.9, so the engine hands it to Podman as an argument, bare.
	if image.Entrypoint != "" && (!rxpMountPath.MatchString(image.Entrypoint) || path.Clean(image.Entrypoint) != image.Entrypoint) {
		return errors.New("source.image entrypoint '%s' must be the absolute path of a program in the image, such as /bin/sh, with no arguments", image.Entrypoint)
	}

	// The entrypoint takes the place of the image's whole command, which
	// the exec then is.
	if image.Entrypoint != "" && len(image.Exec) == 0 {
		return errors.New("source.image entrypoint '%s' has no exec to start: an entrypoint takes the place of the image's command, which exec then gives", image.Entrypoint)
	}

	for n, arg := range image.Exec {
		if err := r.validateImageArg(arg); err != nil {
			return errors.Wrap(err, "source.image exec argument %d", n+1)
		}
	}

	return r.validateImageEnv()
}

func validateRepository(repository string) error {
	return checkRepository("source.image image", repository, "ghcr.io/autobrr/autobrr, with no tag and no digest")
}

// checkRepository holds a repository to the distribution grammar, as a
// container runtime names it. field and example go into the message.
func checkRepository(field, repository, example string) error {
	registry, name, _ := strings.Cut(repository, "/")

	if !rxpRepository.MatchString(repository) || len(repository) > maxRepository {
		return errors.New("%s '%s' must be a registry's full name and a path in lower case, such as %s", field, repository, example)
	}

	if _, port, ok := strings.Cut(registry, ":"); ok {
		if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 {
			return errors.New("%s '%s' names port %s, which is not a port between 1 and 65535", field, repository, port)
		}
	}

	if registry == dockerHub && !strings.Contains(name, "/") {
		return errors.New("%s '%s' is %s/library/%s on Docker Hub: write it out", field, repository, dockerHub, name)
	}

	return nil
}

// CheckMount holds a directory of the machine that a container sees at its
// own path to what a volume can name and an image can spare. A colon parts
// the two ends of a volume, and a quote, a space, a dollar or a percent sign
// would each need another escape on the way through Quadlet and systemd. A
// directory every image has files of its own in would hide them.
func CheckMount(dir string) error {
	if !rxpMountPath.MatchString(dir) || path.Clean(dir) != dir || len(dir) > maxMountPath {
		return errors.New("must be an absolute path of letters, digits, dots, underscores and hyphens, with no '..' in it and no slash at its end")
	}

	if slices.Contains(systemDirs, dir) {
		return errors.New("is a directory every image has files of its own in")
	}

	for _, tree := range systemTrees {
		if dir == tree || strings.HasPrefix(dir, tree+"/") {
			return errors.New("is in %s, which the container runtime fills", tree)
		}
	}

	return nil
}

func validateMountPath(mount string) error {
	if !rxpMountPath.MatchString(mount) || path.Clean(mount) != mount || len(mount) > maxMountPath {
		return errors.New("source.image config '%s' must be the absolute path the image keeps its config at, such as /config, or %s for the path the directory has on the machine", mount, configDirPath)
	}

	if slices.Contains(systemDirs, mount) {
		return errors.New("source.image config '%s' is a directory every image has files of its own in: name the app's directory below it", mount)
	}

	for _, tree := range systemTrees {
		if mount == tree || strings.HasPrefix(mount, tree+"/") {
			return errors.New("source.image config '%s' is in %s, which the container runtime fills", mount, tree)
		}
	}

	return nil
}

// validateImageArg checks one argument of the container's command.
func (r *Recipe) validateImageArg(arg string) error {
	switch arg {
	case "":
		return errors.New("is empty")
	// Quadlet writes the arguments onto the line that starts the container,
	// where systemd takes a semicolon on its own for the end of the command
	// however it is quoted.
	case ";":
		return errors.New("is a semicolon on its own, which a unit file cannot pass")
	}

	return r.validateImageText(arg)
}

// validateImageEnv checks the environment the container starts with.
func (r *Recipe) validateImageEnv() error {
	image := r.Source.Image

	for _, name := range slices.Sorted(maps.Keys(image.Env)) {
		if !rxpEnvName.MatchString(name) {
			return errors.New("invalid source.image env name '%s': must be letters, digits and underscores", name)
		}

		if image.Owner == ImageOwnerPUID && (name == EnvPUID || name == EnvPGID) {
			return errors.New("source.image env %s is one brrito sets, from the owner of the instance", name)
		}

		if err := r.validateImageText(image.Env[name]); err != nil {
			return errors.Wrap(err, "source.image env %s", name)
		}
	}

	return nil
}

// validateImageText checks text that reaches the container: it is one line
// of plain characters, and uses the variables the recipe has, no secret, and
// no path of the machine's.
func (r *Recipe) validateImageText(text string) error {
	// A unit file has no spelling for most of them, and a NUL ends the value
	// where it stands.
	if strings.ContainsFunc(text, unicode.IsControl) {
		return errors.New("has a control character, such as a line break or a tab")
	}

	// The data root is mounted at its own path, so the container has it.
	if err := r.validateText(text, VarDataRoot); err != nil {
		return err
	}

	names, _ := Variables(text)

	return r.checkHostVariables(names)
}

// checkHostVariables refuses a path of the machine's in what a container
// reads.
func (r *Recipe) checkHostVariables(names []string) error {
	hostVariables := r.hostVariables()

	for _, name := range names {
		if slices.Contains(hostVariables, name) {
			return errors.New("variable '%s' is a path on the machine, which the container does not have", name)
		}
	}

	return nil
}

// validatePackage checks the package that is the app, and that the recipe
// declares nothing an app with no owner can have.
func (r *Recipe) validatePackage() error {
	name := r.Source.Package.Name
	if name == "" {
		return errors.New("source.package has no name")
	}

	if err := checkPackages([]string{name}); err != nil {
		return errors.Wrap(err, "source.package")
	}

	if r.Apt != nil {
		listed := slices.Concat(slices.Collect(maps.Values(r.Apt.Release))...)
		if slices.Contains(slices.Concat(r.Apt.Packages, listed), name) {
			return errors.New("apt lists '%s', which source.package installs as the app", name)
		}
	}

	declared := []struct {
		what string
		is   bool
	}{
		// A proxy has a login, which is nobody's but the machine's.
		{"inputs", len(r.Inputs) > 0 && r.Proxy == nil},
		{"variants", len(r.Variants) > 0},
		{"secrets", len(r.Secrets) > 0 && r.Proxy == nil},
		{"a dir", len(r.Dirs) > 0},
		{"a file", len(r.Files) > 0},
		{"hooks", len(r.Hooks.Each()) > 0},
	}
	for _, d := range declared {
		if d.is {
			return errors.New("source.package does not go with %s: the app has no owner, and its package sets it up", d.what)
		}
	}

	return nil
}

// validateUser checks the user of an app that has one of its own, and that
// the recipe declares nothing that goes into an owner's home.
func (r *Recipe) validateUser() error {
	if r.User == nil {
		return nil
	}

	if r.Packaged() {
		return errors.New("user does not go with source.package, whose package brings its own user")
	}

	if !rxpUserName.MatchString(r.User.Name) || r.User.Name == "root" {
		return errors.New("invalid user name '%s': must be a lowercase letter, then lowercase letters, digits and hyphens, at most 31 characters, and not root", r.User.Name)
	}

	if !rxpUserHome.MatchString(r.User.Home) || strings.Contains(r.User.Home, "..") || r.User.Home == userHomeTaken {
		return errors.New("invalid user home '%s': must be a directory of the app's own in /var/lib, such as /var/lib/%s", r.User.Home, r.User.Name)
	}

	declared := []struct {
		what string
		is   bool
	}{
		// A proxy has a login, which is nobody's but the machine's.
		{"inputs", len(r.Inputs) > 0 && r.Proxy == nil},
		{"variants", len(r.Variants) > 0},
		{"secrets", len(r.Secrets) > 0 && r.Proxy == nil},
		{"a dir", len(r.Dirs) > 0},
		{"a file", len(r.Files) > 0},
		{"data", r.Data != nil},
		{"hooks", len(r.Hooks.Each()) > 0},
	}
	for _, d := range declared {
		if d.is {
			return errors.New("user does not go with %s: the app has no owner, and keeps what it writes in its user's home", d.what)
		}
	}

	return nil
}

func (r *Recipe) validateDirs() error {
	seen := make(map[string]struct{}, len(r.Dirs))

	for _, dir := range r.Dirs {
		if err := r.validatePath(dir.Path); err != nil {
			return errors.Wrap(err, "dir '%s'", dir.Path)
		}

		if _, ok := seen[dir.Path]; ok {
			return errors.New("dir '%s' is declared twice", dir.Path)
		}

		seen[dir.Path] = struct{}{}
	}

	return nil
}

func (r *Recipe) validateFiles() error {
	seen := make(map[string]struct{}, len(r.Files))

	for _, file := range r.Files {
		if err := r.validatePath(file.Path); err != nil {
			return errors.Wrap(err, "file '%s'", file.Path)
		}

		if file.Path == configDirPath {
			return errors.New("file '%s' is the config directory itself", file.Path)
		}

		if _, ok := seen[file.Path]; ok {
			return errors.New("file '%s' is declared twice", file.Path)
		}

		seen[file.Path] = struct{}{}

		if !slices.Contains(fileModes, file.Mode) {
			return errors.New("file '%s' has mode '%s': must be %s", file.Path, file.Mode, orList(fileModes))
		}

		if err := r.validateFileTemplate(file); err != nil {
			return err
		}
	}

	return nil
}

func (r *Recipe) validateData() error {
	if r.Data == nil {
		return nil
	}

	if r.Packaged() {
		return errors.New("data is for an app brrito changes the version of, and apt changes this one's")
	}

	if len(r.Data.Files) == 0 {
		return errors.New("data names no files")
	}

	seen := make(map[string]struct{}, len(r.Data.Files))

	for _, file := range r.Data.Files {
		if err := r.validatePath(file); err != nil {
			return errors.Wrap(err, "data file '%s'", file)
		}

		if file == configDirPath {
			return errors.New("data file '%s' is the config directory itself", file)
		}

		if _, ok := seen[file]; ok {
			return errors.New("data file '%s' is named twice", file)
		}

		seen[file] = struct{}{}

		// A dir of the recipe's at the same path would make it a directory.
		if slices.ContainsFunc(r.Dirs, func(dir Dir) bool { return dir.Path == file }) {
			return errors.New("data file '%s' is a dir of the recipe", file)
		}
	}

	return nil
}

// validateFileTemplate checks what a file is written from: its template, and
// the format the template's values are escaped for.
func (r *Recipe) validateFileTemplate(file File) error {
	content, ok := r.Templates[file.Template]
	if !ok {
		return errors.New("file '%s' has no template", file.Path)
	}

	names, err := r.validateTemplate(content)
	if err != nil {
		return errors.Wrap(err, "template %s", file.Template)
	}

	// The app reads the file, and from an image it does so in a container.
	// The engine's paths are the machine's, where brrito writes the file.
	if r.Source.Image != nil {
		if err := r.checkHostVariables(names); err != nil {
			return errors.Wrap(err, "template %s", file.Template)
		}
	}

	// The file belongs to the app's user, and the group can be one that
	// others are in, such as users.
	if slices.ContainsFunc(names, isSecret) && (!file.Perm.set || file.Perm.mode&0o077 != 0) {
		return errors.New("file '%s' holds a secret, so it needs a perm that keeps all but its owner out, such as \"0600\"", file.Path)
	}

	switch {
	case file.Format == "":
		return errors.New("file '%s' needs a format, since brrito takes one only from .toml, .xml and .json: %s", file.Path, orList(fileFormats))
	case !slices.Contains(fileFormats, file.Format):
		return errors.New("file '%s' has format '%s': must be %s", file.Path, file.Format, orList(fileFormats))
	// brrito knows no escape for the file's syntax, so nothing of an
	// instance goes into it.
	case file.Format == FileFormatText && len(names) > 0:
		return errors.New("file '%s' has format text, which takes no value, and its template uses {{%s}}", file.Path, names[0])
	}

	if err := file.Format.checkPlacements(content, r.plain); err != nil {
		return errors.Wrap(err, "template %s", file.Template)
	}

	return nil
}

// plain reports whether a variable only ever holds a value that needs no
// escape: a port, a variant value, a release's value, the version, the
// instance's name or the name of another instance. Each is held to a
// pattern of letters, digits and a few marks. validateText has refused a
// variant the recipe does not declare.
func (r *Recipe) plain(name string) bool {
	if name == VarVersion || name == VarInstance || strings.HasPrefix(name, prefixVariant) || strings.HasPrefix(name, prefixRelease) {
		return true
	}

	if input, ok := strings.CutPrefix(name, prefixInput); ok {
		return r.Inputs[input].Type == InputTypePort || r.Inputs[input].Type == InputTypeInstance
	}

	return false
}

// validateLayout checks dirs and files against each other: a path is one or
// the other, and nothing sits below a file.
func (r *Recipe) validateLayout() error {
	paths := make([]string, 0, len(r.Dirs)+len(r.Files))
	for _, dir := range r.Dirs {
		paths = append(paths, dir.Path)
	}

	for _, file := range r.Files {
		if slices.Contains(paths, file.Path) {
			return errors.New("'%s' is declared as a dir and as a file", file.Path)
		}
	}

	for _, file := range r.Files {
		paths = append(paths, file.Path)
	}

	for _, file := range r.Files {
		for _, below := range paths {
			if strings.HasPrefix(below, file.Path+"/") {
				return errors.New("'%s' is below '%s', which is a file", below, file.Path)
			}
		}
	}

	return nil
}

func (r *Recipe) validateService() error {
	if r.Service == nil {
		return nil
	}

	// The service is the unit of a program on the machine. A container
	// starts what its image holds.
	if r.imageOnly() {
		return errors.New("service runs a program on the machine, and the recipe's one source is an image: give source.image exec and env")
	}

	if r.Packaged() {
		return r.validateUnit()
	}

	if r.Service.Unit != "" {
		return errors.New("service unit names the unit a package ships, and this recipe has no source.package: give exec")
	}

	if strings.TrimSpace(r.Service.Exec) == "" {
		return errors.New("service has no exec")
	}

	if strings.ContainsAny(r.Service.Exec, "\r\n") {
		return errors.New("service exec must be one line")
	}

	if err := r.validateText(r.Service.Exec); err != nil {
		return errors.Wrap(err, "service exec")
	}

	if strings.ContainsAny(r.Service.Reload, "\r\n") || (r.Service.Reload != "" && strings.TrimSpace(r.Service.Reload) == "") {
		return errors.New("service reload must be one line and not blank")
	}

	if err := r.validateText(r.Service.Reload); err != nil {
		return errors.Wrap(err, "service reload")
	}

	if err := r.validateServiceCapabilities(); err != nil {
		return err
	}

	return r.validateServiceEnv()
}

func (r *Recipe) validateServiceEnv() error {
	for _, name := range slices.Sorted(maps.Keys(r.Service.Env)) {
		if !rxpEnvName.MatchString(name) {
			return errors.New("invalid service env name '%s': must be letters, digits and underscores", name)
		}

		value := r.Service.Env[name]
		if strings.ContainsAny(value, "\r\n") {
			return errors.New("service env %s must be one line", name)
		}

		if err := r.validateText(value); err != nil {
			return errors.Wrap(err, "service env %s", name)
		}
	}

	return nil
}

// validateUnit checks the service of an app from a package: the name of the
// unit the package ships, and nothing that would go into a unit brrito writes.
func (r *Recipe) validateUnit() error {
	if r.Service.Exec != "" || len(r.Service.Env) > 0 || r.Service.Reload != "" || r.Service.Notify || len(r.Service.Capabilities) > 0 {
		return errors.New("service exec, env, reload, notify and capabilities go into a unit brrito writes, and source.package brings its own: name it with unit")
	}

	unit := r.Service.Unit
	if unit == "" {
		return errors.New("service has no unit")
	}

	if !rxpUnitName.MatchString(unit) {
		return errors.New("invalid service unit '%s': must be a .service unit of letters, digits and . _ -, such as nginx.service", unit)
	}

	if strings.HasPrefix(unit, ownUnitPrefix) {
		return errors.New("service unit '%s' starts with %s, which names the units brrito writes", unit, ownUnitPrefix)
	}

	return nil
}

// validateServiceCapabilities checks the capabilities a service starts
// with. Only an app with a user of its own has any: an owner's app is the
// owner's to run, and brrito gives a person's programs no part of root.
func (r *Recipe) validateServiceCapabilities() error {
	if len(r.Service.Capabilities) > 0 && r.User == nil {
		return errors.New("service capabilities are for an app with a [user] of its own")
	}

	for n, name := range r.Service.Capabilities {
		if !slices.Contains(capabilities, name) {
			return errors.New("service capability '%s' is not one a recipe can give: %s", name, strings.Join(capabilities, ", "))
		}

		if slices.Contains(r.Service.Capabilities[:n], name) {
			return errors.New("service capabilities list '%s' twice", name)
		}
	}

	return nil
}

// validateRoute checks the route of an app. The route's port is the app's own,
// on loopback, as the health check's is.
func (r *Recipe) validateRoute() error {
	if r.Route == nil {
		return nil
	}

	if r.Packaged() {
		return errors.New("source.package does not go with a route: the app has no owner, and no proxy serves it")
	}

	if r.User != nil {
		return errors.New("user does not go with a route: the app has no owner, and no proxy serves it")
	}

	if !r.runs() {
		return errors.New("route needs a service to reach")
	}

	// Whether an instance sits behind the login of the proxy is set as an
	// input is, with a name every routed app shares.
	if _, ok := r.Inputs[SetBasicAuth]; ok {
		return errors.New("input '%s' has the name of the setting every app with a route takes", SetBasicAuth)
	}

	if _, ok := r.Variants[SetBasicAuth]; ok {
		return errors.New("variant '%s' has the name of the setting every app with a route takes", SetBasicAuth)
	}

	if err := r.validateRoutePort(); err != nil {
		return err
	}

	if err := r.Route.validateSkipAuth(); err != nil {
		return err
	}

	if err := r.Route.validateLogin(); err != nil {
		return err
	}

	// A seeded file is written once, and the base URL changes when a proxy
	// comes or goes.
	for _, file := range r.Files {
		if file.Mode != FileModeSeed {
			continue
		}

		names, err := Variables(r.Templates[file.Template])
		if err != nil {
			return errors.Wrap(err, "file '%s'", file.Path)
		}

		if name, ok := routeVariable(names); ok {
			return errors.New("file '%s' is seeded and uses {{%s}}, which changes after the file is written: set it in %s or in a managed file", file.Path, name, r.envTable())
		}
	}

	return nil
}

// validateRoutePort checks the port the proxy reaches the app at. A route
// that serves a directory has none.
func (r *Recipe) validateRoutePort() error {
	if r.Route.PHP != nil {
		if r.Route.Port != "" {
			return errors.New("route.php does not go with a route port: PHP-FPM listens on {{%s}}, which only the owner and the proxy open, where a port is open to every user of the machine", VarPHPSocket)
		}

		return nil
	}

	name, ok := inputOf(r.Route.Port)
	if !ok {
		return errors.New("route port '%s' must be one port input, such as {{inputs.port}}", r.Route.Port)
	}

	input, ok := r.Inputs[name]
	if !ok {
		return errors.New("route port uses input '%s', which the recipe does not declare", name)
	}

	if input.Type != InputTypePort {
		return errors.New("route port uses input '%s', which is a %s and not a port", name, input.Type)
	}

	return nil
}

// A path the login is not in front of goes into the proxy's config as it is
// written. Each part starts with a letter or a digit, so none is a . that a
// proxy takes out of a path.
var rxpSkipAuth = regexp.MustCompile(`^(/[A-Za-z0-9][A-Za-z0-9_.-]*)+$`)

// validateLogin checks that the route says one thing of whose login is in
// front of it. own_login says the app's is, and require_auth that the
// proxy's is. A PHP route hands the app no login at all.
func (r *Route) validateLogin() error {
	switch {
	case r.RequireAuth && len(r.SkipAuth) > 0:
		return errors.New("route require_auth does not go with skip_auth: the app has no login of its own to guard a path with")
	case r.OwnLogin && r.RequireAuth:
		return errors.New("route has own_login and require_auth: the app asks for its own login, so the proxy's is not in front of it")
	case r.OwnLogin && r.PHP != nil:
		return errors.New("route has own_login and php: the proxy hands PHP no login for the app to ask for")
	}

	return nil
}

// validateSkipAuth checks the paths the login is not in front of.
func (r *Route) validateSkipAuth() error {
	// With the app's own login the route has none of the proxy's to leave
	// out anywhere.
	if r.OwnLogin && len(r.SkipAuth) > 0 {
		return errors.New("route has own_login, and so no login of the proxy for skip_auth to leave out")
	}

	for n, skip := range r.SkipAuth {
		if !rxpSkipAuth.MatchString(skip) {
			return errors.New("route skip_auth '%s' must be a path such as /api, of letters, digits and . _ -, with no slash at its end", skip)
		}

		if slices.Contains(r.SkipAuth[:n], skip) {
			return errors.New("route skip_auth lists '%s' twice", skip)
		}
	}

	return nil
}

// rxpRouteRoot matches the directory a PHP route serves: one variable, and
// plain parts below it. Each part starts with a letter or a digit, so none
// is a .. that leads out of the directory the variable names. A part may
// hold {{version}}, for a download that unpacks into a directory named
// after its version. A version is made of letters, digits and . _ + ~ -,
// and the proxy refuses a path with a ~ when it writes the route.
//
// The variable is the download as it was unpacked, which is root's and
// holds no link that leads out of it. A proxy follows a link, so in a
// directory the owner writes, one would have the proxy send any file its
// own user reads, such as the logins.
var rxpRouteRoot = regexp.MustCompile(`^\{\{\s*([a-z_]+)\s*\}\}((?:/[A-Za-z0-9](?:[A-Za-z0-9_.-]|\{\{\s*` + VarVersion + `\s*\}\})*)*)$`)

// validateRoutePHP checks a route that serves a directory and hands its
// .php files to PHP-FPM.
func (r *Recipe) validateRoutePHP() error {
	if r.Route == nil || r.Route.PHP == nil {
		return nil
	}

	php := r.Route.PHP

	// The proxy names each script to PHP-FPM by its path on the machine,
	// which a container would see elsewhere or not at all.
	if r.Source.Image != nil {
		return errors.New("route.php does not go with source.image: the proxy and PHP-FPM read the directory at one path, on the machine")
	}

	if r.Route.Strip {
		return errors.New("route.php does not go with strip: the proxy serves the directory itself, and PHP is told the base URL")
	}

	match := rxpRouteRoot.FindStringSubmatch(php.Root)
	if match == nil || match[1] != VarFiles {
		return errors.New("route.php root '%s' must be {{%s}} and a plain path below it, such as {{%s}}/www, which may hold {{%s}}", php.Root, VarFiles, VarFiles, VarVersion)
	}

	// A proxy sends a file as it is unless its name ends in .php as
	// written, and here it would send it to anyone.
	for _, skip := range r.Route.SkipAuth {
		if strings.HasSuffix(strings.ToLower(skip), ".php") && !strings.HasSuffix(skip, ".php") {
			return errors.New("route skip_auth '%s' names a script, whose name ends in .php in lower case", skip)
		}
	}

	if err := r.validateText(php.Root); err != nil {
		return errors.Wrap(err, "route.php root")
	}

	return r.Route.validateDeny()
}

// validateDeny checks the paths a PHP route answers with a 404.
func (r *Route) validateDeny() error {
	for n, deny := range r.PHP.Deny {
		if !rxpSkipAuth.MatchString(deny) {
			return errors.New("route.php deny '%s' must be a path such as /conf, of letters, digits and . _ -, with no slash at its end", deny)
		}

		if slices.Contains(r.PHP.Deny[:n], deny) {
			return errors.New("route.php deny lists '%s' twice", deny)
		}

		// What is denied is denied to everyone, so a path without the
		// login inside it would never be served.
		for _, skip := range r.SkipAuth {
			if skip == deny || strings.HasPrefix(skip, deny+"/") {
				return errors.New("route skip_auth '%s' is under '%s', which route.php denies", skip, deny)
			}
		}
	}

	return nil
}

// validateProxy checks an app that serves the routes of the others. It is
// the machine's, it provides the proxy, and it declares the login that sits
// in front of the routes: the user as an input and the password as a secret.
func (r *Recipe) validateProxy() error {
	provides := slices.Contains(r.Provides, CapabilityProxy)

	if r.Proxy == nil {
		if provides {
			return errors.New("provides '%s' and has no [proxy] table to say which kind", CapabilityProxy)
		}

		return nil
	}

	if !provides {
		return errors.New("proxy needs provides to name '%s'", CapabilityProxy)
	}

	if err := r.validateProxyType(); err != nil {
		return err
	}

	if input, ok := r.Inputs[ProxyUserInput]; !ok || input.Type != InputTypeString {
		return errors.New("proxy needs a string input '%s', the user of the login in front of the routes", ProxyUserInput)
	}

	// A proxy reads a bcrypt hash, and never the password itself.
	if s, ok := r.Secrets[ProxyPasswordSecret]; !ok || s.Form != secret.FormBcrypt {
		return errors.New("proxy needs a secret '%s' of form %s, the password of the login in front of the routes", ProxyPasswordSecret, secret.FormBcrypt)
	}

	return r.validateProxyTLS()
}

// validateProxyType checks that the recipe runs its kind of proxy the way
// brrito drives that kind.
func (r *Recipe) validateProxyType() error {
	if !slices.Contains(proxyTypes, r.Proxy.Type) {
		return errors.New("invalid proxy type '%s': must be %s", r.Proxy.Type, orList(proxyTypes))
	}

	switch r.Proxy.Type {
	case ProxyNginx:
		if !r.Packaged() || r.Service == nil {
			return errors.New("proxy needs source.package and the unit its package ships, which brrito reloads")
		}
	case ProxyCaddy:
		// brrito writes Caddy's config and has Caddy read it again, and a
		// Caddy that cannot load its config has to fail its start.
		if r.User == nil || r.Service == nil || r.Service.Reload == "" || !r.Service.Notify {
			return errors.New("proxy of type %s needs a [user] and a service with reload and notify, which brrito has it read its config with", ProxyCaddy)
		}
	}

	return nil
}

// validateProxyTLS checks the inputs of a proxy that can serve https. The
// engine reads each of them by its name, so a recipe with a domain has them
// all, and the two the user need not set have a default.
func (r *Recipe) validateProxyTLS() error {
	if _, ok := r.Inputs[ProxyDomainInput]; !ok {
		return nil
	}

	for _, name := range []string{ProxyDomainInput, ProxyEmailInput, ProxyServerInput, ProxyRedirectInput} {
		if input, ok := r.Inputs[name]; !ok || input.Type != InputTypeString {
			return errors.New("proxy with an input '%s' needs a string input '%s'", ProxyDomainInput, name)
		}
	}

	if value, _ := r.Inputs[ProxyServerInput].DefaultString(); value == "" {
		return errors.New("proxy input '%s' needs a default, the certificate authority brrito asks", ProxyServerInput)
	}

	if value, _ := r.Inputs[ProxyRedirectInput].DefaultString(); value != "true" && value != "false" {
		return errors.New("proxy input '%s' needs the default true or false", ProxyRedirectInput)
	}

	return nil
}

// validateTimeout checks the wait a recipe gives its app. An install holds
// the lock for the whole wait, so a slip such as "300h" is refused.
func (h *Health) validateTimeout() error {
	if timeout := h.Timeout; timeout.set() && (timeout.d < minHealthTimeout || timeout.d > maxHealthTimeout) {
		return errors.New("health timeout '%s' must be between 10s and 1h", timeout.text)
	}

	return nil
}

func (r *Recipe) validateHealth() error {
	if r.Health == nil {
		return nil
	}

	if !r.runs() {
		return errors.New("health needs a service to check")
	}

	if err := r.Health.validateTimeout(); err != nil {
		return err
	}

	if r.Health.Socket != "" {
		// A login is what an app answers HTTP with, and a socket is asked
		// for a connection alone.
		if r.Health.Login {
			return errors.New("health has a socket, and so no login: a 401 is an answer over http")
		}

		return r.validateHealthSocket()
	}

	// An app that is told its base URL answers under it, so the path of a
	// recipe with a route may start with the variable, and with nothing else.
	//
	// One whose route strips the base URL answers at the root, where brrito
	// asks it: the check goes to the app's port and not through the proxy.
	path := r.Health.HTTP
	underBaseURL := r.Route != nil && !r.Route.Strip

	if r.Route != nil {
		path = rxpBaseURLPrefix.ReplaceAllString(path, "")

		if r.Route.Strip && path != r.Health.HTTP {
			return errors.New("health http '%s' starts with %s, and the route strips it: the app answers at the root", r.Health.HTTP, baseURLExpression)
		}
	}

	if !strings.HasPrefix(path, "/") {
		return errors.New("health http '%s' must be a path that starts with /", r.Health.HTTP)
	}

	// The engine puts the rest of the path into the URL as it is written
	// here.
	if strings.Contains(path, "{{") || strings.ContainsFunc(path, isSpaceOrControl) {
		if underBaseURL {
			return errors.New("health http '%s' must be a plain path after a leading %s: no other variable and no spaces", r.Health.HTTP, baseURLExpression)
		}

		return errors.New("health http '%s' must be a plain path: no variables and no spaces", r.Health.HTTP)
	}

	return r.validateHealthPort()
}

// rxpPHPSocket matches the socket of a PHP route as a template names it,
// and nothing beside it.
var rxpPHPSocket = regexp.MustCompile(`^\{\{\s*` + VarPHPSocket + `\s*\}\}$`)

// validateHealthSocket holds the socket to a path the app makes below the
// config directory, which is the instance's own on the machine and in a
// container alike. A recipe has one way to ask its app.
func (r *Recipe) validateHealthSocket() error {
	socket := r.Health.Socket

	if r.Health.HTTP != "" || r.Health.Port != "" {
		return errors.New("health has a socket, and so no http and no port")
	}

	// PHP-FPM is up once it listens for the proxy, on a socket in a
	// directory systemd makes, which holds nothing of brrito's.
	if r.Route != nil && r.Route.PHP != nil && rxpPHPSocket.MatchString(socket) {
		return nil
	}

	if err := r.validatePath(socket); err != nil {
		return errors.Wrap(err, "health socket '%s'", socket)
	}

	if socket == configDirPath {
		return errors.New("health socket '%s' is the config directory itself", socket)
	}

	// The app makes the socket when it starts, where brrito has made a
	// directory or written a file, and nothing brrito makes is below it.
	for _, dir := range r.Dirs {
		if dir.Path == socket {
			return errors.New("health socket '%s' is declared as a dir", socket)
		}

		if strings.HasPrefix(dir.Path, socket+"/") {
			return errors.New("health socket '%s' is above '%s', which is a dir", socket, dir.Path)
		}
	}

	for _, file := range r.Files {
		if file.Path == socket || strings.HasPrefix(socket, file.Path+"/") {
			return errors.New("health socket '%s' is at or below '%s', which is a file", socket, file.Path)
		}

		if strings.HasPrefix(file.Path, socket+"/") {
			return errors.New("health socket '%s' is above '%s', which is a file", socket, file.Path)
		}
	}

	return nil
}

// hookEnvSet are the variables the engine sets for every hook.
var hookEnvSet = []string{"HOME", "LC_ALL", "PATH"}

const (
	// hookShebang starts every hook's script. The engine runs a script with
	// bash, and shellcheck reads the line to lint it as bash.
	hookShebang = "#!/bin/bash\n"
	// hookDir holds the scripts of hooks, all of which CI lints.
	hookDir = "hooks"
)

func (r *Recipe) validateHooks() error {
	hooks := r.Hooks.Each()

	for _, name := range slices.Sorted(maps.Keys(hooks)) {
		hook := hooks[name]

		// The hook runs once the app answers, which only a health check
		// tells.
		if r.Health == nil {
			return errors.New("hook %s needs a health check, to run once the app answers", name)
		}

		if !strings.HasPrefix(path.Clean(hook.Script), hookDir+"/") {
			return errors.New("hook %s: script %s must be in %s/", name, hook.Script, hookDir)
		}

		if !strings.HasPrefix(r.Scripts[hook.Script], hookShebang) {
			return errors.New("hook %s: script %s must start with #!/bin/bash, since brrito runs it with bash", name, hook.Script)
		}

		if err := r.validateHookEnv(name, hook); err != nil {
			return err
		}

		if err := r.validateHookPackages(hook); err != nil {
			return errors.Wrap(err, "hook %s packages", name)
		}
	}

	return nil
}

// validateHookPackages holds a hook's packages to names apt takes, and to
// ones apt does not list for the program: a package has one place in a
// recipe, which says what needs it.
func (r *Recipe) validateHookPackages(hook *Hook) error {
	if err := checkPackages(hook.Packages); err != nil {
		return err
	}

	if r.Apt == nil {
		return nil
	}

	listed := slices.Clone(r.Apt.Packages)
	for _, release := range slices.Sorted(maps.Keys(r.Apt.Release)) {
		listed = append(listed, r.Apt.Release[release]...)
	}

	for _, name := range hook.Packages {
		if slices.Contains(listed, name) {
			return errors.New("package '%s' is listed under apt too", name)
		}
	}

	return nil
}

func (r *Recipe) validateHookEnv(name string, hook *Hook) error {
	for _, env := range slices.Sorted(maps.Keys(hook.Env)) {
		if !rxpEnvName.MatchString(env) {
			return errors.New("invalid hook %s env name '%s': must be letters, digits and underscores", name, env)
		}

		if slices.Contains(hookEnvSet, env) {
			return errors.New("hook %s env %s is one brrito sets", name, env)
		}

		value := hook.Env[env]
		if strings.ContainsAny(value, "\r\n") {
			return errors.New("hook %s env %s must be one line", name, env)
		}

		names, err := r.validateTemplate(value)
		if err != nil {
			return errors.Wrap(err, "hook %s env %s", name, env)
		}

		if err := r.validateShared(names); err != nil {
			return errors.Wrap(err, "hook %s env %s", name, env)
		}
	}

	return nil
}

// validateHealthPort holds the port to what the engine can probe: a number,
// or one port input with nothing around it.
func (r *Recipe) validateHealthPort() error {
	port := r.Health.Port
	if port == "" {
		return errors.New("health has no port")
	}

	if err := r.validateText(port); err != nil {
		return errors.Wrap(err, "health port")
	}

	name, ok := inputOf(port)
	if !ok {
		lowest := lowestPort
		if r.Packaged() {
			lowest = lowestPackagePort
		}

		switch {
		case isPort(port, lowest):
			return nil
		case r.Machine():
			// The one input a recipe of the machine has is the user of a
			// proxy's login, which is no port.
			return errors.New("health port '%s' must be a port between %d and %d", port, lowest, highestPort)
		default:
			return errors.New("health port '%s' must be a port between %d and %d, or one port input such as {{inputs.port}}", port, lowest, highestPort)
		}
	}

	if input := r.Inputs[name]; input.Type != InputTypePort {
		return errors.New("health port uses input '%s', which is a %s and not a port", name, input.Type)
	}

	return nil
}

// inputOf returns the input that text refers to, when text is one
// {{inputs.name}} and nothing else.
func inputOf(text string) (string, bool) {
	match := rxpExpression.FindStringSubmatch(text)
	if match == nil || match[0] != text {
		return "", false
	}

	return strings.CutPrefix(strings.TrimSpace(match[1]), prefixInput)
}

// isPort reports whether text is a port from lowest up, written the one way
// a URL takes it: no sign and no leading zero.
func isPort(text string, lowest int) bool {
	port, err := strconv.Atoi(text)

	return err == nil && strconv.Itoa(port) == text && port >= lowest && port <= highestPort
}

func isSpaceOrControl(r rune) bool {
	return unicode.IsSpace(r) || unicode.IsControl(r)
}

// validatePath holds a recipe to the rule that no path is spelled out: each
// one starts at a directory the engine places.
func (r *Recipe) validatePath(text string) error {
	rest, ok := strings.CutPrefix(text, configDirPath)
	if !ok {
		return errors.New("path must start with %s", configDirPath)
	}

	// path.Clean takes every dot-dot out of a rooted path, so one comparison
	// covers them. It leaves a lone slash as it is, which then reads as a
	// second spelling of the directory itself.
	if rest != "" && (rest == "/" || !strings.HasPrefix(rest, "/") || path.Clean(rest) != rest) {
		return errors.New("path must be a plain path below %s", configDirPath)
	}

	if err := r.validateText(text); err != nil {
		return err
	}

	// The base URL comes and goes with the proxy, and a path made of it
	// would move with it: a seeded file would be written a second time, and
	// a directory left behind. It is empty with no proxy, too, which can
	// make the path the config directory itself.
	names, _ := Variables(text)
	if name, ok := routeVariable(names); ok {
		return errors.New("path uses {{%s}}, which changes when a proxy comes or goes: a path stays where it is", name)
	}

	return r.validateShared(names)
}

// routeVariable returns the first of names that is a variable of the route,
// which changes when a proxy comes or goes.
func routeVariable(names []string) (string, bool) {
	for _, name := range names {
		if name == VarBaseURL || name == VarRoutePath || name == VarProxyUser {
			return name, true
		}
	}

	return "", false
}

// validateText checks that text only uses variables this recipe has, and no
// secret. Text that is no template ends up where others can read it: the
// unit file, the command line in ps, or a path.
func (r *Recipe) validateText(text string, more ...string) error {
	names, err := r.validateTemplate(text, more...)
	if err != nil {
		return err
	}

	if n := slices.IndexFunc(names, isSecret); n >= 0 {
		return errors.New("variable '%s' is a secret, which only the template of a file can hold", names[n])
	}

	return nil
}

// validateShared checks the variables of text that brrito reads on the
// machine for every source of the recipe: a path, and the environment of a
// hook. The directories of a download are the variables a source lacks, and
// only the service, which is the download's own, can name them.
func (r *Recipe) validateShared(names []string) error {
	for _, name := range append([]string{VarBin, VarFiles}, r.extraVariables()...) {
		if r.Source.Image != nil && slices.Contains(names, name) {
			return errors.New("variable '%s' is the directory of a download, which an install from the image does not have", name)
		}
	}

	return nil
}

// validateTemplate checks that text only uses variables this recipe has, or
// one of more, which the place the text is in has beside them. It returns
// their names.
func (r *Recipe) validateTemplate(text string, more ...string) ([]string, error) {
	names, err := Variables(text)
	if err != nil {
		return nil, err
	}

	known := append(r.Variables(), more...)

	for _, name := range names {
		if !slices.Contains(known, name) {
			return nil, errors.New("unknown variable '%s'", name)
		}
	}

	return names, nil
}

func isSecret(name string) bool {
	return strings.HasPrefix(name, prefixSecret)
}
