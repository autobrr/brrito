package proxy

// What brrito writes for testPHPRoute, whole. Both were run on a real nginx
// and a real Caddy with PHP-FPM behind them before they were kept here.
const (
	nginxPHPGolden = `# Written by brrito, which writes it again on every apply. A change made here is lost.

set $brrito_authorization $http_authorization;
if ($http_authorization ~* "^basic ") {
    set $brrito_authorization "";
}

location = /rutorrent {
    return 301 /rutorrent/$is_args$args;
}

location /rutorrent/ {
    auth_basic "brrito";
    auth_basic_user_file /etc/nginx/brrito/htpasswd;

    # How much an upload may hold is PHP's to say.
    client_max_body_size 0;

    alias /var/lib/brrito/instances/ze0s/rutorrent/current/files/www/;
    index index.php index.html;

    location ~ /\. {
        return 404;
    }

    location ~ ^/rutorrent/(?<brrito_script>.+\.php)\z {
        root /var/lib/brrito/instances/ze0s/rutorrent/current/files/www;
        try_files /$brrito_script =404;

        fastcgi_pass unix:/run/brrito-rutorrent/php.sock;

        fastcgi_param SCRIPT_FILENAME /var/lib/brrito/instances/ze0s/rutorrent/current/files/www/$brrito_script;
        fastcgi_param SCRIPT_NAME /rutorrent/$brrito_script;
        fastcgi_param DOCUMENT_URI /rutorrent/$brrito_script;
        fastcgi_param DOCUMENT_ROOT /var/lib/brrito/instances/ze0s/rutorrent/current/files/www;
        fastcgi_param REQUEST_URI $request_uri;
        fastcgi_param QUERY_STRING $query_string;
        fastcgi_param REQUEST_METHOD $request_method;
        fastcgi_param CONTENT_TYPE $content_type;
        fastcgi_param CONTENT_LENGTH $content_length;
        fastcgi_param SERVER_PROTOCOL $server_protocol;
        fastcgi_param REQUEST_SCHEME $scheme;
        fastcgi_param HTTPS $https if_not_empty;
        fastcgi_param GATEWAY_INTERFACE CGI/1.1;
        fastcgi_param SERVER_SOFTWARE nginx;
        fastcgi_param REMOTE_ADDR $remote_addr;
        fastcgi_param REMOTE_PORT $remote_port;
        fastcgi_param SERVER_ADDR $server_addr;
        fastcgi_param SERVER_PORT $server_port;
        fastcgi_param SERVER_NAME $host;
        fastcgi_param REDIRECT_STATUS 200;
        fastcgi_param HTTP_PROXY "";
        fastcgi_param HTTP_X_REAL_IP $remote_addr;
        fastcgi_param HTTP_X_FORWARDED_FOR $proxy_add_x_forwarded_for;
        fastcgi_param HTTP_X_FORWARDED_HOST $http_host;
        fastcgi_param HTTP_X_FORWARDED_PROTO $scheme;

        # The login is the proxy's, and the app has no use for it.
        fastcgi_param HTTP_AUTHORIZATION "";

        # A script that sends a file or events sends them as they come, over
        # a connection that can stay quiet for a long time.
        fastcgi_buffering off;
        fastcgi_read_timeout 1h;
    }

    location ~* \.php$ {
        return 404;
    }
}

location = /rutorrent/conf {
    return 404;
}

location /rutorrent/conf/ {
    return 404;
}

location = /rutorrent/api {
    # The path is as the client wrote it, and not one that only reads
    # as this one once nginx has tidied it.
    if ($request_uri !~ "^/rutorrent/api(/|\?|$)") {
        return 404;
    }

    alias /var/lib/brrito/instances/ze0s/rutorrent/current/files/www/api;
}

location /rutorrent/api/ {
    # The path is as the client wrote it, and not one that only reads
    # as this one once nginx has tidied it.
    if ($request_uri !~ "^/rutorrent/api(/|\?|$)") {
        return 404;
    }

    # How much an upload may hold is PHP's to say.
    client_max_body_size 0;

    alias /var/lib/brrito/instances/ze0s/rutorrent/current/files/www/api/;
    index index.php index.html;

    location ~ /\. {
        return 404;
    }

    location ~ ^/rutorrent/(?<brrito_script>.+\.php)\z {
        # The path is as the client wrote it, and not one that only reads
        # as this one once nginx has tidied it.
        if ($request_uri !~ "^/rutorrent/api(/|\?|$)") {
            return 404;
        }

        root /var/lib/brrito/instances/ze0s/rutorrent/current/files/www;
        try_files /$brrito_script =404;

        fastcgi_pass unix:/run/brrito-rutorrent/php.sock;

        fastcgi_param SCRIPT_FILENAME /var/lib/brrito/instances/ze0s/rutorrent/current/files/www/$brrito_script;
        fastcgi_param SCRIPT_NAME /rutorrent/$brrito_script;
        fastcgi_param DOCUMENT_URI /rutorrent/$brrito_script;
        fastcgi_param DOCUMENT_ROOT /var/lib/brrito/instances/ze0s/rutorrent/current/files/www;
        fastcgi_param REQUEST_URI $request_uri;
        fastcgi_param QUERY_STRING $query_string;
        fastcgi_param REQUEST_METHOD $request_method;
        fastcgi_param CONTENT_TYPE $content_type;
        fastcgi_param CONTENT_LENGTH $content_length;
        fastcgi_param SERVER_PROTOCOL $server_protocol;
        fastcgi_param REQUEST_SCHEME $scheme;
        fastcgi_param HTTPS $https if_not_empty;
        fastcgi_param GATEWAY_INTERFACE CGI/1.1;
        fastcgi_param SERVER_SOFTWARE nginx;
        fastcgi_param REMOTE_ADDR $remote_addr;
        fastcgi_param REMOTE_PORT $remote_port;
        fastcgi_param SERVER_ADDR $server_addr;
        fastcgi_param SERVER_PORT $server_port;
        fastcgi_param SERVER_NAME $host;
        fastcgi_param REDIRECT_STATUS 200;
        fastcgi_param HTTP_PROXY "";
        fastcgi_param HTTP_X_REAL_IP $remote_addr;
        fastcgi_param HTTP_X_FORWARDED_FOR $proxy_add_x_forwarded_for;
        fastcgi_param HTTP_X_FORWARDED_HOST $http_host;
        fastcgi_param HTTP_X_FORWARDED_PROTO $scheme;

        # The proxy's login is kept from the app, and any other credentials
        # are for it.
        fastcgi_param HTTP_AUTHORIZATION $brrito_authorization;

        # A script that sends a file or events sends them as they come, over
        # a connection that can stay quiet for a long time.
        fastcgi_buffering off;
        fastcgi_read_timeout 1h;
    }

    location ~* \.php$ {
        return 404;
    }
}

location = /rutorrent/rss.php {
    # The path is as the client wrote it, and not one that only reads
    # as this one once nginx has tidied it.
    if ($request_uri !~ "^/rutorrent/rss\.php(/|\?|$)") {
        return 404;
    }

    root /var/lib/brrito/instances/ze0s/rutorrent/current/files/www;
    try_files /rss.php =404;

    fastcgi_pass unix:/run/brrito-rutorrent/php.sock;

    fastcgi_param SCRIPT_FILENAME /var/lib/brrito/instances/ze0s/rutorrent/current/files/www/rss.php;
    fastcgi_param SCRIPT_NAME /rutorrent/rss.php;
    fastcgi_param DOCUMENT_URI /rutorrent/rss.php;
    fastcgi_param DOCUMENT_ROOT /var/lib/brrito/instances/ze0s/rutorrent/current/files/www;
    fastcgi_param REQUEST_URI $request_uri;
    fastcgi_param QUERY_STRING $query_string;
    fastcgi_param REQUEST_METHOD $request_method;
    fastcgi_param CONTENT_TYPE $content_type;
    fastcgi_param CONTENT_LENGTH $content_length;
    fastcgi_param SERVER_PROTOCOL $server_protocol;
    fastcgi_param REQUEST_SCHEME $scheme;
    fastcgi_param HTTPS $https if_not_empty;
    fastcgi_param GATEWAY_INTERFACE CGI/1.1;
    fastcgi_param SERVER_SOFTWARE nginx;
    fastcgi_param REMOTE_ADDR $remote_addr;
    fastcgi_param REMOTE_PORT $remote_port;
    fastcgi_param SERVER_ADDR $server_addr;
    fastcgi_param SERVER_PORT $server_port;
    fastcgi_param SERVER_NAME $host;
    fastcgi_param REDIRECT_STATUS 200;
    fastcgi_param HTTP_PROXY "";
    fastcgi_param HTTP_X_REAL_IP $remote_addr;
    fastcgi_param HTTP_X_FORWARDED_FOR $proxy_add_x_forwarded_for;
    fastcgi_param HTTP_X_FORWARDED_HOST $http_host;
    fastcgi_param HTTP_X_FORWARDED_PROTO $scheme;

    # The proxy's login is kept from the app, and any other credentials
    # are for it.
    fastcgi_param HTTP_AUTHORIZATION $brrito_authorization;

    # A script that sends a file or events sends them as they come, over
    # a connection that can stay quiet for a long time.
    fastcgi_buffering off;
    fastcgi_read_timeout 1h;
}

location /rutorrent/rss.php/ {
    # The path is as the client wrote it, and not one that only reads
    # as this one once nginx has tidied it.
    if ($request_uri !~ "^/rutorrent/rss\.php(/|\?|$)") {
        return 404;
    }

    # How much an upload may hold is PHP's to say.
    client_max_body_size 0;

    alias /var/lib/brrito/instances/ze0s/rutorrent/current/files/www/rss.php/;
    index index.php index.html;

    location ~ /\. {
        return 404;
    }

    location ~ ^/rutorrent/(?<brrito_script>.+\.php)\z {
        # The path is as the client wrote it, and not one that only reads
        # as this one once nginx has tidied it.
        if ($request_uri !~ "^/rutorrent/rss\.php(/|\?|$)") {
            return 404;
        }

        root /var/lib/brrito/instances/ze0s/rutorrent/current/files/www;
        try_files /$brrito_script =404;

        fastcgi_pass unix:/run/brrito-rutorrent/php.sock;

        fastcgi_param SCRIPT_FILENAME /var/lib/brrito/instances/ze0s/rutorrent/current/files/www/$brrito_script;
        fastcgi_param SCRIPT_NAME /rutorrent/$brrito_script;
        fastcgi_param DOCUMENT_URI /rutorrent/$brrito_script;
        fastcgi_param DOCUMENT_ROOT /var/lib/brrito/instances/ze0s/rutorrent/current/files/www;
        fastcgi_param REQUEST_URI $request_uri;
        fastcgi_param QUERY_STRING $query_string;
        fastcgi_param REQUEST_METHOD $request_method;
        fastcgi_param CONTENT_TYPE $content_type;
        fastcgi_param CONTENT_LENGTH $content_length;
        fastcgi_param SERVER_PROTOCOL $server_protocol;
        fastcgi_param REQUEST_SCHEME $scheme;
        fastcgi_param HTTPS $https if_not_empty;
        fastcgi_param GATEWAY_INTERFACE CGI/1.1;
        fastcgi_param SERVER_SOFTWARE nginx;
        fastcgi_param REMOTE_ADDR $remote_addr;
        fastcgi_param REMOTE_PORT $remote_port;
        fastcgi_param SERVER_ADDR $server_addr;
        fastcgi_param SERVER_PORT $server_port;
        fastcgi_param SERVER_NAME $host;
        fastcgi_param REDIRECT_STATUS 200;
        fastcgi_param HTTP_PROXY "";
        fastcgi_param HTTP_X_REAL_IP $remote_addr;
        fastcgi_param HTTP_X_FORWARDED_FOR $proxy_add_x_forwarded_for;
        fastcgi_param HTTP_X_FORWARDED_HOST $http_host;
        fastcgi_param HTTP_X_FORWARDED_PROTO $scheme;

        # The proxy's login is kept from the app, and any other credentials
        # are for it.
        fastcgi_param HTTP_AUTHORIZATION $brrito_authorization;

        # A script that sends a file or events sends them as they come, over
        # a connection that can stay quiet for a long time.
        fastcgi_buffering off;
        fastcgi_read_timeout 1h;
    }

    location ~* \.php$ {
        return 404;
    }
}
`

	caddyPHPGolden = `# Written by brrito, which writes it again on every apply. A change made here is lost.

handle /rutorrent {
	route {
		import /etc/caddy/brrito/login
		redir * /rutorrent/{?query} 301
	}
}

handle /rutorrent/* {
	@denied path */.* /rutorrent/conf /rutorrent/conf/*
	handle @denied {
		respond 404
	}

	@skip0 path /rutorrent/api /rutorrent/api/*
	handle @skip0 {
		route {
			# The path is as the client wrote it, and not one that only reads
			# as this one once Caddy has tidied it.
			@asked0 vars_regexp {http.request.orig_uri} ^/rutorrent/api(/|\?|$)
			handle @asked0 {
				# A browser that holds the proxy's login sends it here too, and the
				# app has no use for it. Any other credentials are for the app.
				@basic header_regexp Authorization (?i)^basic\s
				request_header @basic -Authorization
				route {
					uri strip_prefix /rutorrent
					root * /var/lib/brrito/instances/ze0s/rutorrent/current/files/www

					@directory {
						not path */
						file {path}/index.php
					}
					redir @directory /rutorrent{path}/{?query} 301

					@index {
						path */
						file {path}index.php
					}
					rewrite @index {path}index.php

					@script {
						path_regexp \.php$
						not path_regexp (?is)\.php.
						file {path}
					}
					reverse_proxy @script unix//run/brrito-rutorrent/php.sock {
						header_up X-Real-IP {remote_host}
						transport fastcgi {
							split .php
							env SCRIPT_NAME /rutorrent{path}
							env DOCUMENT_URI /rutorrent{path}
							env REMOTE_USER ""
							# A script that sends a file or events can stay quiet for a long time.
							read_timeout 1h
						}
						# A script that sends a file or events sends them as they come.
						flush_interval -1
					}

					@php path_regexp (?i)\.php\s*$
					respond @php 404

					file_server {
						index index.html
					}
				}
			}

			respond 404
		}
	}

	@skip1 path /rutorrent/rss.php /rutorrent/rss.php/*
	handle @skip1 {
		route {
			# The path is as the client wrote it, and not one that only reads
			# as this one once Caddy has tidied it.
			@asked1 vars_regexp {http.request.orig_uri} ^/rutorrent/rss\.php(/|\?|$)
			handle @asked1 {
				# A browser that holds the proxy's login sends it here too, and the
				# app has no use for it. Any other credentials are for the app.
				@basic header_regexp Authorization (?i)^basic\s
				request_header @basic -Authorization
				route {
					uri strip_prefix /rutorrent
					root * /var/lib/brrito/instances/ze0s/rutorrent/current/files/www

					@directory {
						not path */
						file {path}/index.php
					}
					redir @directory /rutorrent{path}/{?query} 301

					@index {
						path */
						file {path}index.php
					}
					rewrite @index {path}index.php

					@script {
						path_regexp \.php$
						not path_regexp (?is)\.php.
						file {path}
					}
					reverse_proxy @script unix//run/brrito-rutorrent/php.sock {
						header_up X-Real-IP {remote_host}
						transport fastcgi {
							split .php
							env SCRIPT_NAME /rutorrent{path}
							env DOCUMENT_URI /rutorrent{path}
							env REMOTE_USER ""
							# A script that sends a file or events can stay quiet for a long time.
							read_timeout 1h
						}
						# A script that sends a file or events sends them as they come.
						flush_interval -1
					}

					@php path_regexp (?i)\.php\s*$
					respond @php 404

					file_server {
						index index.html
					}
				}
			}

			respond 404
		}
	}

	handle {
		route {
			import /etc/caddy/brrito/login
			# The login is the proxy's, and the app has no use for it.
			request_header -Authorization
			uri strip_prefix /rutorrent
			root * /var/lib/brrito/instances/ze0s/rutorrent/current/files/www

			@directory {
				not path */
				file {path}/index.php
			}
			redir @directory /rutorrent{path}/{?query} 301

			@index {
				path */
				file {path}index.php
			}
			rewrite @index {path}index.php

			@script {
				path_regexp \.php$
				not path_regexp (?is)\.php.
				file {path}
			}
			reverse_proxy @script unix//run/brrito-rutorrent/php.sock {
				header_up X-Real-IP {remote_host}
				transport fastcgi {
					split .php
					env SCRIPT_NAME /rutorrent{path}
					env DOCUMENT_URI /rutorrent{path}
					env REMOTE_USER ""
					# A script that sends a file or events can stay quiet for a long time.
					read_timeout 1h
				}
				# A script that sends a file or events sends them as they come.
				flush_interval -1
			}

			@php path_regexp (?i)\.php\s*$
			respond @php 404

			file_server {
				index index.html
			}
		}
	}
}
`
)
