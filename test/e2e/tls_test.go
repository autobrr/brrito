//go:build e2e

package e2e

import (
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/autobrr/brrito/internal/acme"
	"github.com/autobrr/brrito/internal/incus"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	tlsDomain = "brrito.test"
	tlsDir    = "/var/lib/brrito/certificates/" + tlsDomain
	tlsChain  = tlsDir + "/fullchain.pem"
	tlsKey    = tlsDir + "/privkey.pem"

	// The authority's root, which the certificates it gives lead up to.
	tlsRoot = "/pebble/root.pem"

	// tlsAuthority is the ACME directory of the authority on the machine.
	tlsAuthority = "acme_server=https://localhost:14000/dir"
)

// tlsSetup makes the machine its own certificate authority: Pebble, the
// ACME server Let's Encrypt tests its clients against. It asks port 80 of
// the machine for the proof, as Let's Encrypt asks from the internet.
//
// Pebble's own API is served over TLS, with a certificate from an authority
// made here, which the machine is told to trust. The name the tests use
// leads to the machine itself.
const tlsSetup = `
set -e
export DEBIAN_FRONTEND=noninteractive
apt-get update >/dev/null
apt-get install --yes ca-certificates curl openssl >/dev/null

arch=$(dpkg --print-architecture)
case $arch in
  amd64) sum=7e33cf3e426b67e9e647c44e8cc91683caa8ab331f7a99e5e27fcee291c4c7e2 ;;
  arm64) sum=1dc8fa9b1dd68529eb62fe685d3a40d5929cea8a17fefbff0940aed0901a1a47 ;;
  *) echo "no pebble for $arch" >&2; exit 1 ;;
esac

mkdir -p /pebble && cd /pebble
curl --fail --silent --show-error --location --retry 3 --output pebble.tar.gz \
  https://github.com/letsencrypt/pebble/releases/download/v2.10.3/pebble-linux-$arch.tar.gz
echo "$sum  pebble.tar.gz" | sha256sum --check --quiet
tar --extract --gzip --file pebble.tar.gz --strip-components 3 --no-same-owner
chmod 755 pebble

openssl req -x509 -newkey rsa:2048 -nodes -keyout ca.key -out ca.pem -days 2 -subj "/CN=brrito e2e" 2>/dev/null
openssl req -newkey rsa:2048 -nodes -keyout key.pem -out req.pem -subj "/CN=localhost" 2>/dev/null
printf 'subjectAltName=DNS:localhost,IP:127.0.0.1\n' >ext
openssl x509 -req -in req.pem -CA ca.pem -CAkey ca.key -CAcreateserial -out cert.pem -days 2 -extfile ext 2>/dev/null

cat >config.json <<'JSON'
{"pebble": {"listenAddress": "127.0.0.1:14000", "managementListenAddress": "127.0.0.1:15000", "certificate": "/pebble/cert.pem", "privateKey": "/pebble/key.pem", "httpPort": 80, "tlsPort": 443, "ocspResponderURL": "", "externalAccountBindingRequired": false, "retryAfter": {"authz": 1, "order": 1}}}
JSON

mkdir -p /usr/local/share/ca-certificates
cp ca.pem /usr/local/share/ca-certificates/brrito-e2e.crt
update-ca-certificates >/dev/null 2>&1

echo "127.0.0.1 ` + tlsDomain + `" >>/etc/hosts

` + tlsStart

// tlsStart starts Pebble and fetches its root, which it makes anew at each
// start, as it does its books: an account from before is none it knows.
//
// Pebble waits a while before it asks for a proof unless told otherwise, and
// refuses a share of the requests to see whether the client tries again.
const tlsStart = `
systemd-run --quiet --collect --unit pebble --setenv PEBBLE_VA_NOSLEEP=1 --setenv PEBBLE_WFE_NONCEREJECT=0 /pebble/pebble -config /pebble/config.json

mv --force ` + tlsRoot + ` /pebble/root.old 2>/dev/null || true

for try in $(seq 100); do
  if curl --silent --fail --output ` + tlsRoot + ` https://localhost:15000/roots/0; then break; fi
  sleep 0.1
done
test -s ` + tlsRoot + `
`

// tlsCode asks for a URL on the machine with curl and returns the status
// code, or 000 when the connection or the certificate fails.
func tlsCode(t *testing.T, instance *incus.Instance, args string) string {
	t.Helper()

	return sh(t, instance, "curl --silent --output /dev/null --write-out '%{http_code}' "+args+"; true")
}

// httpsGet asks nginx on port 443 for path under the domain, as routeGet
// asks port 80, and returns the status code and the body. It trusts the
// authority's root on top of the system's, since curl built on OpenSSL
// keeps its CA path beside --cacert, and the code is 0 when the connection
// or the certificate fails. A password from brrito is letters and digits.
func httpsGet(t *testing.T, instance *incus.Instance, path, user, password string) (int, string) {
	t.Helper()

	login := ""
	if user != "" {
		login = "--user '" + user + ":" + password + "' "
	}

	out := sh(t, instance, "curl --silent --cacert "+tlsRoot+" "+login+"--write-out '\\n%{http_code}' 'https://"+tlsDomain+path+"'; true")

	// A page with no body leaves the code alone.
	body, status, found := strings.CutLast(out, "\n")
	if !found {
		body, status = "", out
	}

	code, err := strconv.Atoi(status)
	require.NoError(t, err, "no status code from curl: %s", out)

	return code, body
}

// tlsSettled waits for the status code, which nginx gives once it has read
// a config that brrito wrote: a reload returns before that.
func tlsSettled(t *testing.T, instance *incus.Instance, args, want string) {
	t.Helper()

	var code string

	for range 40 {
		if code = tlsCode(t, instance, args); code == want {
			return
		}

		time.Sleep(250 * time.Millisecond)
	}

	assert.Equal(t, want, code, "curl %s", args)
}

// tlsSerial returns the serial number of the certificate nginx serves.
func tlsSerial(t *testing.T, instance *incus.Instance) string {
	t.Helper()

	return sh(t, instance, "echo | openssl s_client -connect "+tlsDomain+":443 -servername "+tlsDomain+" 2>/dev/null | openssl x509 -noout -serial")
}

// aged puts a certificate in place of the one on disk that is sixty-one
// days into its ninety: a third of its time is left, so it is due. nginx
// goes on serving the one it read before.
func aged(t *testing.T, instance *incus.Instance) {
	t.Helper()

	from := time.Now().Add(-61 * 24 * time.Hour)

	chain, key, err := acme.SelfSigned(tlsDomain, 100, from, from.Add(90*24*time.Hour))
	require.NoError(t, err)

	sh(t, instance, "cat >"+tlsChain+" <<'PEM'\n"+string(chain)+"PEM\ncat >"+tlsKey+" <<'PEM'\n"+string(key)+"PEM\n")
}

// TestTLS serves autobrr over https: nginx is given a domain, gets a
// certificate for it from an authority that asks port 80 for the proof,
// serves with it on port 443 and sends port 80 there. The timer's service
// renews a certificate that is due. The domain goes and comes back, and a
// purge leaves nothing.
func TestTLS(t *testing.T) {
	instance := launch(t)
	online(t, instance)

	sh(t, instance, "useradd --create-home --shell /bin/bash "+owner)
	sh(t, instance, tlsSetup)

	const liveness = "/autobrr/api/healthz/liveness"

	var login string

	step(t, "first_install_fails", func(t *testing.T) {
		// The authority cannot reach the name, so the install of nginx is
		// undone. The account brrito made with the authority is kept, and
		// the next try makes no other.
		for range 2 {
			res, err := instance.Exec(t.Context(), "brrito", "install", "nginx", "--set", "domain=other.test", "--set", tlsAuthority)
			require.Error(t, err, res.Stdout)
			assert.Equal(t, 1, res.ExitCode)
			assert.Contains(t, res.Stderr, "could not get a certificate for other.test")
		}

		assert.Equal(t, "[]", strings.TrimSpace(brrito(t, instance, "list", "--output=json")))
		assert.Equal(t, "600 700", sh(t, instance, "stat --format '%a' /var/lib/brrito/acme/account.json /var/lib/brrito/acme | xargs"))
		assert.Equal(t, "1", sh(t, instance, "journalctl --sync; journalctl --unit pebble --no-pager --output cat | grep --count 'accounts in memory'"))
		sh(t, instance, "test ! -e /var/lib/brrito/certificates && test ! -e /etc/nginx/conf.d/brrito.conf")
	})

	step(t, "http_alone", func(t *testing.T) {
		brrito(t, instance, "install", "autobrr", "--owner", owner)
		brrito(t, instance, "install", "nginx")
		brrito(t, instance, "apply")

		login = "--user brrito:" + proxyPassword(t, instance) + " "

		tlsSettled(t, instance, login+"http://"+tlsDomain+liveness, "200")
		assert.Equal(t, "000", tlsCode(t, instance, "--insecure https://"+tlsDomain+"/"), "nothing listens on port 443")
		assert.Equal(t, "404", tlsCode(t, instance, "http://"+tlsDomain+"/.well-known/acme-challenge/none"))
		sh(t, instance, "test ! -e /etc/systemd/system/brrito-renew.timer")

		assert.Equal(t, "no certificate is due\n", brrito(t, instance, "renew"))

		dry := brrito(t, instance, "install", "nginx", "--set", "domain="+tlsDomain, "--set", tlsAuthority, "--dry-run")
		assert.Equal(t, strings.Join([]string{
			"create certificate " + tlsDomain,
			"create proxy_file /etc/nginx/conf.d/brrito-tls.conf",
			"create dir /etc/nginx/brrito/redirect",
			"create proxy_file /etc/nginx/brrito/redirect/https.conf",
			"create timer brrito-renew.timer",
			"",
		}, "\n"), dry)
	})

	step(t, "refused", func(t *testing.T) {
		for _, tt := range []struct {
			set     string
			wantErr string
		}{
			{set: "domain=1.2.3.4", wantErr: "invalid domain '1.2.3.4'"},
			{set: "domain=*." + tlsDomain, wantErr: "invalid domain '*." + tlsDomain + "'"},
			{set: "domain=localhost", wantErr: "invalid domain 'localhost'"},
		} {
			res, err := instance.Exec(t.Context(), "brrito", "install", "nginx", "--set", tt.set, "--set", tlsAuthority)
			require.Error(t, err, "%s: %s", tt.set, res.Stdout)
			assert.Equal(t, 2, res.ExitCode, tt.set)
			assert.Contains(t, res.Stderr, tt.wantErr)
		}
	})

	step(t, "a_name_that_leads_elsewhere", func(t *testing.T) {
		// The authority cannot reach the name, and gives nothing. The
		// machine serves http as before, and nothing of the try is kept
		// but the account with the authority.
		res, err := instance.Exec(t.Context(), "brrito", "install", "nginx", "--set", "domain=other.test", "--set", tlsAuthority)
		require.Error(t, err, res.Stdout)
		assert.Equal(t, 1, res.ExitCode)
		assert.Contains(t, res.Stderr, "could not get a certificate for other.test")

		tlsSettled(t, instance, login+"http://"+tlsDomain+liveness, "200")
		assert.Empty(t, status(t, instance, "nginx").Inputs["domain"])
		assert.NotContains(t, sh(t, instance, "cat "+desiredPath), "other.test")
		assert.Empty(t, sh(t, instance, "find /var/lib/brrito/certificates /var/lib/brrito/acme-challenge -mindepth 1"))
		sh(t, instance, "test -s /var/lib/brrito/acme/account.json && test ! -e /etc/nginx/conf.d/brrito-tls.conf")
		assert.Equal(t, "nginx: ok\n"+owner+"/autobrr: ok\n", brrito(t, instance, "doctor"))
	})

	step(t, "domain", func(t *testing.T) {
		out := brrito(t, instance, "install", "nginx", "--set", "domain="+tlsDomain, "--set", tlsAuthority)
		assert.Contains(t, out, "create certificate "+tlsDomain+"\n")

		// The certificate is for the name and leads up to the authority's
		// root, which is none the machine trusts on its own.
		tlsSettled(t, instance, "--cacert "+tlsRoot+" "+login+"https://"+tlsDomain+liveness, "200")
		assert.Equal(t, "000", tlsCode(t, instance, login+"https://"+tlsDomain+liveness))
		assert.Equal(t, "401", tlsCode(t, instance, "--cacert "+tlsRoot+" https://"+tlsDomain+liveness), "the login is in front of https too")

		// Port 80 sends every request on under the name, whatever name it
		// was asked by, and still answers the authority itself.
		assert.Equal(t, "301 https://"+tlsDomain+"/autobrr/x?y=1",
			sh(t, instance, "curl --silent --output /dev/null --write-out '%{http_code} %{redirect_url}' 'http://"+tlsDomain+"/autobrr/x?y=1'"))
		assert.Equal(t, "https://"+tlsDomain+"/autobrr/",
			sh(t, instance, "curl --silent --output /dev/null --write-out '%{redirect_url}' http://127.0.0.1/autobrr/"))
		assert.Equal(t, "404", tlsCode(t, instance, "http://"+tlsDomain+"/.well-known/acme-challenge/none"))

		// A path that starts as the authority's and leads back out to an
		// app is sent on as any other.
		assert.Equal(t, "301", tlsCode(t, instance, "--path-as-is "+login+"http://"+tlsDomain+"/.well-known/acme-challenge/../../autobrr/"))

		// The key is root's alone, and the answer to the authority is gone.
		assert.Equal(t, "600 root", sh(t, instance, "stat --format '%a %U' "+tlsKey))
		assert.Equal(t, "700", sh(t, instance, "stat --format '%a' /var/lib/brrito/certificates"))
		assert.Empty(t, sh(t, instance, "ls -A /var/lib/brrito/acme-challenge"))

		// TLS 1.1 is off, whatever the nginx.conf of the release says. The
		// client is told to allow it, or it would refuse on its own.
		assert.Equal(t, "refused", sh(t, instance, "echo | openssl s_client -connect "+tlsDomain+":443 -tls1_1 -cipher DEFAULT@SECLEVEL=0 2>&1 | grep --quiet 'Cipher is (NONE)\\|alert\\|no protocols' && echo refused"))
		assert.Equal(t, "taken", sh(t, instance, "echo | openssl s_client -connect "+tlsDomain+":443 -tls1_2 2>&1 | grep --quiet 'Protocol.*TLSv1.2' && echo taken"))

		assert.Equal(t, "enabled active", sh(t, instance, "echo $(systemctl is-enabled brrito-renew.timer) $(systemctl is-active brrito-renew.timer)"))
		assert.Contains(t, sh(t, instance, "cat /etc/systemd/system/brrito-renew.service"), "ExecStart="+brritoPath+" renew")

		assert.Equal(t, tlsDomain, status(t, instance, "nginx").Inputs["domain"])
		assert.Contains(t, sh(t, instance, "cat "+desiredPath), "domain = '"+tlsDomain+"'")

		assert.Equal(t, "no certificate is due\n", brrito(t, instance, "renew"))
		assert.Regexp(t, `(?m)^nginx is up to date$`, brrito(t, instance, "apply"))
		assert.Equal(t, "nginx: ok\n"+owner+"/autobrr: ok\n", brrito(t, instance, "doctor"))
	})

	step(t, "renewed", func(t *testing.T) {
		before := tlsSerial(t, instance)
		started := sh(t, instance, "systemctl show --property ActiveEnterTimestampMonotonic --value "+nginxUnit)

		aged(t, instance)

		res, err := instance.Exec(t.Context(), "brrito", "doctor", "nginx")
		require.Error(t, err, res.Stdout)
		assert.Contains(t, res.Stdout, "valid: until ")

		// The timer's service is what renews it, as it is on the machine.
		sh(t, instance, "systemctl start brrito-renew.service")
		assert.Contains(t, sh(t, instance, "journalctl --sync; journalctl --unit brrito-renew.service --no-pager --output cat"), "the certificate of nginx is renewed")

		// nginx reads the next one without starting over.
		after := before

		for range 40 {
			if after = tlsSerial(t, instance); after != "" && after != before {
				break
			}

			time.Sleep(250 * time.Millisecond)
		}

		assert.NotEqual(t, before, after, "nginx serves the certificate it served before")
		assert.Equal(t, "200", tlsCode(t, instance, "--cacert "+tlsRoot+" "+login+"https://"+tlsDomain+liveness))
		assert.Equal(t, started, sh(t, instance, "systemctl show --property ActiveEnterTimestampMonotonic --value "+nginxUnit))

		assert.Equal(t, "no certificate is due\n", brrito(t, instance, "renew"))
		assert.Equal(t, "nginx: ok\n"+owner+"/autobrr: ok\n", brrito(t, instance, "doctor"))
	})

	step(t, "refused_config", func(t *testing.T) {
		// A config nginx refuses would keep it from reading the next
		// certificate, so the authority is not asked for one.
		aged(t, instance)
		sh(t, instance, "echo 'not a directive' >/etc/nginx/conf.d/broken.conf")

		before := sh(t, instance, "cat "+tlsChain)

		res, err := instance.Exec(t.Context(), "brrito", "renew")
		require.Error(t, err, res.Stdout)
		assert.Equal(t, 1, res.ExitCode)
		assert.Contains(t, res.Stderr, "nginx refuses its config")
		assert.Contains(t, res.Stderr, "broken.conf")
		assert.Equal(t, before, sh(t, instance, "cat "+tlsChain))

		sh(t, instance, "rm /etc/nginx/conf.d/broken.conf")
		assert.Contains(t, brrito(t, instance, "renew"), "the certificate of nginx is renewed\n")
		assert.Equal(t, "nginx: ok\n"+owner+"/autobrr: ok\n", brrito(t, instance, "doctor"))
	})

	step(t, "certificate_gone", func(t *testing.T) {
		// nginx refuses a config that names a certificate which is gone.
		// That is what a repair mends, so it asks the authority all the
		// same, and the same for a key that goes with another certificate.
		sh(t, instance, "mv "+tlsDir+" /root/gone")

		res, err := instance.Exec(t.Context(), "brrito", "doctor", "nginx")
		require.Error(t, err, res.Stdout)
		assert.Contains(t, res.Stdout, "certificate "+tlsDomain+" is missing")

		assert.Contains(t, brrito(t, instance, "repair", "nginx"), "create certificate "+tlsDomain+"\n")
		tlsSettled(t, instance, "--cacert "+tlsRoot+" "+login+"https://"+tlsDomain+liveness, "200")

		sh(t, instance, "cp /root/gone/privkey.pem "+tlsKey)
		assert.Contains(t, brrito(t, instance, "renew"), "the certificate of nginx is renewed\n")
		assert.Equal(t, "nginx: ok\n"+owner+"/autobrr: ok\n", brrito(t, instance, "doctor"))
		sh(t, instance, "nginx -t")
	})

	step(t, "redirect_off", func(t *testing.T) {
		out := brrito(t, instance, "install", "nginx", "--set", "https_redirect=false")
		assert.Contains(t, out, "delete proxy_file /etc/nginx/brrito/redirect/https.conf\n")

		tlsSettled(t, instance, login+"http://"+tlsDomain+liveness, "200")
		assert.Equal(t, "200", tlsCode(t, instance, "--cacert "+tlsRoot+" "+login+"https://"+tlsDomain+liveness))
	})

	step(t, "domain_off_and_on", func(t *testing.T) {
		// Without the domain https goes, and the certificate stays.
		brrito(t, instance, "install", "nginx", "--set", "domain=", "--set", "https_redirect=true")

		tlsSettled(t, instance, "--insecure https://"+tlsDomain+"/", "000")
		assert.Equal(t, "200", tlsCode(t, instance, login+"http://"+tlsDomain+liveness))
		sh(t, instance, "test -s "+tlsChain+" && test ! -e /etc/systemd/system/brrito-renew.timer && test ! -e /etc/systemd/system/brrito-renew.service")
		assert.Equal(t, "nginx: ok\n"+owner+"/autobrr: ok\n", brrito(t, instance, "doctor"))

		// It has its time ahead of it, so the domain comes back with an
		// authority that is down.
		sh(t, instance, "systemctl stop pebble")

		brrito(t, instance, "install", "nginx", "--set", "domain="+tlsDomain, "--set", tlsAuthority)
		tlsSettled(t, instance, "--cacert "+tlsRoot+" "+login+"https://"+tlsDomain+liveness, "200")
		assert.Equal(t, "301", tlsCode(t, instance, "http://"+tlsDomain+liveness))
	})

	step(t, "authority_started_over", func(t *testing.T) {
		// The authority no longer knows the account brrito kept. brrito makes
		// another with it, and gets the certificate.
		sh(t, instance, "set -e\n"+tlsStart)
		sh(t, instance, "mv "+tlsDir+" /root/gone2 && cp /var/lib/brrito/acme/account.json /root/account")

		assert.Contains(t, brrito(t, instance, "repair", "nginx"), "create certificate "+tlsDomain+"\n")
		tlsSettled(t, instance, "--cacert "+tlsRoot+" "+login+"https://"+tlsDomain+liveness, "200")
		sh(t, instance, "! cmp --silent /root/account /var/lib/brrito/acme/account.json")
	})

	step(t, "removed", func(t *testing.T) {
		// A remove keeps the certificate for the next install, and puts
		// the app back on its own port.
		assert.Contains(t, brrito(t, instance, "remove", "nginx"), "nginx is removed\n")
		sh(t, instance, "test -s "+tlsChain+" && test -s "+tlsKey)
		sh(t, instance, "test ! -e /etc/nginx/conf.d/brrito-tls.conf && test ! -e /etc/systemd/system/brrito-renew.timer && nginx -t")
		assertUp(t, instance, "autobrr")

		// A purge takes it, from an install that was given no domain too.
		brrito(t, instance, "install", "nginx")
		assert.Contains(t, brrito(t, instance, "remove", "nginx", "--purge"), "nginx is removed\n")

		assert.Empty(t, sh(t, instance, "ls -d /var/lib/brrito/certificates /var/lib/brrito/acme /var/lib/brrito/acme-challenge /etc/nginx/brrito 2>/dev/null; true"))
		assert.Empty(t, sh(t, instance, "ls /etc/systemd/system /var/lib/systemd/timers 2>/dev/null | grep brrito-renew; true"))
		sh(t, instance, "nginx -t")
	})
}
