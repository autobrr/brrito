package proxy

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The files of nginx, by what they hold. The golden texts below are what
// brrito has written since before nginx was one provider among others.
func nginxRoute(r Route) (string, error) {
	file, err := Nginx{}.Route(r)

	return file.Content, err
}

func nginxRedirect(domain string) (string, error) {
	file, err := Nginx{}.Redirect(domain)

	return file.Content, err
}

func nginxLogins(user, hash string) (string, error) {
	file, err := Nginx{}.Logins(user, hash)

	return file.Content, err
}

// Where each file goes is part of what state records, so it stays too.
func TestNginxPaths(t *testing.T) {
	n := Nginx{}

	assert.Equal(t, "/etc/nginx/conf.d/brrito.conf", n.ServerPath())
	assert.Equal(t, "/etc/nginx/conf.d/brrito-tls.conf", n.TLSServer("chain", "key").Path)
	assert.Equal(t, []string{"/etc/nginx/brrito", "/etc/nginx/brrito/routes"}, n.Dirs())
	assert.Equal(t, "www-data", n.User())
	assert.Equal(t, "/usr/sbin/nginx -t -q", n.Check("/var/lib/brrito/instances/@machine/nginx/current/bin").String())

	link, parked := n.DefaultSite()
	assert.Equal(t, "/etc/nginx/sites-enabled/default", link)
	assert.Equal(t, "/etc/nginx/brrito/default-site", parked)

	logins, err := n.Logins("ze0s", testHash)
	require.NoError(t, err)
	assert.Equal(t, "/etc/nginx/brrito/htpasswd", logins.Path)

	redirect, err := n.Redirect("box.example.com")
	require.NoError(t, err)
	assert.Equal(t, "/etc/nginx/brrito/redirect/https.conf", redirect.Path)

	route, err := n.Route(Route{Instance: "autobrr", Port: "7474"})
	require.NoError(t, err)
	assert.Equal(t, "/etc/nginx/brrito/routes/autobrr.conf", route.Path)
	assert.Equal(t, route.Path, n.RoutePath("autobrr"))
}

func TestNginxServer(t *testing.T) {
	server, err := Nginx{}.Server(Site{})
	require.NoError(t, err)
	assert.Equal(t, "/etc/nginx/conf.d/brrito.conf", server.Path)

	assert.Equal(t, `# Written by brrito, which writes it again on every apply. A change made here is lost.

# An app that talks over a WebSocket asks for an upgrade, and the others get
# a connection that closes.
map $http_upgrade $brrito_connection {
    default upgrade;
    ""      close;
}

server {
    listen 80 default_server;
    listen [::]:80 default_server;
    server_name _;

    # A redirect names no host and no port, so it holds behind a tunnel or
    # another proxy, which nginx knows nothing of.
    absolute_redirect off;

    # A certificate authority asks here for the proof that this machine
    # answers for its name, and brrito puts the answer there while it asks
    # for a certificate.
    location ^~ /.well-known/acme-challenge/ {
        alias /var/lib/brrito/acme-challenge/;
        default_type text/plain;
    }

    # With a certificate, what sends every other request on to https. The
    # directory is there with a certificate alone.
    include /etc/nginx/brrito/redirect/*.conf;

    include /etc/nginx/brrito/routes/*.conf;

    location / {
        return 404;
    }
}
`, server.Content)

	// A domain changes nothing of it: the server on port 443 is another file.
	tls, err := Nginx{}.Server(Site{Domain: "box.example.com", Authority: "https://ca.example.com/dir", Redirect: true})
	require.NoError(t, err)
	assert.Equal(t, server, tls)
}

func TestNginxTLSServer(t *testing.T) {
	assert.Equal(t, `# Written by brrito, which writes it again on every apply. A change made here is lost.

server {
    listen 443 ssl default_server;
    listen [::]:443 ssl default_server;
    server_name _;

    ssl_certificate /var/lib/brrito/certificates/box.example.com/fullchain.pem;
    ssl_certificate_key /var/lib/brrito/certificates/box.example.com/privkey.pem;
    ssl_protocols TLSv1.2 TLSv1.3;

    absolute_redirect off;

    include /etc/nginx/brrito/routes/*.conf;

    location / {
        return 404;
    }
}
`, Nginx{}.TLSServer("/var/lib/brrito/certificates/box.example.com/fullchain.pem", "/var/lib/brrito/certificates/box.example.com/privkey.pem").Content)
}

func TestNginxRedirect(t *testing.T) {
	got, err := nginxRedirect("box.example.com")
	require.NoError(t, err)

	// The authority's question stays on port 80, where it asks it.
	assert.Equal(t, `# Written by brrito, which writes it again on every apply. A change made here is lost.

if ($uri !~ "^/\.well-known/acme-challenge/") {
    return 301 https://box.example.com$request_uri;
}
`, got)

	_, err = nginxRedirect("box.example.com$uri")
	require.ErrorContains(t, err, "invalid domain 'box.example.com$uri'")
}

func TestCheckDomain(t *testing.T) {
	for _, domain := range []string{
		"box.example.com",
		"a.io",
		"my-box.seed-box.example.com",
		"1.example.com",
		"xn--bcher-kva.example",
		strings.Repeat("a", 63) + ".example.com",
	} {
		assert.NoError(t, CheckDomain(domain), domain)
	}

	for _, domain := range []string{
		"",
		"localhost",
		"1.2.3.4",
		"::1",
		"*.example.com",
		"Box.example.com",
		"box.example.com.",
		".example.com",
		"box..example.com",
		"-box.example.com",
		"box-.example.com",
		"box.example.com;",
		"box.example.com/x",
		"box.example.com\n",
		"box example.com",
		"../etc",
		"box.example.c0m-",
		strings.Repeat("a", 64) + ".example.com",
		strings.Repeat("a.", 127) + "com",
	} {
		assert.ErrorContains(t, CheckDomain(domain), "invalid domain", "%q", domain)
	}
}

func TestCheckEmail(t *testing.T) {
	assert.NoError(t, CheckEmail("me@example.com"))

	// A name around the address would go to the authority as it is.
	for _, email := range []string{"", "me", "me@", "Me <me@example.com>", "me@example.com, you@example.com", " me@example.com"} {
		assert.ErrorContains(t, CheckEmail(email), "invalid email", "%q", email)
	}
}

func TestNginxRoute(t *testing.T) {
	got, err := nginxRoute(Route{Instance: "autobrr", Port: "7474", BasicAuth: true})
	require.NoError(t, err)

	assert.Equal(t, `# Written by brrito, which writes it again on every apply. A change made here is lost.

location /autobrr/ {
    auth_basic "brrito";
    auth_basic_user_file /etc/nginx/brrito/htpasswd;

    # The login is the proxy's, and the app has no use for it.
    proxy_set_header Authorization "";

    proxy_pass http://127.0.0.1:7474;
    proxy_http_version 1.1;

    # How much an upload may hold is the app's to say.
    client_max_body_size 0;

    proxy_set_header Host $http_host;
    proxy_set_header X-Real-IP $remote_addr;
    proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
    proxy_set_header X-Forwarded-Host $http_host;
    proxy_set_header X-Forwarded-Proto $scheme;

    proxy_set_header Upgrade $http_upgrade;
    proxy_set_header Connection $brrito_connection;

    # An app that streams events or logs sends them as they come, over a
    # connection that can stay quiet for a long time.
    proxy_buffering off;
    proxy_read_timeout 1h;
}
`, got)

	// Without the login the app's own stands alone, and gets the header a
	// client sends it.
	open, err := nginxRoute(Route{Instance: "qbittorrent-racing", Port: "8081"})
	require.NoError(t, err)

	assert.Contains(t, open, "location /qbittorrent-racing/ {\n    proxy_pass http://127.0.0.1:8081;\n")
	assert.NotContains(t, open, "auth_basic")
	assert.NotContains(t, open, "Authorization")

	// An app that answers at the root gets the path without its base URL.
	stripped, err := nginxRoute(Route{Instance: "autobrr", Port: "7474", BasicAuth: true, Strip: true})
	require.NoError(t, err)
	assert.Equal(t, strings.Replace(got, "proxy_pass http://127.0.0.1:7474;", "proxy_pass http://127.0.0.1:7474/;", 1), stripped)
	assert.NotEqual(t, got, stripped)

	assert.Equal(t, "/etc/nginx/brrito/routes/qbittorrent-racing.conf", Nginx{}.RoutePath("qbittorrent-racing"))
	assert.Equal(t, "/qbittorrent-racing", BaseURL("qbittorrent-racing"))
}

// A path that skips the login gets locations of its own, with all the route
// has but the login: one for the path, and one for what is under it.
func TestNginxRoute_SkipAuth(t *testing.T) {
	got, err := nginxRoute(Route{Instance: "sonarr", Port: "8989", BasicAuth: true, SkipAuth: []string{"/api", "/feed"}})
	require.NoError(t, err)

	whole, err := nginxRoute(Route{Instance: "sonarr", Port: "8989", BasicAuth: true})
	require.NoError(t, err)

	rest, ok := strings.CutPrefix(got, whole)
	require.True(t, ok, "the route itself is as it is without the paths")

	var want strings.Builder

	for _, path := range []string{"api", "feed"} {
		for _, location := range []string{"= /sonarr/" + path, "/sonarr/" + path + "/"} {
			want.WriteString("\nlocation " + location + ` {
    # The path is as the client wrote it, and not one that only reads
    # as this one once nginx has tidied it.
    if ($request_uri !~ "^/sonarr/` + path + `(/|\?|$)") {
        return 404;
    }

    # A browser that holds the proxy's login sends it here too, and the app
    # has no use for it. Any other credentials are for the app.
    set $brrito_authorization $http_authorization;
    if ($http_authorization ~* "^basic ") {
        set $brrito_authorization "";
    }
    proxy_set_header Authorization $brrito_authorization;

    proxy_pass http://127.0.0.1:8989;
` + nginxForward)
		}
	}

	assert.Equal(t, want.String(), rest)
	assert.Equal(t, 1, strings.Count(got, "auth_basic_user_file"))

	// An app that answers at the root gets each path without its base URL.
	// A dot in a name or a path stands for itself where nginx reads a
	// pattern.
	stripped, err := nginxRoute(Route{Instance: "app.2", Port: "8080", BasicAuth: true, Strip: true, SkipAuth: []string{"/api/v2.1"}})
	require.NoError(t, err)

	asked := `    # The path is as the client wrote it, and not one that only reads
    # as this one once nginx has tidied it.
    if ($request_uri !~ "^/app\.2/api/v2\.1(/|\?|$)") {
        return 404;
    }

`

	assert.Contains(t, stripped, "location /app.2/ {\n"+nginxLogin+"    proxy_pass http://127.0.0.1:8080/;\n")
	assert.Contains(t, stripped, "location = /app.2/api/v2.1 {\n"+asked+nginxNoLogin+"    proxy_pass http://127.0.0.1:8080/api/v2.1;\n")
	assert.Contains(t, stripped, "location /app.2/api/v2.1/ {\n"+asked+nginxNoLogin+"    proxy_pass http://127.0.0.1:8080/api/v2.1/;\n")

	// With no login on the route there is nothing to skip.
	open, err := nginxRoute(Route{Instance: "sonarr", Port: "8989", SkipAuth: []string{"/api"}})
	require.NoError(t, err)

	plain, err := nginxRoute(Route{Instance: "sonarr", Port: "8989"})
	require.NoError(t, err)
	assert.Equal(t, plain, open)
}

func TestNginxRoute_Errors(t *testing.T) {
	tests := []struct {
		name    string
		route   Route
		wantErr string
	}{
		{name: "no_name", route: Route{Port: "7474"}, wantErr: "instance name '' is not safe in a path"},
		{name: "a_path", route: Route{Instance: "a/b", Port: "7474"}, wantErr: "instance name 'a/b' is not safe in a path"},
		{name: "a_way_up", route: Route{Instance: "a..b", Port: "7474"}, wantErr: "is not safe in a path"},
		{name: "a_dot", route: Route{Instance: ".", Port: "7474"}, wantErr: "is not safe in a path"},
		{name: "a_brace", route: Route{Instance: "a{", Port: "7474"}, wantErr: "is not safe in a path"},
		{name: "a_space", route: Route{Instance: "a b", Port: "7474"}, wantErr: "is not safe in a path"},
		{name: "a_line", route: Route{Instance: "a\n", Port: "7474"}, wantErr: "is not safe in a path"},
		{name: "upper_case", route: Route{Instance: "Autobrr", Port: "7474"}, wantErr: "is not safe in a path"},
		{name: "no_port", route: Route{Instance: "autobrr"}, wantErr: "could not write route of autobrr: '' is no port"},
		{name: "port_zero", route: Route{Instance: "autobrr", Port: "0"}, wantErr: "'0' is no port"},
		{name: "port_too_high", route: Route{Instance: "autobrr", Port: "65536"}, wantErr: "'65536' is no port"},
		{name: "port_with_more", route: Route{Instance: "autobrr", Port: "7474; }"}, wantErr: "is no port"},
		{name: "port_with_a_zero_ahead", route: Route{Instance: "autobrr", Port: "07474"}, wantErr: "is no port"},
		{name: "port_with_a_sign", route: Route{Instance: "autobrr", Port: "+7474"}, wantErr: "is no port"},
		{name: "skip_with_a_slash_after", route: Route{Instance: "autobrr", Port: "7474", SkipAuth: []string{"/api/"}}, wantErr: "could not write route of autobrr: skip_auth path '/api/' must be a path such as /api"},
		{name: "skip_the_whole", route: Route{Instance: "autobrr", Port: "7474", SkipAuth: []string{"/"}}, wantErr: "skip_auth path '/' must be"},
		{name: "skip_a_way_up", route: Route{Instance: "autobrr", Port: "7474", SkipAuth: []string{"/api/../x"}}, wantErr: "skip_auth path '/api/../x' must be"},
		{name: "skip_a_dot", route: Route{Instance: "autobrr", Port: "7474", SkipAuth: []string{"/api/."}}, wantErr: "skip_auth path '/api/.' must be"},
		{name: "skip_a_brace", route: Route{Instance: "autobrr", Port: "7474", SkipAuth: []string{"/api {"}}, wantErr: "must be a path such as /api"},
		{name: "skip_a_line", route: Route{Instance: "autobrr", Port: "7474", SkipAuth: []string{"/api\n"}}, wantErr: "must be a path such as /api"},
		{name: "skip_twice", route: Route{Instance: "autobrr", Port: "7474", BasicAuth: true, SkipAuth: []string{"/api", "/api"}}, wantErr: "could not write route of autobrr: skip_auth lists '/api' twice"},
		{name: "skip_checked_with_no_login", route: Route{Instance: "autobrr", Port: "7474", SkipAuth: []string{"api"}}, wantErr: "skip_auth path 'api' must be"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := nginxRoute(tt.route)
			require.ErrorContains(t, err, tt.wantErr)
			assert.Empty(t, got)
		})
	}
}

// A real hash of "secret", from htpasswd -nbB.
const testHash = "$2y$05$bvIG6Nmid91Mu9RcmmWZfO5HJIMCT8riNW0hEp8f6/FuA2/mHZFpe"

func TestNginxLogins(t *testing.T) {
	got, err := nginxLogins("ze0s", testHash)
	require.NoError(t, err)
	assert.Equal(t, "ze0s:"+testHash+"\n", got)

	for _, user := range []string{"a", "ze0s@example.com", "first.last", "seed_box-2", strings.Repeat("u", 64)} {
		require.NoError(t, CheckLoginUser(user), user)
	}
}

func TestNginxLogins_Errors(t *testing.T) {
	for _, user := range []string{"", "a:b", "a b", "a\n", "-a", ".a", "a\tb", "é", strings.Repeat("u", 65)} {
		_, err := nginxLogins(user, testHash)
		require.ErrorContains(t, err, "for the proxy's login", "%q", user)
	}

	for _, hash := range []string{"", "secret", testHash + "\n", testHash + "x", testHash[:len(testHash)-1], "$1$" + testHash[3:], "x:" + testHash, strings.Replace(testHash, "/", ":", 1)} {
		_, err := nginxLogins("ze0s", hash)
		require.ErrorContains(t, err, "the password of ze0s is no bcrypt hash", "%q", hash)
	}
}
