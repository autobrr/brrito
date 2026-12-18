package cli

import (
	"context"
	"io"
	"maps"
	"net/url"
	"slices"
	"strings"

	"github.com/autobrr/brrito/internal/desired"
	"github.com/autobrr/brrito/internal/engine"
	"github.com/autobrr/brrito/internal/host"
	"github.com/autobrr/brrito/internal/proxy"
	"github.com/autobrr/brrito/internal/recipe"
	"github.com/autobrr/brrito/internal/state"
	"github.com/autobrr/brrito/pkg/errors"

	"github.com/spf13/cobra"
)

const initLong = `Set the machine up, or change what it has, by answering a few questions.

brrito init asks who the apps run as, which apps to have, which proxy to put
them behind, nginx, Caddy or none, with the user of its login, a domain and
an email for the certificate, and which libtorrent line qBittorrent or Deluge
is built against. It shows the /etc/brrito/brrito.toml the answers make and
what an apply of it would change, and asks before it writes the file and
applies it, as brrito apply does.

On a machine that has apps the questions come filled in with what is there.
brrito init changes the owner's own apps, the ones that go by their recipe's
name, and the proxy. An app you uncheck is removed, and its config and data
stay. Another proxy takes the place of the one that is there, with the
login's user, the domain and the email that one had, and a password of its
own. Every other entry of the file stays as it is: another owner's app, a second
instance under a name of its own, a build from --url. What brrito init does not
ask for keeps the value the file has, or the recipe's default: the versions,
the ports and every other input. Secrets are made as brrito install makes them.

brrito init does not move apps to another owner: remove them first, or edit the
file.

brrito init needs a terminal, and exits 2 without one. To set a machine up
unattended, write the file and run brrito apply --config: every answer has a key
there. BRRITO_ACCESSIBLE=1 asks the questions as plain lines, one answer a line,
which a screen reader can follow.`

func CommandInit(a *app) *cobra.Command {
	var command = &cobra.Command{
		Use:   "init",
		Short: "Set the machine up by answering a few questions",
		Long:  initLong,
		Example: `  brrito init
  brrito init --dry-run
  BRRITO_ACCESSIBLE=1 brrito init`,
		Args: cobra.NoArgs,
	}

	var (
		yes    bool
		dryRun bool
		output string
	)

	command.Flags().BoolVarP(&yes, "yes", "y", false, "apply without asking at the end. The questions before it are still asked")
	command.Flags().BoolVar(&dryRun, "dry-run", false, "ask, print the file and what would change, and change nothing")
	addOutputFlag(command, &output)

	command.RunE = func(cmd *cobra.Command, _ []string) error {
		out, err := newPrinter(cmd.OutOrStdout(), output)
		if err != nil {
			return err
		}

		if out.json {
			return errors.Invalid("brrito init asks its questions of a person and prints no JSON: write the file and run brrito apply --config <file> --output json")
		}

		return a.init(cmd.Context(), cmd.InOrStdin(), out, yes, dryRun)
	}

	return command
}

// init asks its questions, shows the file they make and what an apply of it
// would do, and on a yes applies it as brrito apply does.
func (a *app) init(ctx context.Context, in io.Reader, out *printer, yes, dryRun bool) error {
	if !a.terminal(in, out.w) {
		return errors.Invalid("brrito init asks its questions on a terminal, and has none here: write the file and run brrito apply --config <file>")
	}

	e, err := a.engine()
	if err != nil {
		return err
	}

	s, err := a.newSetup(ctx, e, newPrompter(in, out.w, a.environ), out)
	if err != nil {
		return err
	}

	if err := s.questions(ctx); err != nil {
		return err
	}

	plans, removes, err := s.show(ctx)
	if err != nil || dryRun {
		return err
	}

	s.removes = removes

	if s.settled(plans, removes) {
		out.line("")
		out.line("Nothing to change.")
		s.summary(ctx, plans)

		return nil
	}

	if !yes {
		apply, err := s.confirm(ctx, removes)
		if err != nil {
			return err
		}

		if !apply {
			out.line("Nothing was changed.")

			return nil
		}
	}

	out.line("")

	if plans, err = s.apply(ctx); err != nil {
		return err
	}

	s.summary(ctx, plans)

	return nil
}

// setup is one run of brrito init: what the machine has, and what the answers
// make of it.
type setup struct {
	app    *app
	engine engineService
	ask    *prompter
	out    *printer

	// base is brrito.toml as the run found it, or as state makes it on a
	// machine that has none, which made then says.
	base *desired.File
	made bool
	// file is what the answers make of base.
	file *desired.File
	// recorded holds the instances the machine has, by key.
	recorded map[state.Key]state.Instance
	// owner is the user the apps run as.
	owner string
	// proxy is the recipe of the machine's proxy: the one the file has
	// going in, and the one the answers pick from then on. It is nil for a
	// machine with none.
	proxy *recipe.Recipe
	// removes are the instances the shown plan removes, which the person
	// confirmed.
	removes []state.Key
}

// newSetup reads what the machine has. It takes no lock: a person may take
// as long as they like over the questions, and brrito renew or a provisioning
// run has to get on in that time. The apply takes the lock, and refuses a
// file that changed since.
func (a *app) newSetup(ctx context.Context, e engineService, ask *prompter, out *printer) (*setup, error) {
	base, made, err := a.desiredFile(ctx, e)
	if err != nil {
		return nil, err
	}

	statuses, err := e.List(ctx)
	if err != nil {
		return nil, err
	}

	s := &setup{
		app:      a,
		engine:   e,
		ask:      ask,
		out:      out,
		base:     base,
		made:     made,
		file:     &desired.File{Instances: slices.Clone(base.Instances)},
		recorded: make(map[state.Key]state.Instance, len(statuses)),
	}

	for _, status := range statuses {
		s.recorded[status.Instance.Key] = status.Instance
	}

	s.proxy = s.proxyRecipe()

	return s, nil
}

// noProxy is the answer that leaves the apps with no proxy.
const noProxy = "none"

// proxyRecipe is the proxy the file has, or nil for a file with none.
func (s *setup) proxyRecipe() *recipe.Recipe {
	for _, r := range s.engine.Recipes() {
		if r.Proxy == nil {
			continue
		}

		if entry, ok := s.named(r.Name); ok && entry.Recipe == r.Name {
			return r
		}
	}

	return nil
}

// proxies returns the proxies a person can pick: every one brrito ships, but
// one whose name an entry has that is not init's to change. One that comes
// as a package goes first, and is what a new machine is offered: apt keeps
// it patched with the rest of the machine.
func (s *setup) proxies() []*recipe.Recipe {
	var proxies []*recipe.Recipe

	for _, r := range s.engine.Recipes() {
		if r.Proxy == nil {
			continue
		}

		if entry, ok := s.named(r.Name); ok && !s.owns(entry, r) {
			continue
		}

		proxies = append(proxies, r)
	}

	slices.SortStableFunc(proxies, func(a, b *recipe.Recipe) int {
		switch {
		case a.Packaged() == b.Packaged():
			return 0
		case a.Packaged():
			return -1
		default:
			return 1
		}
	})

	return proxies
}

// questions asks every question, a screen at a time, and folds each answer
// into the file.
func (s *setup) questions(ctx context.Context) error {
	if err := s.askOwner(ctx); err != nil {
		return err
	}

	apps, err := s.askApps(ctx)
	if err != nil {
		return err
	}

	if err := s.askProxy(ctx, apps); err != nil {
		return err
	}

	for _, r := range apps {
		if err := s.askRecipe(ctx, r); err != nil {
			return err
		}
	}

	return nil
}

// askOwner asks who the apps run as. The owner the file has comes first,
// then whoever ran sudo.
func (s *setup) askOwner(ctx context.Context) error {
	owners := s.owners()

	s.owner = s.app.sudoUser
	if len(owners) > 0 && !slices.Contains(owners, s.owner) {
		s.owner = owners[0]
	}

	err := s.ask.ask(ctx, question{
		title: "Which user should the apps run as?",
		help:  "The user has to be there already: brrito makes none.",
		text:  &s.owner,
		check: s.checkOwner,
	})
	if err != nil {
		return err
	}

	// Moving an app to another owner is a remove and an install, with the
	// config and data left behind in the first owner's home. That is more
	// than one answer should set off.
	if len(owners) > 0 && !slices.Contains(owners, s.owner) {
		return errors.Invalid("this machine has apps of %s, and brrito init moves no app to another owner: remove them first with brrito remove, or edit %s",
			strings.Join(owners, " and "), s.app.desired.Path())
	}

	return nil
}

// owners names the users the entries of the file run as, in its order.
func (s *setup) owners() []string {
	var owners []string

	for _, entry := range s.base.Instances {
		if entry.Owner != "" && !slices.Contains(owners, entry.Owner) {
			owners = append(owners, entry.Owner)
		}
	}

	return owners
}

func (s *setup) checkOwner(name string) error {
	user, err := s.app.machine.LookupUser(name)
	if errors.Is(err, host.ErrUserNotFound) {
		return errors.New("this machine has no user %s, and brrito makes none: add it first, as with adduser", name)
	}

	if err != nil {
		return errors.Wrap(err, "could not check the user")
	}

	if user.UID == 0 {
		return errors.New("apps do not run as root")
	}

	return nil
}

// askApps asks which apps the owner has, and returns the recipes of those
// checked. One that was checked and no longer is leaves the file, and the
// apply removes it.
func (s *setup) askApps(ctx context.Context) ([]*recipe.Recipe, error) {
	offered := s.offered()
	if len(offered) == 0 {
		return nil, nil
	}

	var names, descriptions, picks []string

	for _, r := range offered {
		names = append(names, r.Name)
		descriptions = append(descriptions, r.Description)

		if _, ok := s.file.Find(s.key(r)); ok {
			picks = append(picks, r.Name)
		}
	}

	q := question{title: "Which apps should " + s.owner + " have?", picks: &picks}

	for n, label := range labels(names, descriptions) {
		q.options = append(q.options, option{label: label, value: names[n]})
	}

	if len(picks) > 0 {
		q.help = "An app you uncheck is removed. Its config and data stay."
	}

	if err := s.ask.ask(ctx, q); err != nil {
		return nil, err
	}

	var chosen []*recipe.Recipe

	for _, r := range offered {
		if !slices.Contains(picks, r.Name) {
			s.file.Delete(s.key(r))

			continue
		}

		if err := s.list(r, nil); err != nil {
			return nil, err
		}

		chosen = append(chosen, r)
	}

	return chosen, nil
}

// offered returns the apps the owner can check or uncheck: every app that
// runs as a user, but one whose name an entry has that is not init's to
// change.
func (s *setup) offered() []*recipe.Recipe {
	var offered []*recipe.Recipe

	for _, r := range s.engine.Recipes() {
		if r.Machine() {
			continue
		}

		if entry, ok := s.named(r.Name); ok && !s.owns(entry, r) {
			continue
		}

		offered = append(offered, r)
	}

	return offered
}

// askProxy asks which proxy the apps go behind, if any, and for what the
// recipe of the one picked marks as asked. A machine has one proxy, so
// another one takes the place of the one that is there.
func (s *setup) askProxy(ctx context.Context, apps []*recipe.Recipe) error {
	// A proxy that is not init's to change stays, and no other goes
	// beside it.
	was := s.proxy
	if was != nil {
		if entry, _ := s.named(was.Name); !s.owns(entry, was) {
			return nil
		}
	}

	proxies := s.proxies()
	if len(proxies) == 0 {
		return nil
	}

	choice, err := s.pickProxy(ctx, proxies, apps)
	if err != nil {
		return err
	}

	s.proxy = nil

	if n := slices.IndexFunc(proxies, func(r *recipe.Recipe) bool { return r.Name == choice }); n >= 0 {
		s.proxy = proxies[n]
	}

	var carried map[string]string

	if was != nil && was != s.proxy {
		if s.proxy != nil {
			carried = s.carried(was, s.proxy)
		}

		s.file.Delete(s.key(was))
	}

	if s.proxy == nil {
		return nil
	}

	if err := s.list(s.proxy, carried); err != nil {
		return err
	}

	return s.askRecipe(ctx, s.proxy)
}

// pickProxy asks which of the proxies the apps go behind, and returns the
// name of the one picked, or noProxy. The proxy the machine has comes
// filled in. A new machine with an app that has a route is offered the
// first proxy, and a machine that has apps and no proxy said no before.
func (s *setup) pickProxy(ctx context.Context, proxies, apps []*recipe.Recipe) (string, error) {
	choice := noProxy

	switch {
	case s.proxy != nil:
		choice = s.proxy.Name
	case len(s.base.Instances) == 0 && slices.ContainsFunc(apps, func(app *recipe.Recipe) bool { return app.Route != nil }):
		choice = proxies[0].Name
	}

	q := question{
		title:  "Which proxy should the apps go behind?",
		help:   "A proxy serves every app under one address, each at /<app>/, with one login in front of them.",
		choice: &choice,
	}

	if s.proxy != nil {
		q.help += " Another one takes the place of " + s.proxy.Name + ", which is removed."
	}

	names := make([]string, 0, len(proxies)+1)
	descriptions := make([]string, 0, len(proxies)+1)

	for _, r := range proxies {
		names = append(names, r.Name)
		descriptions = append(descriptions, r.Description)
	}

	names = append(names, noProxy)
	descriptions = append(descriptions, "No proxy: each app answers on its own port")

	for n, label := range labels(names, descriptions) {
		q.options = append(q.options, option{label: label, value: names[n]})
	}

	if err := s.ask.ask(ctx, q); err != nil {
		return "", err
	}

	return choice, nil
}

// carried returns what the proxy that leaves was told, for the one that
// takes its place: the value of each input the two share, where it is not
// the next one's default. The questions for the next proxy then come
// filled in with the login's user, the domain and the email the machine
// has. The password is the instance's own, and the next proxy makes one.
func (s *setup) carried(from, to *recipe.Recipe) map[string]string {
	set := make(map[string]string)

	for name := range to.Inputs {
		if _, shared := from.Inputs[name]; !shared {
			continue
		}

		if value := s.answer(from, name).value; value != defaultOf(to, name) {
			set[name] = value
		}
	}

	return set
}

// answer is the value of one input or variant: what it was going into the
// question, and what came out.
type answer struct {
	name  string
	was   string
	value string
}

// askRecipe asks for what a recipe has to ask: the inputs it marks, and the
// variants that have more than one value. An answer goes into the entry
// when it differs from what the instance has, so an answer that only
// confirms a default pins nothing.
func (s *setup) askRecipe(ctx context.Context, r *recipe.Recipe) error {
	var (
		answers []*answer
		screen  []question
	)

	for _, name := range askedInputs(r) {
		a := s.answer(r, name)
		q := inputQuestion(r, name, &a.value)

		// The address is the certificate authority's to write to, and
		// without a domain there is no certificate.
		if r.Proxy != nil && name == recipe.ProxyEmailInput && slices.ContainsFunc(answers, isDomain) {
			if err := s.ask.ask(ctx, screen...); err != nil {
				return err
			}

			screen = nil

			if domain := answers[slices.IndexFunc(answers, isDomain)]; domain.value == "" {
				continue
			}
		}

		answers = append(answers, a)
		screen = append(screen, q)
	}

	for _, name := range askedVariants(r) {
		a := s.answer(r, name)

		answers = append(answers, a)
		screen = append(screen, variantQuestion(r, name, &a.value))
	}

	if len(screen) > 0 {
		if err := s.ask.ask(ctx, screen...); err != nil {
			return err
		}
	}

	set := make(map[string]string, len(answers))

	for _, a := range answers {
		if a.value != a.was {
			set[a.name] = a.value
		}
	}

	return s.list(r, set)
}

func isDomain(a *answer) bool {
	return a.name == recipe.ProxyDomainInput
}

// answer starts an answer at the value the instance has: what its entry
// sets, then what state records, then the recipe's default.
func (s *setup) answer(r *recipe.Recipe, name string) *answer {
	value := defaultOf(r, name)

	if instance, ok := s.recorded[s.key(r)]; ok && instance.Recipe == r.Name {
		if recorded, ok := instance.Inputs[name]; ok {
			value = recorded
		}

		if recorded, ok := instance.Variants[name]; ok {
			value = recorded
		}
	}

	if entry, ok := s.file.Find(s.key(r)); ok {
		if set, ok := entry.Set[name]; ok {
			value = set
		}
	}

	return &answer{name: name, was: value, value: value}
}

func defaultOf(r *recipe.Recipe, name string) string {
	if variant, ok := r.Variants[name]; ok {
		return variant.Default
	}

	value, _ := r.Inputs[name].DefaultString()

	return value
}

// askedInputs names the inputs a recipe marks as asked. A proxy's come in
// the order a person thinks of them: the login, the domain, then the email
// that goes with the domain. The rest go by name.
func askedInputs(r *recipe.Recipe) []string {
	var first, rest []string

	if r.Proxy != nil {
		first = []string{recipe.ProxyUserInput, recipe.ProxyDomainInput, recipe.ProxyEmailInput}
	}

	for _, name := range slices.Sorted(maps.Keys(r.Inputs)) {
		if r.Inputs[name].Ask && !slices.Contains(first, name) {
			rest = append(rest, name)
		}
	}

	first = slices.DeleteFunc(first, func(name string) bool { return !r.Inputs[name].Ask })

	return append(first, rest...)
}

// askedVariants names the variants that leave a choice.
func askedVariants(r *recipe.Recipe) []string {
	var names []string

	for _, name := range slices.Sorted(maps.Keys(r.Variants)) {
		if len(r.Variants[name].Values) > 1 {
			names = append(names, name)
		}
	}

	return names
}

func inputQuestion(r *recipe.Recipe, name string, value *string) question {
	input := r.Inputs[name]
	def, hasDefault := input.DefaultString()

	return question{
		title: questionTitle(r, name),
		help:  input.Description,
		text:  value,
		// An input whose default is empty can stay empty, and so can a port
		// with no default, which the engine picks.
		optional: def == "" && (hasDefault || input.Type == recipe.InputTypePort),
		check:    func(value string) error { return checkInput(r, name, value) },
	}
}

func variantQuestion(r *recipe.Recipe, name string, value *string) question {
	variant := r.Variants[name]

	q := question{title: questionTitle(r, name), help: variant.Description, choice: value}

	// The engine keeps an instance on a value the recipe dropped, so the
	// question offers it too. Without it, enter would pick the first value
	// the recipe has and move the instance.
	if *value != "" && !slices.Contains(variant.Values, *value) {
		q.options = append(q.options, option{label: *value + " (installed, no longer offered)", value: *value})
	}

	for _, value := range variant.Values {
		q.options = append(q.options, option{label: value, value: value})
	}

	return q
}

func questionTitle(r *recipe.Recipe, name string) string {
	return r.Name + ": " + strings.ReplaceAll(name, "_", " ")
}

// checkInput checks an answer where the form can, so that a typo is caught
// at the question. The plan that is shown before the apply runs the
// engine's checks on all of it.
func checkInput(r *recipe.Recipe, name, value string) error {
	if err := recipe.CheckValue(value); err != nil {
		return err //nolint:wrapcheck // The check words the refusal, which the form shows as it is.
	}

	if r.Proxy == nil {
		return nil
	}

	switch name {
	case recipe.ProxyUserInput:
		return proxy.CheckLoginUser(value) //nolint:wrapcheck // As above.
	case recipe.ProxyDomainInput:
		return proxy.CheckDomain(value) //nolint:wrapcheck // As above.
	case recipe.ProxyEmailInput:
		return proxy.CheckEmail(value) //nolint:wrapcheck // As above.
	}

	return nil
}

// key is the instance init changes for a recipe: the owner's, or the
// machine's for an app that has no owner, under the recipe's name.
func (s *setup) key(r *recipe.Recipe) state.Key {
	if r.Machine() {
		return state.Key{Name: r.Name}
	}

	return state.Key{Owner: s.owner, Name: r.Name}
}

// named returns the entry of the file that goes by a name. A name is used
// once on a machine, whoever owns the instance.
func (s *setup) named(name string) (desired.Instance, bool) {
	n := slices.IndexFunc(s.file.Instances, func(entry desired.Instance) bool { return entry.Key().Name == name })
	if n < 0 {
		return desired.Instance{}, false
	}

	return s.file.Instances[n], true
}

// owns reports whether an entry is init's to change: the instance key
// names, of that recipe, on a build the recipe pins. A build from a url
// takes --url and --sha256 to change, which brrito install has.
func (s *setup) owns(entry desired.Instance, r *recipe.Recipe) bool {
	return entry.Recipe == r.Name && entry.Key() == s.key(r) && entry.URL == ""
}

// list puts the recipe's instance into the file, or sets values on the
// entry it has, as brrito install does with its flags.
func (s *setup) list(r *recipe.Recipe, set map[string]string) error {
	key := s.key(r)

	if _, err := s.file.Ask(desired.Instance{Recipe: r.Name, Owner: key.Owner, Set: set}); err != nil {
		return errors.Wrap(err, "could not add instance to %s", s.app.desired.Path())
	}

	return nil
}

// kept names the entries init leaves as they are.
func (s *setup) kept() []state.Key {
	var kept []state.Key

	for _, entry := range s.file.Instances {
		r, err := s.engine.Recipe(entry.Recipe)
		if err != nil || !s.owns(entry, r) || (r.Machine() && r != s.proxy) {
			kept = append(kept, entry.Key())
		}
	}

	return kept
}

// show prints the file the answers make and what an apply of it would do.
// It returns the plans, and the instances the apply would remove.
func (s *setup) show(ctx context.Context) ([]*engine.Plan, []state.Key, error) {
	path := s.app.desired.Path()

	if err := s.file.Validate(); err != nil {
		return nil, nil, errors.MarkInvalid(errors.Wrap(err, "invalid %s", path))
	}

	if err := checkRecipes(s.engine, s.file, path); err != nil {
		return nil, nil, err
	}

	data, err := s.file.Encode()
	if err != nil {
		return nil, nil, errors.Wrap(err, "could not show %s", path)
	}

	s.out.line("%s:", path)
	s.out.line("")
	s.out.line("%s", strings.TrimSuffix(string(data), "\n"))
	s.out.line("")

	if kept := s.kept(); len(kept) > 0 {
		s.out.line("Kept as they are: %s", joinKeys(kept))
		s.out.line("")
	}

	s.out.line("An apply of it:")
	s.out.line("")

	plans, err := s.app.applyFile(ctx, s.out, s.engine, applying{file: s.file, name: path, dryRun: true})
	if err != nil {
		return nil, nil, err
	}

	statuses, err := s.engine.List(ctx)
	if err != nil {
		return nil, nil, err
	}

	return plans, unlisted(s.engine, s.file, statuses), nil
}

// settled reports whether the machine is as the answers say, file and all.
func (s *setup) settled(plans []*engine.Plan, removes []state.Key) bool {
	if s.made || !s.file.Equal(s.base) || len(removes) > 0 {
		return false
	}

	return !slices.ContainsFunc(plans, (*engine.Plan).Changes)
}

// confirm asks whether to apply. With an instance to remove the question
// names it, and an answer that only presses enter says no.
func (s *setup) confirm(ctx context.Context, removes []state.Key) (bool, error) {
	apply := len(removes) == 0

	q := question{title: "Apply?", yes: &apply}
	if len(removes) > 0 {
		q.title = "Apply, and remove " + joinKeys(removes) + "?"
		q.help = "A remove keeps the config and data of the app."
	}

	s.out.line("")

	err := s.ask.ask(ctx, q)

	return apply, err
}

// apply takes the lock, makes sure the file is the one the questions began
// with, and runs the apply brrito apply runs. That writes the file ahead of
// the installs, and leaves it there when one fails.
func (s *setup) apply(ctx context.Context) ([]*engine.Plan, error) {
	path := s.app.desired.Path()

	unlock, err := s.app.lockDesired(false)
	if err != nil {
		return nil, err
	}

	defer unlock()

	now, made, err := s.app.desiredFile(ctx, s.engine)
	if err != nil {
		return nil, err
	}

	if !now.Equal(s.base) {
		return nil, errors.New("%s changed while brrito init asked its questions, so nothing was applied: run brrito init again", path)
	}

	// The removes follow from state as well as from the file, and an apply
	// from the same file, such as a provisioning run, can install an
	// instance the answers leave out. It would go without the confirm
	// naming it.
	statuses, err := s.engine.List(ctx)
	if err != nil {
		return nil, err
	}

	if removes := unlisted(s.engine, s.file, statuses); !slices.Equal(removes, s.removes) {
		return nil, errors.New("the instances on this machine changed while brrito init asked its questions, so nothing was applied: run brrito init again")
	}

	// A file the answers leave as it was is not written, and keeps its
	// comments.
	return s.app.applyFile(ctx, s.out, s.engine, applying{
		file:  s.file,
		name:  path,
		write: made || !s.file.Equal(now),
		done:  applied,
	})
}

// summary says where each of the owner's apps is, and names the commands
// that print the secrets.
func (s *setup) summary(ctx context.Context, plans []*engine.Plan) {
	byKey := make(map[state.Key]*engine.Plan, len(plans))
	for _, plan := range plans {
		byKey[plan.Instance.Key] = plan
	}

	var (
		mine  []*engine.Plan
		front *engine.Plan
		lines []string
	)

	if s.proxy != nil {
		front = byKey[s.key(s.proxy)]
	}

	for _, entry := range s.file.Instances {
		r, err := s.engine.Recipe(entry.Recipe)
		if plan := byKey[entry.Key()]; err == nil && plan != nil && !r.Machine() && s.owns(entry, r) {
			mine = append(mine, plan)
		}
	}

	base := s.proxyURL(ctx, front)
	for _, plan := range mine {
		if line := where(plan, base); line != "" {
			lines = append(lines, line)
		}
	}

	if front != nil {
		lines = append(lines, front.Instance.Name+" asks for a login ahead of each app, as the user "+front.Instance.Inputs[recipe.ProxyUserInput])
		mine = append([]*engine.Plan{front}, mine...)
	}

	if len(lines) > 0 || slices.ContainsFunc(mine, func(plan *engine.Plan) bool { return len(plan.Secrets) > 0 }) {
		s.out.line("")
	}

	for _, line := range lines {
		s.out.line("%s", line)
	}

	for _, plan := range mine {
		secretHint(s.out, plan)
	}
}

// proxyURL is where the proxy answers: https under its domain, or else http
// at the machine's address. It is empty with no proxy, and on a machine
// whose address brrito cannot tell.
func (s *setup) proxyURL(ctx context.Context, front *engine.Plan) string {
	if front == nil {
		return ""
	}

	if domain := front.Instance.Inputs[recipe.ProxyDomainInput]; domain != "" {
		return "https://" + domain
	}

	address, err := s.app.machine.Address(ctx)
	if err != nil {
		return ""
	}

	// An IPv6 address goes into a URL between brackets.
	if strings.Contains(address, ":") {
		address = "[" + address + "]"
	}

	return "http://" + address
}

// where says how to reach an app: at its route behind the proxy, or else on
// its own port, which the health check names. It is empty for an app with
// neither.
func where(plan *engine.Plan, base string) string {
	name := plan.Instance.Name

	switch {
	case plan.Route != "" && base != "":
		return name + " is at " + base + plan.Route
	case plan.Route != "":
		return name + " is served at " + plan.Route
	}

	health, err := url.Parse(plan.Health)
	if err != nil || health.Host == "" {
		return ""
	}

	return name + " is at " + health.Scheme + "://" + health.Host + "/, on this machine"
}
