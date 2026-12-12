package resource

import (
	"cmp"
	"context"
	"encoding/json/jsontext"
	"slices"
	"strings"
	"time"

	"github.com/autobrr/brrito/internal/host"
	"github.com/autobrr/brrito/pkg/errors"
)

const KindHook = "hook"

const (
	// hookPath is the PATH a hook gets. The rest of its environment is its
	// HOME, its locale and what the recipe declares.
	hookPath = "/usr/local/bin:/usr/bin:/bin"
	// hookLocale prints a non-ASCII secret in a script's trace as it is, and
	// so as output finds it. In the C locale bash quotes it as $'\303\244'.
	// A character the machine's C library does not know yet, such as an
	// emoji newer than it, still comes out that way and is not redacted.
	hookLocale = "C.UTF-8"
)

var (
	// jsonQuoted is a value as JSON quotes it, which jq prints. A secret
	// holds no control character for it to escape.
	jsonQuoted = strings.NewReplacer(`\`, `\\`, `"`, `\"`)
	// shellQuotes are the ways bash's trace quotes a word: within single
	// quotes, and as $'...', which bash 5.3 takes for a word with a line
	// break in it, such as a body jq made.
	shellQuotes = []*strings.Replacer{
		strings.NewReplacer("'", `'\''`),
		strings.NewReplacer(`\`, `\\`, "'", `\'`),
	}
)

// quotedForms are the ways a secret can show in a script's trace: as it is or
// quoted for JSON, each also quoted by bash.
func quotedForms(secret string) []string {
	forms := make([]string, 0, 2*(1+len(shellQuotes)))

	for _, form := range []string{secret, jsonQuoted.Replace(secret)} {
		forms = append(forms, form)

		for _, quote := range shellQuotes {
			forms = append(forms, quote.Replace(form))
		}
	}

	return forms
}

type commander interface {
	Run(ctx context.Context, cmd host.Command) (host.Result, error)
}

// maxHookOutput is the most of a failed script's stderr that its error
// carries: the end, where a script says what went wrong.
const maxHookOutput = 2048

// Hook is a script that a recipe runs against its app once per instance,
// such as one that sets the first user of the app's web UI through its API.
//
// What a hook changes is in the app's own data, so the machine has nothing to
// diff, undo or delete. State records that the hook ran, which is all that
// Diff goes by. A hook runs again when state lost the record: after a kill
// of brrito while the script runs or before state records it, and after a
// remove that keeps the app's data. So a script checks what the app has, and
// leaves what it finds there alone.
type Hook struct {
	Name string

	host commander
	HookScript
	// ran says state records the hook as run.
	ran bool
}

// HookScript is what a hook runs.
type HookScript struct {
	// Script runs with bash as User, with Env as KEY=value besides the HOME,
	// LC_ALL and PATH it gets, for at most Timeout.
	Script  string
	User    host.User
	Env     []string
	Timeout time.Duration
	// Secrets are values the script's stderr may hold, which never reach
	// its error.
	Secrets []string
}

// NewHook returns the hook name, which runs script.
func NewHook(h commander, name string, script HookScript, ran bool) *Hook {
	return &Hook{
		Name:       name,
		host:       h,
		HookScript: script,
		ran:        ran,
	}
}

// LoadHook builds a hook from what state recorded of it, which is that it
// ran. It has no script, so an apply never runs it.
func LoadHook(id string, _ jsontext.Value) (*Hook, error) {
	return &Hook{Name: id, ran: true}, nil
}

func (h *Hook) Kind() string {
	return KindHook
}

func (h *Hook) ID() string {
	return h.Name
}

// Attrs is empty. The environment holds secrets, which state keeps apart.
func (h *Hook) Attrs() (jsontext.Value, error) {
	return jsontext.Value("{}"), nil
}

func (h *Hook) Diff(_ context.Context) (Change, error) {
	if h.ran {
		return Change{Action: ActionNone}, nil
	}

	return Change{Action: ActionRun}, nil
}

// Apply runs the script. The end of its stderr goes into the error of a
// script that fails, without the secrets, and nothing it writes goes
// anywhere else.
func (h *Hook) Apply(ctx context.Context) error {
	if h.Script == "" {
		return errors.New("hook %s has no script to run", h.Name)
	}

	run, cancel := context.WithTimeout(ctx, h.Timeout)
	defer cancel()

	env := append([]string{"HOME=" + h.User.Home, "LC_ALL=" + hookLocale, "PATH=" + hookPath}, h.Env...)

	// The script goes on the command line, which anyone on the machine can
	// read. It is the recipe's, and the secrets are in the environment.
	_, err := h.host.Run(run, host.Command{
		Name: "/bin/bash",
		Args: []string{"-c", h.Script, h.Name},
		Env:  env,
		Dir:  h.User.Home,
		User: h.User.Name,
	})

	// A killed script exits too, so its context says why first.
	switch {
	case err == nil:
		h.ran = true

		return nil
	case ctx.Err() != nil:
		return errors.Wrap(ctx.Err(), "hook %s was stopped", h.Name)
	case run.Err() != nil:
		return errors.New("hook %s did not finish within %s", h.Name, h.Timeout)
	}

	// The error of a command names it, which here is the whole script.
	if exitErr, ok := errors.AsType[*host.ExitError](err); ok {
		return errors.New("hook %s exited %d: %s", h.Name, exitErr.Result.ExitCode, h.output(exitErr.Result.Stderr))
	}

	return errors.Wrap(err, "could not run hook: %s", h.Name)
}

// output is what of a failed script's stderr goes into its error: the end of
// it, with every secret taken out in each of its quotedForms. The longest
// goes first, so one that holds another is taken out whole.
//
// What a script makes of a secret stays, such as the base64 of the login that
// curl -v prints in a basic auth header. A script prints neither.
func (h *Hook) output(stderr string) string {
	var secrets []string

	for _, secret := range h.Secrets {
		if secret != "" {
			secrets = append(secrets, quotedForms(secret)...)
		}
	}

	slices.SortFunc(secrets, func(a, b string) int { return cmp.Compare(len(b), len(a)) })

	out := strings.TrimSpace(stderr)

	for _, secret := range secrets {
		out = strings.ReplaceAll(out, secret, "[secret]")
	}

	if len(out) > maxHookOutput {
		out = "..." + strings.ToValidUTF8(out[len(out)-maxHookOutput:], "")
	}

	return out
}

func (h *Hook) Stays(_ bool) bool {
	return false
}

// Delete forgets the hook. What it changed went with the app's data.
func (h *Hook) Delete(_ context.Context, _ bool) error {
	return nil
}

// Snapshot has nothing to keep: a hook cannot be undone.
func (h *Hook) Snapshot(_ context.Context) (jsontext.Value, error) {
	return jsontext.Value("{}"), nil
}

func (h *Hook) Restore(_ context.Context, _ jsontext.Value) error {
	return nil
}
