//go:build e2e

package e2e

import (
	"crypto/sha1" //nolint:gosec // BitTorrent names a torrent by the SHA-1 of its info.
	"encoding/hex"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/autobrr/brrito/internal/incus"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	rutorrentUnitFile = "/etc/systemd/system/brrito-rutorrent.service"
	rutorrentConfig   = ownerHome + "/.config/rutorrent"
	rutorrentSocket   = "/run/brrito-rutorrent/php.sock"

	// rutorrentTorrent is where the test puts the torrent it adds, and
	// rutorrentAnswer where curl puts the body of an answer.
	rutorrentTorrent = "/tmp/brrito-e2e.torrent"
	rutorrentAnswer  = "/tmp/brrito-e2e-rutorrent"

	// rutorrentScript is a plugin whose script rTorrent runs on a schedule,
	// by the name ruTorrent gives it.
	rutorrentScript = "trafic" //nolint:misspell // The plugin's name.
)

// rutorrentProfile is where ruTorrent keeps its settings: with the rTorrent
// it drives, whose config directory is the owner's alone.
func rutorrentProfile(rtorrent string) string {
	return ownerHome + "/.config/" + rtorrent + "/rutorrent"
}

// testTorrent returns a torrent of one small file whose tracker is nowhere,
// and its info hash as rTorrent prints it.
func testTorrent() (hash string, content []byte) {
	word := func(text string) string { return strconv.Itoa(len(text)) + ":" + text }

	data := []byte("brrito's e2e torrent")
	piece := sha1.Sum(data) //nolint:gosec // See the import.

	info := "d" + word("length") + "i" + strconv.Itoa(len(data)) + "e" + word("name") + word("brrito-e2e.txt") +
		word("piece length") + "i16384e" + word("pieces") + word(string(piece[:])) + "e"
	sum := sha1.Sum([]byte(info)) //nolint:gosec // See the import.

	return strings.ToUpper(hex.EncodeToString(sum[:])), []byte("d" + word("announce") + word("http://127.0.0.1:9/announce") + word("info") + info + "e")
}

// rutorrentAsk asks the proxy for a path of ruTorrent, with the proxy's
// login when password is not empty, and returns the status code, where a
// redirect leads and the body. curl is on the machine: ruTorrent's recipe
// lists it. args are more words of curl's command line.
func rutorrentAsk(t *testing.T, instance *incus.Instance, password, path string, args ...string) (int, string, string) {
	t.Helper()

	if password != "" {
		args = append(args, "--user", "brrito:"+password)
	}

	out := sh(t, instance, "curl --silent --max-time 120 --output "+rutorrentAnswer+" --write-out '%{http_code} %{redirect_url}\\n' "+
		strings.Join(args, " ")+" 'http://localhost/rutorrent/"+path+"' && cat "+rutorrentAnswer)

	head, body, _ := strings.Cut(out, "\n")
	status, redirect, _ := strings.Cut(head, " ")

	code, err := strconv.Atoi(status)
	require.NoError(t, err, out)

	return code, redirect, body
}

// rutorrentBehind installs a proxy and ruTorrent for the rTorrent instance
// the owner has, asks ruTorrent through the proxy as a browser does, and
// removes both again.
//
// scripts says rTorrent has PHP where it runs, which one from an image has
// not: the plugins that have rTorrent run a script are then off.
func rutorrentBehind(t *testing.T, instance *incus.Instance, p proxied, rtorrent string, scripts bool) {
	t.Helper()

	r := shipped(t, "rutorrent")
	newest := r.Lock.Versions[0].Version

	release := sh(t, instance, `. /etc/os-release && echo "$ID-$VERSION_ID"`)
	php := r.Release[release]["php"]
	require.NotEmpty(t, php, "the recipe names no PHP for %s", release)

	fpm := "php" + php + "-fpm.service"
	profile := rutorrentProfile(rtorrent)
	install := []string{"install", "rutorrent", "--owner", owner, "--set", "rtorrent=" + rtorrent}

	brrito(t, instance, "install", p.name)
	password := p.password(t, instance)

	// With no login the route would hand rTorrent, and so a shell of the
	// owner's, to whoever reaches the proxy.
	res, err := runBrrito(t, instance, append(install, "--set", "basic_auth=false")...)
	require.Error(t, err)
	assert.Equal(t, 2, res.ExitCode)
	assert.Contains(t, res.Stderr, "recipe rutorrent has no login of its own, so basic_auth cannot be false")

	res, err = runBrrito(t, instance, "install", "rutorrent", "--owner", owner, "--set", "rtorrent=nothing-here")
	require.Error(t, err)
	assert.Equal(t, 2, res.ExitCode)
	assert.Contains(t, res.Stderr, "input 'rtorrent' names 'nothing-here', and "+owner+" has no instance of that name that provides rtorrent")

	sh(t, instance, "! test -e "+rutorrentUnitFile)

	out := brrito(t, instance, install...)
	assert.Contains(t, out, owner+"/rutorrent "+newest+" is installed\n")
	assert.Contains(t, out, "rutorrent is served at /rutorrent/\n")

	assertUp(t, instance, "rutorrent")
	assert.Equal(t, rtorrent, status(t, instance, "rutorrent").Inputs["rtorrent"])

	// The release's PHP-FPM runs under the instance's unit as the owner,
	// and the service its package starts for www-data is off.
	runsAs(t, instance, "php-fpm"+php, owner)
	assert.Equal(t, "disabled", sh(t, instance, "systemctl is-enabled "+fpm+"; true"))
	assert.Equal(t, "inactive", sh(t, instance, "systemctl is-active "+fpm+"; true"))

	// The proxy's login is in front of every page.
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		code, _, _ := rutorrentAsk(t, instance, "", "")
		assert.Equal(c, 401, code)
	}, 30*time.Second, 250*time.Millisecond, "the proxy never served ruTorrent's route")

	code, _, _ := rutorrentAsk(t, instance, "not-the-password", "")
	assert.Equal(t, 401, code)

	code, _, _ = rutorrentAsk(t, instance, "", "php/getplugins.php")
	assert.Equal(t, 401, code)

	code, _, body := rutorrentAsk(t, instance, password, "")
	assert.Equal(t, 200, code)
	assert.Contains(t, body, "js/webui.js")

	// The browser sends the login with a request another site makes, which
	// PHP refuses. A page of ruTorrent's own, and a client that is no
	// browser, are let through.
	for header, want := range map[string]int{
		"Sec-Fetch-Site: cross-site":   403,
		"Sec-Fetch-Site: same-site":    403,
		"Origin: https://example.com":  403,
		"Referer: https://example.com": 403,
		"Sec-Fetch-Site: same-origin":  200,
		"Sec-Fetch-Site: none":         200,
		"Origin: http://localhost":     200,
	} {
		code, _, _ = rutorrentAsk(t, instance, password, "php/getsettings.php", "--header", "'"+header+"'")
		assert.Equal(t, want, code, header)
	}

	// What is not for a browser answers as if it were not there: the
	// settings, where the profile would be, upstream's tests, and the
	// XML-RPC endpoint, which the recipe leaves off.
	for _, path := range []string{"conf/config.php", "conf/", "share/", "share/settings/", "tests/", "rpc2.php", "RPC2", "plugins/rpc/rpc.php", "plugins/httprpc/conf.php/x"} {
		code, _, _ = rutorrentAsk(t, instance, password, path)
		assert.Equal(t, 404, code, path)
	}

	// ruTorrent finds its rTorrent, and the profile it writes to.
	version := xmlrpc(t, instance, rtorrent, "system.client_version")

	code, _, body = rutorrentAsk(t, instance, password, "php/getplugins.php")
	assert.Equal(t, 200, code)
	assert.Contains(t, body, "theWebUI.systemInfo.rTorrent={started:true,")
	assert.Contains(t, body, "version:'"+version+"'")

	for _, complaint := range []string{"badUploadsPath", "badSettingsPath", "badTempPath"} {
		assert.NotContains(t, body, "noty(theUILang."+complaint, "ruTorrent cannot use its profile")
	}

	assert.Equal(t, owner+" 700", sh(t, instance, "stat --format='%U %a' "+profile))
	sh(t, instance, "test -d "+profile+"/settings && ! test -e /tmp/errors.log")

	// A torrent added through ruTorrent is in rTorrent, and in the list
	// ruTorrent shows.
	hash, torrent := testTorrent()

	local := filepath.Join(t.TempDir(), "e2e.torrent")
	require.NoError(t, os.WriteFile(local, torrent, 0o600))
	require.NoError(t, instance.PushFile(t.Context(), local, rutorrentTorrent, 0o644))

	code, _, body = rutorrentAsk(t, instance, password, "plugins/httprpc/action.php", "--data", "mode=list")
	assert.Equal(t, 200, code)
	assert.Contains(t, body, `"t":[]`)

	code, redirect, _ := rutorrentAsk(t, instance, password, "php/addtorrent.php", "--form", "'torrent_file[]=@"+rutorrentTorrent+"'", "--form", "torrents_start_stopped=1")
	assert.Equal(t, 302, code)
	assert.Contains(t, redirect, "result[]=Success")

	require.EventuallyWithT(t, func(c *assert.CollectT) {
		_, _, body := rutorrentAsk(t, instance, password, "plugins/httprpc/action.php", "--data", "mode=list")
		assert.Contains(c, body, `"`+hash+`":[`)
	}, 30*time.Second, time.Second, "ruTorrent never listed the torrent")

	assert.Equal(t, hash, xmlrpc(t, instance, rtorrent, "download_list"))
	assert.Equal(t, "brrito-e2e.txt", xmlrpc(t, instance, rtorrent, "d.name", hash))

	if scripts {
		// rTorrent runs the scripts of ruTorrent's plugins itself, in the
		// background as here. One finds ruTorrent's settings in rTorrent's
		// environment, calls rTorrent back and writes to the profile.
		root := sh(t, instance, "readlink --canonicalize /var/lib/brrito/instances/"+owner+"/rutorrent/current") + "/files/ruTorrent-" + newest
		done := profile + "/tmp/e2e-script"

		assert.Equal(t, profile, xmlrpc(t, instance, rtorrent, "execute.capture", "", "php", "-r", `echo $_ENV["RU_PROFILE_PATH"] ?? "not set";`))

		xmlrpc(t, instance, rtorrent, "execute.nothrow.bg", "", "sh", "-c", "php "+root+"/plugins/"+rutorrentScript+"/update.php; echo $? >"+done)

		require.EventuallyWithT(t, func(c *assert.CollectT) {
			res, err := instance.Exec(t.Context(), "cat", done)
			assert.NoError(c, err)
			assert.Equal(c, "0", strings.TrimSpace(res.Stdout))
		}, time.Minute, time.Second, "rTorrent never finished ruTorrent's script")

		assert.NotEmpty(t, sh(t, instance, "find "+profile+"/settings/"+rutorrentScript+" -type f"), "the script wrote nothing to the profile")
		sh(t, instance, "! test -e /tmp/errors.log")
	}

	xmlrpc(t, instance, rtorrent, "d.erase", hash)

	// PHP-FPM's socket lets the proxy in and no other user, who would be
	// in front of ruTorrent with no login.
	sh(t, instance, "id "+rtorrentOther+" >/dev/null 2>&1 || useradd --create-home "+rtorrentOther)

	res, err = instance.Exec(t.Context(), "runuser", "-u", rtorrentOther, "--", "curl", "--silent", "--unix-socket", rutorrentSocket, "http://localhost/")
	require.Error(t, err, "another user reached PHP-FPM: %s", res.Stdout)
	assert.Equal(t, 7, res.ExitCode, "curl could connect")

	assert.Equal(t, owner+" 700", sh(t, instance, "stat --format='%U %a' "+rutorrentConfig))

	// The rTorrent it drives stays while it does.
	res, err = runBrrito(t, instance, "remove", rtorrent)
	require.Error(t, err)
	assert.Equal(t, 2, res.ExitCode)
	assert.Contains(t, res.Stderr, owner+"/rutorrent uses "+owner+"/"+rtorrent)

	assert.Contains(t, brrito(t, instance, install...), "is up to date")
	brrito(t, instance, "doctor")

	// It leaves nothing of its own, and its profile stays with rTorrent
	// for the next ruTorrent.
	assert.Contains(t, brrito(t, instance, "remove", "rutorrent", "--purge"), owner+"/rutorrent is removed\n")

	sh(t, instance, "! test -e "+rutorrentUnitFile+" && ! test -e "+p.route("rutorrent")+" && ! test -e "+rutorrentConfig+" && ! test -e /run/brrito-rutorrent")
	sh(t, instance, "! test -e /var/lib/brrito/instances/"+owner+"/rutorrent")
	sh(t, instance, "! pgrep -x php-fpm"+php)
	sh(t, instance, "test -d "+profile+"/settings")

	assert.Contains(t, brrito(t, instance, "remove", p.name, "--purge"), p.name+" is removed\n")

	sh(t, instance, "rm -f "+rutorrentTorrent+" "+rutorrentAnswer)
}

// TestRutorrent puts ruTorrent in front of an rTorrent, behind nginx and
// then behind Caddy, and upgrades it. TestRecipe/prebuilt/rutorrent takes
// it through the steps every recipe goes through. rTorrent is from either
// source that compiles nothing: the builds repo's download, which runs the
// scripts of ruTorrent's plugins with the release's PHP, and swizzin's
// image, which has no PHP. TestRtorrentBuild does the same with the
// rTorrent it compiled.
func TestRutorrent(t *testing.T) {
	uses(t, "rutorrent", "rtorrent", "nginx", "caddy", machinePodman)
	t.Parallel()

	eachSource(t, testRutorrent)
}

func testRutorrent(t *testing.T, src source) {
	instance := src.machine(t)

	// Without an rTorrent of the owner's there is nothing to drive.
	res, err := runBrrito(t, instance, "install", "rutorrent", "--owner", owner)
	require.Error(t, err)
	assert.Equal(t, 2, res.ExitCode)
	assert.Contains(t, res.Stderr, "recipe rutorrent requires rtorrent, which nothing installed provides to "+owner+"/rutorrent: install rtorrent first")

	src.install(t, instance, "rtorrent", "--owner", owner)

	for _, p := range []proxied{behindNginx, behindCaddy} {
		step(t, p.name, func(t *testing.T) {
			rutorrentBehind(t, instance, p, "rtorrent", src != image)
		})
	}

	// From the version before the newest to the newest, which is another
	// directory in the store and so another root for PHP-FPM and the route.
	// No proxy is left by now: PHP-FPM listening is its health.
	step(t, "upgrade", func(t *testing.T) {
		r := shipped(t, "rutorrent")

		newest, previous, ok := pins(r, prebuilt)
		require.True(t, ok, "the lock has two versions of ruTorrent")

		key := owner + "/rutorrent"
		files := "readlink --canonicalize /var/lib/brrito/instances/" + key + "/current"

		brrito(t, instance, "install", "rutorrent", "--owner", owner, "--version", previous)
		assertUp(t, instance, "rutorrent")
		assert.Equal(t, previous, status(t, instance, "rutorrent").Version)
		sh(t, instance, "test -f $("+files+")/files/ruTorrent-"+previous+"/index.html")

		assert.Contains(t, brrito(t, instance, "upgrade", "rutorrent"), key+" is held from "+newest+" by its version in /etc/brrito/brrito.toml\n")

		brrito(t, instance, "install", "rutorrent", "--owner", owner, "--version", "latest")
		assert.Contains(t, brrito(t, instance, "upgrade", "rutorrent"), key+" is moved from "+previous+" to "+newest+"\n")

		assertUp(t, instance, "rutorrent")
		assert.Equal(t, newest, status(t, instance, "rutorrent").Version)
		sh(t, instance, "test -f $("+files+")/files/ruTorrent-"+newest+"/index.html")
		assert.Contains(t, sh(t, instance, "systemctl show --property=MainPID --value brrito-rutorrent.service | xargs ps -o args= -p"), "php-fpm")
		brrito(t, instance, "doctor")

		brrito(t, instance, "remove", "rutorrent", "--purge")
	})

	step(t, "remove", func(t *testing.T) {
		brrito(t, instance, "remove", "rtorrent", "--purge")

		src.leave(t, instance)

		assert.Equal(t, "[]", strings.TrimSpace(brrito(t, instance, "list", "--output=json")))
		assert.Empty(t, sh(t, instance, "systemctl list-units --all --no-legend 'brrito-*'"))
		sh(t, instance, "! test -e "+ownerHome+"/.config/rtorrent")
		sh(t, instance, "userdel --remove "+rtorrentOther)
	})
}
