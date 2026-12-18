package engine

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json/v2"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/autobrr/brrito/internal/catalog"
	"github.com/autobrr/brrito/internal/host"
	"github.com/autobrr/brrito/internal/recipe"
	"github.com/autobrr/brrito/internal/state"
	"github.com/autobrr/brrito/internal/store"
	"github.com/autobrr/brrito/recipes"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// envRoutePHP turns on the run of this file's test against the machine
// itself, as root, and names the proxy to run it behind: nginx or caddy. It
// installs that proxy and the release's PHP-FPM, makes a user, and writes
// to brrito's own directories, so it is for a machine made for the test.
const envRoutePHP = "BRRITO_TEST_ROUTE_PHP"

const (
	phpOwner    = "brrito-php"
	phpOther    = "brrito-other"
	phpUser     = "brrito"
	phpPassword = "route-php-e2e-password"
)

// phpRecipe is an app as a recipe with a PHP route has it: a tree of PHP
// files from a download, served by the proxy, and the release's PHP-FPM
// under the instance's own unit, as the owner. brrito ships no such app
// yet, so the test brings its own.
const phpRecipe = `
schema      = 1
name        = "phpdemo"
description = "A PHP app for the test of the PHP route"
homepage    = "https://example.com"

[release]
"debian-12"    = { php = "8.2" }
"debian-13"    = { php = "8.4" }
"ubuntu-22.04" = { php = "8.1" }
"ubuntu-24.04" = { php = "8.3" }
"ubuntu-26.04" = { php = "8.5" }

[apt.release]
"debian-12"    = ["php8.2-fpm"]
"debian-13"    = ["php8.4-fpm"]
"ubuntu-22.04" = ["php8.1-fpm"]
"ubuntu-24.04" = ["php8.3-fpm"]
"ubuntu-26.04" = ["php8.5-fpm"]

[source]
default = "prebuilt"

[source.prebuilt]
bins = ["phpdemo-fpm"]

[[dir]]
path = "{{config_dir}}"
perm = "0700"

[service]
exec   = "{{bin}}/phpdemo-fpm {{release.php}} {{files}}/fpm.conf"
notify = true

[service.env]
PHPDEMO_SOCKET = "{{php_socket}}"
PHPDEMO_PROXY  = "{{proxy_user}}"
PHPDEMO_LOG    = "{{config_dir}}/fpm.log"

[health]
socket = "{{php_socket}}"

[route]
skip_auth = ["/api"]

[route.php]
root = "{{files}}/www"
deny = ["/conf", "/uploads"]
`

// The lock pins a download nobody fetches: the test gives its own.
const phpLock = `
schema = 1

[[version]]
version = "1.0.0"

[[version.prebuilt]]
arch   = "amd64"
url    = "https://example.com/phpdemo.tar.gz"
sha256 = "1111111111111111111111111111111111111111111111111111111111111111"

[[version.prebuilt]]
arch   = "arm64"
url    = "https://example.com/phpdemo.tar.gz"
sha256 = "1111111111111111111111111111111111111111111111111111111111111111"
`

// phpServer prints what PHP was told of the request, for the test to read.
const phpServer = `<?php
header('Content-Type: application/json');
$told = [];
foreach (['SCRIPT_NAME', 'SCRIPT_FILENAME', 'REQUEST_URI', 'DOCUMENT_ROOT', 'PATH_INFO', 'HTTP_AUTHORIZATION', 'PHP_AUTH_USER', 'REMOTE_USER', 'HTTP_PROXY', 'HTTP_X_FORWARDED_FOR', 'HTTP_X_FORWARDED_HOST', 'HTTP_X_FORWARDED_PROTO', 'HTTP_X_REAL_IP', 'QUERY_STRING'] as $name) {
    $told[$name] = $_SERVER[$name] ?? '';
}
$told['user'] = posix_getpwuid(posix_geteuid())['name'];
$told['body'] = file_get_contents('php://input');
echo json_encode($told);
`

// phpFiles is the download: PHP-FPM's start and config beside the tree the
// proxy serves, and files outside that tree which no path may reach.
//
// PHP-FPM runs a file of any name here, where it comes set to refuse one
// that does not end in .php. What the route keeps from running is then the
// proxy's doing alone, as the route promises.
var phpFiles = map[string]string{
	// The program's name carries PHP's version, which the recipe passes.
	"phpdemo-fpm": "#!/bin/sh\nexec \"/usr/sbin/php-fpm$1\" --nodaemonize --fpm-config \"$2\"\n",
	"fpm.conf": `[global]
error_log = ${PHPDEMO_LOG}

[www]
listen = ${PHPDEMO_SOCKET}
listen.mode = 0600
listen.acl_users = ${PHPDEMO_PROXY}
security.limit_extensions =
pm = static
pm.max_children = 2
`,
	"outside.txt": "outside the tree\n",
	"outside.php": "<?php echo 'ran outside the tree';\n",

	"www/index.php":          "<?php echo 'index ran';\n",
	"www/server.php":         phpServer,
	"www/static.txt":         "a static file\n",
	"www/docs/index.html":    "an index page\n",
	"www/app/index.php":      "<?php echo 'app index ran';\n",
	"www/photo.jpg":          "<?php echo 'a picture ran';\n",
	"www/photo.php.jpg":      "<?php echo 'a picture ran';\n",
	"www/UPPER.PHP":          "<?php echo 'upper case ran';\n",
	"www/page.phtml":         "<?php echo 'phtml ran';\n",
	"www/.env":               "a hidden file\n",
	"www/.git/config":        "a hidden directory\n",
	"www/conf/app.ini":       "the app's config\n",
	"www/conf/run.php":       "<?php echo 'config ran';\n",
	"www/uploads/shell.php":  "<?php echo 'an upload ran';\n",
	"www/uploads/note.txt":   "an upload\n",
	"www/api/server.php":     phpServer,
	"www/api/data.txt":       "api data\n",
	"www/api/photo.jpg":      "<?php echo 'an api picture ran';\n",
	"www/api/.token":         "a hidden file of the api\n",
	"www/old.php.d/page.php": "<?php echo 'nested ran';\n",
}

// phpDownload writes the download as a tarball and returns its path and
// sha256.
func phpDownload(t *testing.T) (string, string) {
	t.Helper()

	var buf bytes.Buffer

	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)

	for _, name := range slices.Sorted(func(yield func(string) bool) {
		for name := range phpFiles {
			if !yield(name) {
				return
			}
		}
	}) {
		mode := int64(0o644)
		if name == "phpdemo-fpm" {
			mode = 0o755
		}

		require.NoError(t, tw.WriteHeader(&tar.Header{Name: name, Mode: mode, Size: int64(len(phpFiles[name])), Typeflag: tar.TypeReg}))

		_, err := tw.Write([]byte(phpFiles[name]))
		require.NoError(t, err)
	}

	require.NoError(t, tw.Close())
	require.NoError(t, gz.Close())

	// Root's own directory: a test's temporary one is under /tmp, which a
	// service may not see.
	path := "/root/phpdemo.tar.gz"
	require.NoError(t, os.WriteFile(path, buf.Bytes(), 0o600))

	sum := sha256.Sum256(buf.Bytes())

	return path, hex.EncodeToString(sum[:])
}

// phpCatalog is the proxies brrito ships, and the test's app beside them.
func phpCatalog(t *testing.T) *catalog.Catalog {
	t.Helper()

	files := fstest.MapFS{
		"phpdemo/recipe.toml":   {Data: []byte(phpRecipe)},
		"phpdemo/versions.lock": {Data: []byte(phpLock)},
	}

	for _, proxy := range []string{"nginx", "caddy"} {
		require.NoError(t, fs.WalkDir(recipes.FS, proxy, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}

			data, err := fs.ReadFile(recipes.FS, path)
			files[path] = &fstest.MapFile{Data: data}

			return err
		}))
	}

	c, err := catalog.NewCatalog(files)
	require.NoError(t, err)

	return c
}

// phpProxy returns the recipe of the proxy the test runs behind.
func phpProxy(t *testing.T, e *Engine, name string) *recipe.Recipe {
	t.Helper()

	r, err := e.recipes.FindByName(name)
	require.NoError(t, err)

	return r
}

// phpAsk sends one request to the proxy on port 80 with its path as it is
// written here, which a client of Go's would tidy first, and returns the
// status and the body. login adds the proxy's login.
func phpAsk(t *testing.T, method, path string, login bool, headers ...string) (int, string) {
	t.Helper()

	code, body, _ := phpSend(t, method, path, login, headers...)

	return code, body
}

// phpSend is phpAsk with the headers of the answer.
func phpSend(t *testing.T, method, path string, login bool, headers ...string) (int, string, http.Header) {
	t.Helper()

	dialer := net.Dialer{Timeout: 10 * time.Second}

	conn, err := dialer.DialContext(t.Context(), "tcp", "127.0.0.1:80")
	require.NoError(t, err)

	defer conn.Close()

	require.NoError(t, conn.SetDeadline(time.Now().Add(30*time.Second)))

	body := ""
	if method == http.MethodPost {
		body = "posted"
	}

	if login {
		headers = append(headers, "Authorization: Basic "+base64.StdEncoding.EncodeToString([]byte(phpUser+":"+phpPassword)))
	}

	if body != "" {
		headers = append(headers, "Content-Type: text/plain", "Content-Length: 6")
	}

	lines := append([]string{method + " " + path + " HTTP/1.1", "Host: localhost", "Connection: close"}, headers...)

	_, err = conn.Write([]byte(strings.Join(lines, "\r\n") + "\r\n\r\n" + body))
	require.NoError(t, err)

	response, err := http.ReadResponse(bufio.NewReader(conn), nil)
	require.NoError(t, err, "%s %s", method, path)

	defer response.Body.Close()

	answer, err := io.ReadAll(response.Body)
	require.NoError(t, err)

	return response.StatusCode, string(answer), response.Header
}

// phpTold asks a script that prints what PHP was told of the request.
func phpTold(t *testing.T, method, path string, login bool, headers ...string) map[string]string {
	t.Helper()

	code, body := phpAsk(t, method, path, login, headers...)
	require.Equal(t, http.StatusOK, code, "%s: %s", path, body)

	told := map[string]string{}
	require.NoError(t, json.Unmarshal([]byte(body), &told), body)

	return told
}

// phpSettled waits until the proxy answers a path with a status. A proxy
// takes a new config in a while after brrito handed it over: nginx starts
// new workers, and the old ones answer what reaches them meanwhile.
func phpSettled(t *testing.T, path string, login bool, want int) {
	t.Helper()

	require.EventuallyWithT(t, func(c *assert.CollectT) {
		code, body := phpAsk(t, http.MethodGet, path, login)
		assert.Equal(c, want, code, "%s: %s", path, body)
	}, time.Minute, 200*time.Millisecond)
}

// A recipe with a PHP route is served by the machine's proxy as the route
// promises, on a real nginx or Caddy and the release's own PHP-FPM: scripts
// run as the owner under the base URL, files are sent as they are, and no
// path runs or reads what the route keeps back.
func TestRoutePHP_Local(t *testing.T) {
	proxy := os.Getenv(envRoutePHP)
	if proxy == "" {
		t.Skipf("set %s=nginx or caddy to install a proxy and PHP-FPM on this machine", envRoutePHP)
	}

	require.Contains(t, []string{"nginx", "caddy"}, proxy)
	require.Equal(t, 0, os.Geteuid(), "the test installs packages and units, as root")

	ctx := t.Context()
	h := host.NewLocal()

	if _, err := h.LookupUser(phpOwner); err != nil {
		out, err := exec.CommandContext(ctx, "useradd", "--create-home", phpOwner).CombinedOutput()
		require.NoError(t, err, "%s", out)
	}

	artifacts := store.NewStore(h, http.DefaultClient, "/opt/brrito/store", "/var/lib/brrito/cache")
	e := NewEngine(h, phpCatalog(t), state.NewRepo(h, "/var/lib/brrito"), artifacts)

	_, err := e.Install(ctx, Request{Recipe: proxy, Set: map[string]string{"user": phpUser}, Secrets: map[string]string{"password": phpPassword}})
	require.NoError(t, err)

	download, sum := phpDownload(t)
	app := Request{Recipe: "phpdemo", Owner: phpOwner, URL: download, SHA256: sum}
	key := state.Key{Owner: phpOwner, Name: "phpdemo"}

	_, err = e.Install(ctx, app)
	require.NoError(t, err)

	phpSettled(t, "/phpdemo/static.txt", true, http.StatusOK)

	link := filepath.Join("/var/lib/brrito/instances", phpOwner, "phpdemo", "current")

	t.Run("the_release_names_the_program", func(t *testing.T) {
		unit, err := os.ReadFile("/etc/systemd/system/brrito-phpdemo.service")
		require.NoError(t, err)

		assert.Regexp(t, `ExecStart=.*`+link+`/bin/phpdemo-fpm 8\.[1-5] `+link+`/files/fpm\.conf`, string(unit))
	})

	t.Run("a_script_runs_as_the_owner", func(t *testing.T) {
		code, body := phpAsk(t, http.MethodGet, "/phpdemo/", true)
		assert.Equal(t, http.StatusOK, code)
		assert.Equal(t, "index ran", body, "a directory answers with its index.php")

		code, body = phpAsk(t, http.MethodGet, "/phpdemo/app/", true)
		assert.Equal(t, http.StatusOK, code)
		assert.Equal(t, "app index ran", body)

		told := phpTold(t, http.MethodPost, "/phpdemo/server.php?a=1&b=2", true, "Proxy: http://127.0.0.1:1")
		assert.Equal(t, phpOwner, told["user"])
		assert.Equal(t, "posted", told["body"])
		assert.Equal(t, "a=1&b=2", told["QUERY_STRING"])

		// The app finds its base URL in what it is told of the path.
		assert.Equal(t, "/phpdemo/server.php", told["SCRIPT_NAME"])
		assert.Equal(t, "/phpdemo/server.php?a=1&b=2", told["REQUEST_URI"])
		assert.Equal(t, link+"/files/www/server.php", told["SCRIPT_FILENAME"])
		assert.Empty(t, told["PATH_INFO"])

		// The login is the proxy's, and PHP hears nothing of it.
		assert.Empty(t, told["HTTP_AUTHORIZATION"])
		assert.Empty(t, told["PHP_AUTH_USER"])
		assert.Empty(t, told["REMOTE_USER"])
		assert.Empty(t, told["HTTP_PROXY"], "a Proxy header would steer the requests PHP makes itself")

		// The address the proxy saw is the last, whatever the client claims.
		told = phpTold(t, http.MethodGet, "/phpdemo/server.php", true,
			"X-Forwarded-For: 192.0.2.1", "X-Real-IP: 192.0.2.1", "X-Forwarded-Host: example.org", "X-Forwarded-Proto: https")
		assert.Regexp(t, `(^|, )127\.0\.0\.1$`, told["HTTP_X_FORWARDED_FOR"])
		assert.Equal(t, "127.0.0.1", told["HTTP_X_REAL_IP"])
		assert.Equal(t, "localhost", told["HTTP_X_FORWARDED_HOST"])
		assert.Equal(t, "http", told["HTTP_X_FORWARDED_PROTO"])
	})

	// FastCGI has no login: whoever reaches PHP-FPM names the file it runs,
	// as the owner.
	t.Run("only_the_owner_and_the_proxy_reach_php", func(t *testing.T) {
		socket := "/run/brrito-phpdemo/php.sock"

		info, err := os.Stat(filepath.Dir(socket))
		require.NoError(t, err)
		assert.Equal(t, fs.FileMode(0o711), info.Mode().Perm())

		p, err := provider(phpProxy(t, e, proxy))
		require.NoError(t, err)

		if _, err := h.LookupUser(phpOther); err != nil {
			out, err := exec.CommandContext(ctx, "useradd", phpOther).CombinedOutput()
			require.NoError(t, err, "%s", out)
		}

		// A shell cannot open a socket as a file, and is told so only
		// after the kernel let the user write to it, which is what it
		// takes to connect.
		for user, opens := range map[string]bool{phpOwner: true, p.User(): true, phpOther: false, "nobody": false} {
			out, _ := exec.CommandContext(ctx, "runuser", "-u", user, "--", "sh", "-c", `: >>"$0"`, socket).CombinedOutput()

			if opens {
				assert.Contains(t, string(out), "No such device or address", user)
			} else {
				assert.Contains(t, string(out), "Permission denied", user)
			}
		}

		info, err = os.Stat(socket)
		require.NoError(t, err)
		assert.NotZero(t, info.Mode()&fs.ModeSocket)
	})

	t.Run("a_file_is_sent_as_it_is", func(t *testing.T) {
		code, body := phpAsk(t, http.MethodGet, "/phpdemo/static.txt", true)
		assert.Equal(t, http.StatusOK, code)
		assert.Equal(t, "a static file\n", body)

		code, body = phpAsk(t, http.MethodGet, "/phpdemo/docs/", true)
		assert.Equal(t, http.StatusOK, code)
		assert.Equal(t, "an index page\n", body)

		// A file that holds PHP under another name is a file.
		for _, path := range []string{"/phpdemo/photo.jpg", "/phpdemo/photo.php.jpg"} {
			code, body = phpAsk(t, http.MethodGet, path, true)
			assert.Equal(t, http.StatusOK, code, path)
			assert.Equal(t, "<?php echo 'a picture ran';\n", body, path)
		}

		// A directory asked for without its slash is sent on to it.
		for _, path := range []string{"/phpdemo", "/phpdemo/app"} {
			code, _, header := phpSend(t, http.MethodGet, path+"?a=1", true)
			assert.Equal(t, http.StatusMovedPermanently, code, path)
			assert.Equal(t, path+"/?a=1", header.Get("Location"), path)
		}

		// A path can start as the name of another host does, and what a
		// proxy sends a browser on to never does.
		for _, path := range []string{"//phpdemo/app", "//example.org/../phpdemo/app", "/%5cexample.org/../phpdemo/app", "/%2fexample.org/../phpdemo/app"} {
			_, _, header := phpSend(t, http.MethodGet, path, true)
			if location := header.Get("Location"); location != "" {
				assert.Regexp(t, `^/phpdemo/`, location, path)
			}
		}

		code, _ = phpAsk(t, http.MethodGet, "/phpdemo/missing.txt", true)
		assert.Equal(t, http.StatusNotFound, code)
	})

	// Each of these would run PHP that the route does not name, or read a
	// file it keeps back, on a proxy set up the way many guides have it.
	t.Run("nothing_else_runs_or_is_read", func(t *testing.T) {
		for _, path := range []string{
			// PHP's cgi.fix_pathinfo walks a path back to a file that is
			// there, and would run the picture.
			"/phpdemo/photo.jpg/x.php",
			"/phpdemo/photo.jpg/.php",
			"/phpdemo/photo.jpg%00.php",
			"/phpdemo/photo.jpg%0a.php",
			"/phpdemo/index.php%0a",
			"/phpdemo/photo.php.jpg/x.php",
			// No path info, and no index.php for a path that names no file.
			"/phpdemo/index.php/extra",
			"/phpdemo/server.php/extra.php",
			"/phpdemo/missing.php",
			"/phpdemo/missing/",
			// A name that only reads as PHP is neither run nor sent.
			"/phpdemo/UPPER.PHP",
			"/phpdemo/index.PHP",
			"/phpdemo/index.php%20",
			"/phpdemo/index.php.",
			// Hidden files.
			"/phpdemo/.env",
			"/phpdemo/%2eenv",
			"/phpdemo/.git/config",
			"/phpdemo/docs/../.env",
			"/phpdemo/api/.token",
			// What the route denies.
			"/phpdemo/conf",
			"/phpdemo/conf/",
			"/phpdemo/conf/app.ini",
			"/phpdemo/conf/run.php",
			"/phpdemo/docs/../conf/app.ini",
			"/phpdemo/docs/..%2fconf/app.ini",
			"/phpdemo/conf%2fapp.ini",
			"/phpdemo//conf/app.ini",
			"/phpdemo/./conf/app.ini",
			"/phpdemo/uploads/shell.php",
			"/phpdemo/uploads/note.txt",
			"/phpdemo/api/../uploads/shell.php",
			// What is outside the directory.
			"/phpdemo/../outside.txt",
			"/phpdemo/../outside.php",
			"/phpdemo/..%2foutside.txt",
			"/phpdemo/%2e%2e/outside.php",
			"/phpdemo/%2e%2e%2foutside.php",
			"/phpdemo/docs/../../outside.txt",
			"/phpdemo/..%2f..%2f..%2f..%2f..%2f..%2f..%2fetc/passwd",
			"/phpdemo/../fpm.conf",
			"/phpdemox/index.php",
		} {
			for _, login := range []bool{true, false} {
				code, body := phpAsk(t, http.MethodGet, path, login)
				assert.Contains(t, []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusNotFound}, code, "%s with login %t: %s", path, login, body)
				assert.NotContains(t, body, " ran", "%s with login %t", path, login)

				for _, kept := range []string{"outside the tree", "a hidden", "the app's config", "an upload", "root:", "listen ="} {
					assert.NotContains(t, body, kept, "%s with login %t", path, login)
				}

				if login {
					assert.NotEqual(t, http.StatusUnauthorized, code, path)
				}
			}
		}

		// A script in a directory whose name holds .php runs on nginx, and
		// is a 404 on Caddy, which splits a path at its first .php.
		code, body := phpAsk(t, http.MethodGet, "/phpdemo/old.php.d/page.php", true)
		if proxy == "caddy" {
			assert.Equal(t, http.StatusNotFound, code, body)
		} else {
			assert.Equal(t, "nested ran", body)
		}
	})

	t.Run("the_login_is_in_front", func(t *testing.T) {
		for _, path := range []string{"/phpdemo/", "/phpdemo/index.php", "/phpdemo/server.php", "/phpdemo/static.txt", "/phpdemo/missing.php", "/phpdemo/docs/"} {
			code, body := phpAsk(t, http.MethodGet, path, false)
			assert.Equal(t, http.StatusUnauthorized, code, "%s: %s", path, body)

			code, _ = phpAsk(t, http.MethodGet, path, false, "Authorization: Basic "+base64.StdEncoding.EncodeToString([]byte(phpUser+":wrong")))
			assert.Equal(t, http.StatusUnauthorized, code, path)
		}
	})

	t.Run("a_path_skips_the_login", func(t *testing.T) {
		told := phpTold(t, http.MethodGet, "/phpdemo/api/server.php", false, "Authorization: Bearer key-of-the-app")
		assert.Equal(t, "/phpdemo/api/server.php", told["SCRIPT_NAME"])
		assert.Equal(t, "Bearer key-of-the-app", told["HTTP_AUTHORIZATION"], "credentials that are not the proxy's are the app's")

		// A browser sends the proxy's login here too.
		told = phpTold(t, http.MethodGet, "/phpdemo/api/server.php", true)
		assert.Empty(t, told["HTTP_AUTHORIZATION"])
		assert.Empty(t, told["PHP_AUTH_USER"])

		code, body := phpAsk(t, http.MethodGet, "/phpdemo/api/data.txt", false)
		assert.Equal(t, http.StatusOK, code)
		assert.Equal(t, "api data\n", body)

		// A path that only reads as the api's once the proxy has tidied it
		// skips nothing, and one that leads out of it meets the login.
		for path, want := range map[string]int{
			"/phpdemo/x/..%2fapi/server.php":     http.StatusNotFound,
			"/phpdemo/api/../server.php":         http.StatusUnauthorized,
			"/phpdemo/api/..%2fserver.php":       http.StatusUnauthorized,
			"/phpdemo/api/%2e%2e/static.txt":     http.StatusUnauthorized,
			"/phpdemo/api/photo.jpg/x.php":       http.StatusNotFound,
			"/phpdemo/api/data.txt/x.php":        http.StatusNotFound,
			"/phpdemo/api/photo.jpg%0a.php":      http.StatusNotFound,
			"/phpdemo/api/server.php/x.php":      http.StatusNotFound,
			"/phpdemo/api/missing.php":           http.StatusNotFound,
			"/phpdemo/api/.token":                http.StatusNotFound,
			"/phpdemo/api/../conf/app.ini":       http.StatusNotFound,
			"/phpdemo/api/../../outside.txt":     http.StatusNotFound,
			"/phpdemo/api/..%2f..%2foutside.php": http.StatusNotFound,
		} {
			// A login a browser holds, right or wrong, changes nothing of
			// what a path without the login runs.
			for _, headers := range [][]string{nil, {"Authorization: Basic eDp5"}, {"Authorization: Bearer key-of-the-app"}} {
				code, body := phpAsk(t, http.MethodGet, path, false, headers...)
				if want == http.StatusNotFound {
					assert.Contains(t, []int{http.StatusBadRequest, http.StatusNotFound}, code, "%s %v: %s", path, headers, body)
					assert.NotContains(t, body, "File not found", "%s %v: PHP-FPM was asked", path, headers)
				} else {
					assert.Equal(t, want, code, "%s %v: %s", path, headers, body)
				}

				assert.NotContains(t, body, "SCRIPT_NAME", "%s %v", path, headers)
				assert.NotContains(t, body, " ran", "%s %v", path, headers)
			}
		}

		code, body = phpAsk(t, http.MethodGet, "/phpdemo/api/photo.jpg", false, "Authorization: Basic eDp5")
		assert.Equal(t, http.StatusOK, code)
		assert.Equal(t, "<?php echo 'an api picture ran';\n", body, "a file that holds PHP under another name is a file")
	})

	t.Run("the_login_goes", func(t *testing.T) {
		open := app
		open.Set = map[string]string{"basic_auth": "false"}

		_, err := e.Install(ctx, open)
		require.NoError(t, err)
		phpSettled(t, "/phpdemo/static.txt", false, http.StatusOK)

		// With no login of the proxy's, a login is the app's.
		told := phpTold(t, http.MethodGet, "/phpdemo/server.php", true)
		assert.Equal(t, phpUser, told["PHP_AUTH_USER"])

		code, _ := phpAsk(t, http.MethodGet, "/phpdemo/conf/app.ini", false)
		assert.Equal(t, http.StatusNotFound, code, "what the route denies stays denied")

		code, _ = phpAsk(t, http.MethodGet, "/phpdemo/photo.jpg/x.php", false)
		assert.Equal(t, http.StatusNotFound, code)

		closed := app
		closed.Set = map[string]string{"basic_auth": "true"}

		_, err = e.Install(ctx, closed)
		require.NoError(t, err)
		phpSettled(t, "/phpdemo/static.txt", false, http.StatusUnauthorized)

		code, _ = phpAsk(t, http.MethodGet, "/phpdemo/server.php", false)
		assert.Equal(t, http.StatusUnauthorized, code)
	})

	t.Run("nothing_is_left_to_change", func(t *testing.T) {
		plan, err := e.Doctor(ctx, key)
		require.NoError(t, err)
		assert.False(t, plan.Changes(), "%v", summary(plan))
	})

	t.Run("the_route_goes_with_the_app", func(t *testing.T) {
		require.NoError(t, e.Remove(ctx, key, true))
		phpSettled(t, "/phpdemo/static.txt", true, http.StatusNotFound)

		code, _ := phpAsk(t, http.MethodGet, "/phpdemo/", true)
		assert.Equal(t, http.StatusNotFound, code)
	})
}
