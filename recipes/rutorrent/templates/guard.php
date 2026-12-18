<?php
// brrito writes this file, and a change made here is undone by the next
// apply. PHP runs it ahead of every script of this ruTorrent instance.
//
// ruTorrent has no login. The proxy's is in the browser, which sends it
// along with a request another site makes: a page open in the same browser
// could add a torrent or change a setting. ruTorrent's own check is off in
// its config, which is not ours to change, and lets a GET through when on.
//
// So a request that says it comes from another site is refused. A browser
// says so in Sec-Fetch-Site. One too old for that names the page a request
// comes from in Origin or Referer. A client that is no browser sends none
// of them, has the login itself, and is let through.

(static function (): void {
    $site = $_SERVER['HTTP_SEC_FETCH_SITE'] ?? '';

    // none is an address typed in or a bookmark.
    $refused = $site !== '' && $site !== 'same-origin' && $site !== 'none';

    if ($site === '') {
        $from = $_SERVER['HTTP_ORIGIN'] ?? $_SERVER['HTTP_REFERER'] ?? '';

        if ($from !== '') {
            $host = parse_url($from, PHP_URL_HOST);
            $port = parse_url($from, PHP_URL_PORT);
            $named = is_string($host) ? $host . (is_int($port) ? ':' . $port : '') : '';

            $refused = strcasecmp($named, $_SERVER['HTTP_HOST'] ?? '') !== 0;
        }
    }

    if ($refused) {
        http_response_code(403);
        header('Content-Type: text/plain');
        exit("brrito: refused a request that another site made\n");
    }
})();
