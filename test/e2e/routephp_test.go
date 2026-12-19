//go:build e2e

package e2e

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// TestRoutePHP runs the engine's test of a PHP route as root on the machine
// under test, behind nginx. brrito ships no PHP app yet, so the test brings
// one in its own catalog, beside the proxies brrito ships: a tree of PHP
// files from a download, with the release's PHP-FPM under the instance's
// unit. It asks the real proxy for scripts, files, what the route keeps
// back, and paths that would run or read more on a proxy set up with less
// care.
func TestRoutePHP(t *testing.T) {
	uses(t, "nginx")
	t.Parallel()

	routePHP(t, "nginx")
}

// TestRoutePHPCaddy is TestRoutePHP behind Caddy.
func TestRoutePHPCaddy(t *testing.T) {
	uses(t, "caddy")
	t.Parallel()

	routePHP(t, "caddy")
}

func routePHP(t *testing.T, proxy string) {
	t.Helper()

	instance := launch(t)
	online(t, instance)

	suite := buildSuite(t, "github.com/autobrr/brrito/internal/engine")

	require.NoError(t, instance.PushFile(t.Context(), suite, engineSuitePath, 0o755))

	output := sh(t, instance, "BRRITO_TEST_ROUTE_PHP="+proxy+" "+engineSuitePath+" -test.run '^TestRoutePHP_Local$' -test.v")
	t.Log(output)
	ranOnMachine(t, output,
		"TestRoutePHP_Local/the_release_names_the_program",
		"TestRoutePHP_Local/a_script_runs_as_the_owner",
		"TestRoutePHP_Local/only_the_owner_and_the_proxy_reach_php",
		"TestRoutePHP_Local/a_file_is_sent_as_it_is",
		"TestRoutePHP_Local/nothing_else_runs_or_is_read",
		"TestRoutePHP_Local/the_login_is_in_front",
		"TestRoutePHP_Local/a_path_skips_the_login",
		"TestRoutePHP_Local/the_login_goes",
		"TestRoutePHP_Local/nothing_is_left_to_change",
		"TestRoutePHP_Local/the_route_goes_with_the_app",
	)
}
