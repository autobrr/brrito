#!/bin/bash
# Finishes Jellyfin's setup wizard with the owner as its first user. Until
# the wizard is finished, Jellyfin lets anyone who reaches it sign in as its
# first user with no password, or set that user's password. Jellyfin has no
# config file to seed a user into, so this calls the wizard's API right
# after the first start, as the web UI would, and then makes sure no one
# else got in first: the owner signs in, is the one user, and has the one
# session and no API key beside it. Anything else fails the install, which
# takes the instance and its database away again.
#
# A wizard that is finished already is one the owner can sign in to, as an
# install over the config of an earlier instance is. If the owner cannot,
# someone else finished it, or the password was changed in Jellyfin: give
# that password as the secret then.
#
# The password and the token stay off the command line, which anyone on the
# machine can read: jq reads the password from its environment, and curl
# reads its request and its headers from pipes.
set -euo pipefail

url="http://127.0.0.1:${PORT}${BASE:-}"
token=""

# call <method> <path> [<jq program that makes the body>] asks Jellyfin, and
# sets code and body to its answer. The token goes along once there is one.
call() {
	local out data=() auth="MediaBrowser Client=\"brrito\", Device=\"brrito\", DeviceId=\"brrito-post-install\", Version=\"1\"${token:+, Token=\"$token\"}"
	[[ -n ${3:-} ]] && data=(--header 'Content-Type: application/json' --data-binary @-)

	out=$(if [[ -n ${3:-} ]]; then jq --null-input "$3"; fi |
		curl --silent --show-error --max-time 60 --request "$1" --write-out '\n%{http_code}' "${data[@]}" \
			--config <(printf 'header = "Authorization: %s"\n' "${auth//\"/\\\"}") "$url$2")
	code=${out##*$'\n'} body=${out%$'\n'*}
}

# want <status> <path> fails unless the last answer had the status.
want() {
	[[ $code == "$1" ]] || { echo "Jellyfin answered $url$2 with status $code" >&2 && exit 1; }
}

# Signs the owner in, and keeps the token.
sign_in() {
	# shellcheck disable=SC2016 # jq reads $ENV.
	call POST /Users/AuthenticateByName '{Username: $ENV.USERNAME, Pw: $ENV.PASSWORD}'
	if [[ $code == 401 ]]; then
		echo "the owner $USERNAME cannot sign in to Jellyfin with the password brrito has: someone else finished its setup wizard, or the password was changed in Jellyfin. Check the users under Dashboard > Users, and if the password is yours, give it to brrito as the secret webui_password" >&2
		exit 1
	fi
	want 200 /Users/AuthenticateByName
	token=$(jq --raw-output '.AccessToken // empty' <<<"$body")
	[[ $token =~ ^[0-9a-f]+$ ]] || { echo "Jellyfin signed the owner in with no token" >&2 && exit 1; }
}

# count <path> <jq program> prints how many the program counts in the answer.
count() {
	call GET "$1" && want 200 "$1"
	jq --raw-output "$2" <<<"$body"
}

call GET /System/Info/Public && want 200 /System/Info/Public
case $(jq --raw-output '.StartupWizardCompleted' <<<"$body" 2>/dev/null || true) in
true) sign_in && call POST /Sessions/Logout && want 204 /Sessions/Logout && exit 0 ;;
false) ;;
*) echo "Jellyfin's public system info at $url says nothing of its setup wizard" >&2 && exit 1 ;;
esac

# Jellyfin makes its first user, with no password, when it is first asked
# for it. It refuses with 403 to set the password of one that has one, which
# is the owner's if this ran before and did not get to the end.
call GET /Startup/User && want 200 /Startup/User
# shellcheck disable=SC2016 # jq reads $ENV.
call POST /Startup/User '{Name: $ENV.USERNAME, Password: $ENV.PASSWORD}'
if [[ $code == 403 ]]; then sign_in; else want 204 /Startup/User; fi
call POST /Startup/Complete && want 204 /Startup/Complete
[[ -n $token ]] || sign_in

# A session Jellyfin gave before the owner had a password outlives the
# wizard, and so does a user or an API key made with it.
# shellcheck disable=SC2016 # jq reads $ENV.
users=$(count /Users '[.[] | select((.Name | ascii_downcase) != ($ENV.USERNAME | ascii_downcase))] | length')
devices=$(count /Devices '[.Items[] | select(.Id != "brrito-post-install")] | length')
keys=$(count /Auth/Keys .TotalRecordCount)
if [[ $users$devices$keys != 000 ]]; then
	echo "someone reached Jellyfin before its first user had a password: it has $users other users, $devices other signed-in devices and $keys API keys" >&2
	exit 1
fi

call POST /Sessions/Logout && want 204 /Sessions/Logout
