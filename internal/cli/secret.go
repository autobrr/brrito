package cli

import (
	"maps"
	"slices"
	"strings"

	"github.com/autobrr/bale/internal/state"
	"github.com/autobrr/bale/pkg/errors"

	"github.com/spf13/cobra"
)

func CommandSecret(a *app) *cobra.Command {
	var command = &cobra.Command{
		Use:   "secret <name> [secret]",
		Short: "Print the secrets an installed app keeps",
		Long: `Print the secrets an installed app keeps, such as the password of its web UI.

With the name of one secret it prints that value alone, for a script to read.`,
		Example: "  bale secret qbittorrent\n  bale secret qbittorrent webui_password\n  bale secret qbittorrent --output=json",
		Args:    cobra.RangeArgs(1, 2),
	}

	var output string

	addOutputFlag(command, &output)

	command.RunE = func(cmd *cobra.Command, args []string) error {
		out, err := newPrinter(cmd.OutOrStdout(), output)
		if err != nil {
			return err
		}

		e, err := a.engine()
		if err != nil {
			return err
		}

		key, err := e.Find(args[0])
		if err != nil {
			return err
		}

		secrets, err := e.Secrets(key)
		if err != nil {
			return err
		}

		if len(args) == 1 {
			return out.secrets(key, secrets)
		}

		name := args[1]

		value, ok := secrets[name]
		if !ok {
			return errors.New("instance %s keeps no secret '%s'%s", key, name, keeps(secrets))
		}

		if out.json {
			return out.value(secretsJSON{Owner: key.Owner, Name: key.Name, Secrets: map[string]string{name: value}})
		}

		out.line("%s", value)

		return nil
	}

	return command
}

// keeps names the secrets an instance does keep, for the end of an error.
func keeps(secrets map[string]string) string {
	if len(secrets) == 0 {
		return ", and none at all"
	}

	return ": it keeps " + strings.Join(slices.Sorted(maps.Keys(secrets)), ", ")
}

type secretsJSON struct {
	Owner   string            `json:"owner"`
	Name    string            `json:"name"`
	Secrets map[string]string `json:"secrets"`
}

// secrets writes each secret as name = value, in name order.
func (p *printer) secrets(key state.Key, secrets map[string]string) error {
	if p.json {
		// An instance without secrets has an empty object, not null.
		if secrets == nil {
			secrets = map[string]string{}
		}

		return p.value(secretsJSON{Owner: key.Owner, Name: key.Name, Secrets: secrets})
	}

	if len(secrets) == 0 {
		p.line("%s keeps no secrets", key)

		return nil
	}

	for _, name := range slices.Sorted(maps.Keys(secrets)) {
		p.line("%s = %s", name, secrets[name])
	}

	return nil
}
