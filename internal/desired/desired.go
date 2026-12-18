// Package desired reads and writes brrito.toml, the file that lists the
// instances a machine should have. An entry holds what the user asked for, the
// flags of brrito install as they were given, and never a secret. State keeps
// what brrito resolved from it, such as the port it picked.
package desired

import (
	"bytes"
	"cmp"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/autobrr/brrito/internal/recipe"
	"github.com/autobrr/brrito/internal/state"
	"github.com/autobrr/brrito/pkg/errors"

	"github.com/pelletier/go-toml/v2"
)

// SchemaVersion is the version of the file's layout this brrito reads and
// writes.
const SchemaVersion = 1

// header opens every file brrito writes. The encoder writes the entries and
// nothing else, so a comment the user added is gone after the next write.
const header = `# The instances brrito keeps on this machine, which brrito apply makes it match.
# brrito init, brrito install and brrito remove write it again when they change it, and drop comments.

`

// File is the desired state of a machine.
type File struct {
	Instances []Instance
}

// Instance is one entry of the file: an instance as the user asked for it.
type Instance struct {
	Recipe string
	// Owner is the user the app runs as. An app that is installed once for
	// the machine, such as nginx, has none.
	Owner string
	// Name defaults to the recipe's name.
	Name string
	// Source is --source: the kind of source the instance runs from, one
	// the recipe declares. With none it is the recipe's default.
	Source string
	// Version, URL and SHA256 are --version, --url and --sha256. The version
	// is a constraint: a version, a line such as 5.1, or latest. With none of
	// the three the instance keeps the build it runs, or a new one gets the
	// newest, and an upgrade moves it to the newest.
	Version string
	URL     string
	SHA256  string
	// Set holds inputs and variants by name, as --set gives them.
	Set map[string]string
}

// fileTOML and instanceTOML are the file as TOML has it. A value set can be a
// string, a whole number or a boolean there, as port = 7474 reads better than
// port = "7474".
type fileTOML struct {
	Schema    int            `toml:"schema"`
	Instances []instanceTOML `toml:"instance"`
}

type instanceTOML struct {
	Recipe  string         `toml:"recipe"`
	Owner   string         `toml:"owner,omitempty"`
	Name    string         `toml:"name,omitempty"`
	Source  string         `toml:"source,omitempty"`
	Version string         `toml:"version,omitempty"`
	URL     string         `toml:"url,omitempty"`
	SHA256  string         `toml:"sha256,omitempty"`
	Set     map[string]any `toml:"set,omitempty"`
}

// Key is the instance the entry stands for.
func (i Instance) Key() state.Key {
	return state.Key{Owner: i.Owner, Name: cmp.Or(i.Name, i.Recipe)}
}

// Parse reads a file. name is what errors call it. Every error it returns
// is bad input.
func Parse(name string, data []byte) (*File, error) {
	f, err := parse(name, data)

	return f, errors.MarkInvalid(err)
}

func parse(name string, data []byte) (*File, error) {
	var head struct {
		Schema int `toml:"schema"`
	}
	if err := toml.Unmarshal(data, &head); err != nil {
		return nil, parseError(name, err)
	}

	switch head.Schema {
	case SchemaVersion:
	case 0:
		return nil, errors.New("%s has no schema, and this brrito reads schema = %d", name, SchemaVersion)
	default:
		return nil, errors.New("%s has schema %d, and this brrito reads %d", name, head.Schema, SchemaVersion)
	}

	var raw fileTOML

	decoder := toml.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()

	if err := decoder.Decode(&raw); err != nil {
		return nil, parseError(name, err)
	}

	if err := checkKeys(name, data); err != nil {
		return nil, err
	}

	f := &File{Instances: make([]Instance, 0, len(raw.Instances))}

	for n, entry := range raw.Instances {
		instance := Instance{
			Recipe:  entry.Recipe,
			Owner:   entry.Owner,
			Name:    entry.Name,
			Source:  entry.Source,
			Version: entry.Version,
			URL:     entry.URL,
			SHA256:  entry.SHA256,
		}

		if len(entry.Set) > 0 {
			set, err := setValues(entry.Set)
			if err != nil {
				return nil, errors.Wrap(err, "invalid instance %d in %s", n+1, name)
			}

			instance.Set = set
		}

		f.Instances = append(f.Instances, instance)
	}

	if err := f.Validate(); err != nil {
		return nil, errors.Wrap(err, "invalid %s", name)
	}

	return f, nil
}

// instanceKeys are the keys of an [[instance]] table.
var instanceKeys = []string{"recipe", "owner", "name", "source", "version", "url", "sha256", "set"}

// checkKeys holds a file to its keys as brrito writes them. The decoder takes a
// key in any case, so it reads `Recipe` as `recipe`, and of the two in one
// table the last wins without a word. It also takes [instance] for
// [[instance]].
func checkKeys(name string, data []byte) error {
	var doc map[string]any
	if err := toml.Unmarshal(data, &doc); err != nil {
		return parseError(name, err)
	}

	for key := range doc {
		if key != "schema" && key != "instance" {
			return errors.New("could not parse %s: unknown key '%s', and keys are lower case", name, key)
		}
	}

	raw, ok := doc["instance"]
	if !ok {
		return nil
	}

	entries, ok := raw.([]any)
	if !ok {
		return errors.New("could not parse %s: each instance is an [[instance]] table", name)
	}

	for n, entry := range entries {
		table, ok := entry.(map[string]any)
		if !ok {
			return errors.New("could not parse %s: each instance is an [[instance]] table", name)
		}

		for key := range table {
			if !slices.Contains(instanceKeys, key) {
				return errors.New("could not parse %s: unknown key '%s' in instance %d, and keys are lower case", name, key, n+1)
			}
		}
	}

	return nil
}

func parseError(name string, err error) error {
	if strict, ok := errors.AsType[*toml.StrictMissingError](err); ok {
		return errors.New("could not parse %s: unknown key\n%s", name, strict.String())
	}

	if syntax, ok := errors.AsType[*toml.DecodeError](err); ok {
		return errors.New("could not parse %s\n%s", name, syntax.String())
	}

	return errors.Wrap(err, "could not parse %s", name)
}

// setValues turns the values of a set table into the strings --set gives.
func setValues(values map[string]any) (map[string]string, error) {
	set := make(map[string]string, len(values))

	for name, value := range values {
		switch v := value.(type) {
		case string:
			set[name] = v
		case int64:
			set[name] = strconv.FormatInt(v, 10)
		case bool:
			set[name] = strconv.FormatBool(v)
		default:
			return nil, errors.New("set %s must be a string, a whole number or a boolean", name)
		}
	}

	return set, nil
}

// Validate checks what the engine cannot: that each entry names a recipe, and
// that no two entries name one instance. A name is used once on a machine,
// whoever owns it. Whether an entry needs an owner is its recipe's to say,
// so the engine refuses one that lacks it, or has one too many.
func (f *File) Validate() error {
	names := make(map[string]struct{}, len(f.Instances))

	for n, entry := range f.Instances {
		if err := entry.validate(); err != nil {
			return errors.Wrap(err, "invalid instance %d", n+1)
		}

		name := entry.Key().Name
		if _, ok := names[name]; ok {
			return errors.New("two instances are named %s", name)
		}

		names[name] = struct{}{}
	}

	return nil
}

// CheckRecipes holds each entry to what its recipe says, as CheckEntry does
// for one. The engine refuses the same, one instance at a time, and this
// refuses the whole file before any of it is applied or kept.
//
// find returns the recipe of a name. An entry whose recipe it does not have
// is left to the engine. Every error CheckRecipes returns is bad input.
func (f *File) CheckRecipes(find func(name string) (*recipe.Recipe, error)) error {
	for n, entry := range f.Instances {
		r, err := find(entry.Recipe)
		if err != nil {
			continue
		}

		if err := CheckEntry(r, entry); err != nil {
			return errors.MarkInvalid(errors.Wrap(err, "invalid instance %d", n+1))
		}
	}

	return nil
}

// Ordered returns entries in the order an apply takes them: as they come,
// but for an entry that needs what another one provides, which waits until
// one such entry is ahead of it. A remove takes them the other way round.
//
// An entry provides to one of the same owner, and one with no owner to
// everyone. find returns the recipe of a name, and an entry whose recipe it
// does not have stays where it is. Entries that each need what only the
// other provides have no order, which is bad input.
//
// ran names the kind of source each installed instance runs from. An entry
// that names no kind is of that one, as the engine applies it, and needs
// what that kind needs.
func Ordered(entries []Instance, find func(name string) (*recipe.Recipe, error), ran map[state.Key]string) ([]Instance, error) {
	o := ordering{
		entries: entries,
		recipes: make([]*recipe.Recipe, len(entries)),
		sources: make([]string, len(entries)),
		placed:  make([]bool, len(entries)),
	}

	for n, entry := range entries {
		// An entry without a recipe provides and needs nothing.
		o.recipes[n], _ = find(entry.Recipe)
		o.sources[n] = cmp.Or(entry.Source, ran[entry.Key()])
	}

	ordered := make([]Instance, 0, len(entries))

	for len(ordered) < len(entries) {
		next := o.next()
		if next < 0 {
			return nil, errors.Invalid("%s each need what another of them provides, so none can go first", strings.Join(o.left(), ", "))
		}

		o.placed[next] = true

		ordered = append(ordered, entries[next])
	}

	return ordered, nil
}

// ordering is the state of one run of Ordered: the entries, the recipe of
// each, nil for one brrito does not have, the kind of source of each, empty
// for the recipe's default, and which of them have a place.
type ordering struct {
	entries []Instance
	recipes []*recipe.Recipe
	sources []string
	placed  []bool
}

// provides reports whether entry m provides the capability to entry n.
func (o *ordering) provides(m, n int, capability string) bool {
	if n == m || o.recipes[m] == nil {
		return false
	}

	if o.entries[m].Owner != "" && o.entries[m].Owner != o.entries[n].Owner {
		return false
	}

	return slices.Contains(o.recipes[m].Provides, capability)
}

// ready reports whether entry n can go next: each thing it needs is either
// provided by an entry that has a place, or by none of the entries, in which
// case what is installed has to provide it.
//
// One provider ahead is enough. An entry that waited for every provider
// would wait for one that needs the entry itself, in a file whose order an
// install after the other made, and which applies as it stands.
func (o *ordering) ready(n int) bool {
	if o.recipes[n] == nil {
		return true
	}

	for _, capability := range o.recipes[n].Needs(o.sources[n]) {
		listed, ahead := false, false

		for m := range o.entries {
			if o.provides(m, n, capability) {
				listed = true
				ahead = ahead || o.placed[m]
			}
		}

		if listed && !ahead {
			return false
		}
	}

	// An entry that names an instance waits for that one, whatever else
	// provides the same. A name that is no entry is of what is installed.
	for _, name := range o.names(n) {
		for m, entry := range o.entries {
			if m != n && !o.placed[m] && entry.Owner == o.entries[n].Owner && entry.Key().Name == name {
				return false
			}
		}
	}

	return true
}

// names returns the instances entry n names in its inputs: what the entry
// sets, or the recipe's default.
func (o *ordering) names(n int) []string {
	var names []string

	for _, input := range slices.Sorted(maps.Keys(o.recipes[n].Inputs)) {
		if o.recipes[n].Inputs[input].Type != recipe.InputTypeInstance {
			continue
		}

		name := o.entries[n].Set[input]
		if name == "" {
			name, _ = o.recipes[n].Inputs[input].DefaultString()
		}

		if name != "" {
			names = append(names, name)
		}
	}

	return names
}

// next returns the first entry without a place that is ready for one, or -1
// when none is.
func (o *ordering) next() int {
	for n := range o.entries {
		if !o.placed[n] && o.ready(n) {
			return n
		}
	}

	return -1
}

// left names the entries without a place.
func (o *ordering) left() []string {
	var names []string

	for n, entry := range o.entries {
		if !o.placed[n] {
			names = append(names, entry.Key().String())
		}
	}

	return names
}

// CheckEntry holds an entry to what its recipe says of the fields it can
// have, which takes nothing of the machine to tell. An app that runs as a
// user names an owner. An app that is installed once for the machine names
// none and goes by its recipe's name, and one that comes as a package gets
// the version its package has.
func CheckEntry(r *recipe.Recipe, entry Instance) error {
	if err := checkSource(r, entry); err != nil {
		return err
	}

	if !r.Machine() {
		if entry.Owner == "" {
			return errors.Invalid("no owner")
		}

		return nil
	}

	switch {
	case entry.Owner != "":
		return errors.Invalid("recipe %s is installed once for the machine, and takes no owner", r.Name)
	case entry.Name != "" && entry.Name != r.Name:
		return errors.Invalid("recipe %s is installed once for the machine, as %s, and takes no other name", r.Name, r.Name)
	case r.Packaged() && (entry.Version != "" || entry.URL != "" || entry.SHA256 != ""):
		return errors.Invalid("recipe %s installs the package %s in the version this machine's release ships, and takes no version, url or sha256", r.Name, r.Source.Package.Name)
	}

	return nil
}

// checkSource holds an entry's source to a kind brrito knows, and an entry
// that runs from an image to having no build of the user's: an image is
// pinned by the recipe's lock alone.
//
// Whether the recipe has the kind is the engine's to say, of that instance
// alone. An instance can run from a kind its recipe has dropped since, and
// its entry, which brrito wrote, would cost every command the file: the
// remove that is the way out of it too.
func checkSource(r *recipe.Recipe, entry Instance) error {
	if kinds := recipe.Sources(); entry.Source != "" && !slices.Contains(kinds, entry.Source) {
		return errors.Invalid("'%s' is no kind of source: brrito has %s", entry.Source, strings.Join(kinds, ", "))
	}

	if cmp.Or(entry.Source, r.Source.Default) == recipe.SourceImage && (entry.URL != "" || entry.SHA256 != "") {
		return errors.Invalid("recipe %s runs from an image here, which its lock pins, and takes no url or sha256", r.Name)
	}

	return nil
}

func (i Instance) validate() error {
	if i.Recipe == "" {
		return errors.New("no recipe")
	}

	if err := i.Key().Validate(); err != nil {
		return err //nolint:wrapcheck // The error names the owner or the name, and the caller the entry.
	}

	if i.SHA256 != "" && i.URL == "" {
		return errors.New("a sha256 pins the build at a url, and no url was given")
	}

	if _, ok := i.Set[""]; ok {
		return errors.New("a value is set with no name")
	}

	return nil
}

// Encode writes the file as brrito.toml holds it.
func (f *File) Encode() ([]byte, error) {
	raw := fileTOML{
		Schema:    SchemaVersion,
		Instances: make([]instanceTOML, 0, len(f.Instances)),
	}

	for _, entry := range f.Instances {
		raw.Instances = append(raw.Instances, instanceTOML{
			Recipe:  entry.Recipe,
			Owner:   entry.Owner,
			Name:    entry.Name,
			Source:  entry.Source,
			Version: entry.Version,
			URL:     entry.URL,
			SHA256:  entry.SHA256,
			Set:     tomlValues(entry.Set),
		})
	}

	data, err := toml.Marshal(raw)
	if err != nil {
		return nil, errors.Wrap(err, "could not encode desired state")
	}

	return append([]byte(header), data...), nil
}

// tomlValues writes a number and a boolean as TOML ones, the way a user would
// write them. Only a value that reads back as the same string counts, so
// "0123" stays a string.
func tomlValues(set map[string]string) map[string]any {
	if len(set) == 0 {
		return nil
	}

	values := make(map[string]any, len(set))

	for name, value := range set {
		if number, err := strconv.ParseInt(value, 10, 64); err == nil && strconv.FormatInt(number, 10) == value {
			values[name] = number

			continue
		}

		if value == "true" || value == "false" {
			values[name] = value == "true"

			continue
		}

		values[name] = value
	}

	return values
}

// Equal reports whether two files list the same entries in the same order.
func (f *File) Equal(other *File) bool {
	return slices.EqualFunc(f.Instances, other.Instances, Instance.Equal)
}

// Equal reports whether two entries ask for the same.
func (i Instance) Equal(other Instance) bool {
	return i.Recipe == other.Recipe && i.Owner == other.Owner && i.Name == other.Name &&
		i.Source == other.Source && i.Version == other.Version && i.URL == other.URL && i.SHA256 == other.SHA256 &&
		maps.Equal(i.Set, other.Set)
}

// Find returns the entry for an instance.
func (f *File) Find(key state.Key) (Instance, bool) {
	n := f.index(key)
	if n < 0 {
		return Instance{}, false
	}

	return f.Instances[n], true
}

func (f *File) index(key state.Key) int {
	return slices.IndexFunc(f.Instances, func(entry Instance) bool {
		return entry.Key() == key
	})
}

// Ask folds what brrito install asks for into the entry for its instance, or
// adds one, and returns the entry as it now is. The flags change an entry as
// they change an installed instance: a url moves it onto a custom build, a
// version alone moves it off one, and each value set replaces the one before.
// A source replaces the entry's, which the engine then refuses for an
// instance that runs from another.
// Every error it returns is bad input.
func (f *File) Ask(asked Instance) (Instance, error) {
	entry, err := f.ask(asked)

	return entry, errors.MarkInvalid(err)
}

func (f *File) ask(asked Instance) (Instance, error) {
	if asked.SHA256 != "" && asked.URL == "" {
		return Instance{}, errors.New("a sha256 pins the build at a url, and no url was given")
	}

	// An entry names the instance only when the recipe's name is not its
	// name.
	if asked.Name == asked.Recipe {
		asked.Name = ""
	}

	n := f.index(asked.Key())
	if n < 0 {
		if err := asked.validate(); err != nil {
			return Instance{}, err
		}

		// A name is used once on a machine, whoever owns the instance.
		name := asked.Key().Name
		if other := slices.IndexFunc(f.Instances, func(entry Instance) bool { return entry.Key().Name == name }); other >= 0 {
			return Instance{}, errors.New("instance name '%s' is taken by %s", name, f.Instances[other].Key())
		}

		f.Instances = append(f.Instances, asked)

		return asked, nil
	}

	entry := f.Instances[n]
	if entry.Recipe != asked.Recipe {
		return Instance{}, errors.New("instance %s is %s, not %s", entry.Key(), entry.Recipe, asked.Recipe)
	}

	if asked.Source != "" {
		entry.Source = asked.Source
	}

	switch {
	case asked.URL != "":
		entry.URL, entry.SHA256, entry.Version = asked.URL, asked.SHA256, asked.Version
	case asked.Version != "":
		entry.URL, entry.SHA256, entry.Version = "", "", asked.Version
	}

	if len(asked.Set) > 0 {
		entry.Set = maps.Clone(entry.Set)
		if entry.Set == nil {
			entry.Set = make(map[string]string, len(asked.Set))
		}

		maps.Copy(entry.Set, asked.Set)
	}

	if err := entry.validate(); err != nil {
		return Instance{}, err
	}

	f.Instances[n] = entry

	return entry, nil
}

// Delete takes the entry for an instance out, and reports whether there was
// one.
func (f *File) Delete(key state.Key) bool {
	n := f.index(key)
	if n < 0 {
		return false
	}

	f.Instances = slices.Delete(f.Instances, n, n+1)

	return true
}

// FromState writes the file a machine has had so far: each instance as state
// records it, with its custom build. A machine that brrito set up before it
// kept the file then loses nothing at its first apply.
//
// The version an instance runs is left out, but for the name of a custom
// build. An instance keeps the version it runs without it, and with it every
// instance would be held on that version through each upgrade.
//
// An input or variant is set where it is not what its recipe makes of one
// left out: a value the user gave, a port the engine took because the
// default was in use, or a variant other than the default. A new machine
// built from the file gets the same ports and builds, and a later recipe
// that drops an input left at its default breaks no entry. recipes holds the
// recipe of each instance, and an instance whose recipe is gone keeps all.
func FromState(instances []state.Instance, recipes map[string]*recipe.Recipe) *File {
	f := &File{Instances: make([]Instance, 0, len(instances))}

	for _, instance := range instances {
		entry := Instance{
			Recipe: instance.Recipe,
			Owner:  instance.Owner,
			URL:    instance.URL,
			SHA256: instance.SHA256,
		}

		if instance.URL != "" {
			entry.Version = instance.Version
		}

		if instance.Name != instance.Recipe {
			entry.Name = instance.Name
		}

		// The recipe's default can change, and the instance stays on what
		// it runs from. With no recipe nothing says what the default is.
		switch r := recipes[instance.Recipe]; {
		case r == nil:
			entry.Source = instance.Source
		case r.RanFrom(instance.Source) != r.Source.Default:
			entry.Source = r.RanFrom(instance.Source)
		}

		entry.Set = set(instance, recipes[instance.Recipe])
		f.Instances = append(f.Instances, entry)
	}

	return f
}

// setting reports whether a value state keeps with an instance's inputs is
// a setting brrito has for every recipe of a kind, which the instance moved
// off its default.
func setting(instance state.Instance, r *recipe.Recipe, name, value string) bool {
	switch name {
	// The login in front of a route is on unless the instance turned it
	// off.
	case recipe.SetBasicAuth:
		return r.Route != nil && value == "false"
	// State keeps the data root of an instance in a container only when it
	// is not the owner's home.
	case recipe.SetDataRoot:
		return instance.Source == recipe.SourceImage
	// State keeps the builder of every instance from a build, and the entry
	// names it when it is not the one the recipe lists first, which a new
	// machine takes where it can.
	case recipe.SetBuilder:
		return instance.Source == recipe.SourceBuild && r.Source.Build != nil && value != r.Source.Build.Builders[0]
	// State keeps where the patches are only when that is not the
	// instance's own directory.
	case recipe.SetPatches:
		return instance.Source == recipe.SourceBuild
	}

	return false
}

// set is what of an instance's inputs and variants its entry sets: what
// differs from the recipe's default, and what has none.
func set(instance state.Instance, r *recipe.Recipe) map[string]string {
	values := make(map[string]string, len(instance.Inputs)+len(instance.Variants))

	for name, value := range instance.Inputs {
		if r == nil {
			values[name] = value

			continue
		}

		if setting(instance, r, name, value) {
			values[name] = value

			continue
		}

		input, ok := r.Inputs[name]
		if !ok {
			continue
		}

		if def, ok := input.DefaultString(); !ok || def != value {
			values[name] = value
		}
	}

	for name, value := range instance.Variants {
		if r == nil {
			values[name] = value

			continue
		}

		if variant, ok := r.Variants[name]; ok && variant.Default != value {
			values[name] = value
		}
	}

	if len(values) == 0 {
		return nil
	}

	return values
}
