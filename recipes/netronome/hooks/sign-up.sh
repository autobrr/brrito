#!/bin/bash
# Signs the owner up as netronome's one user, through the API its web UI signs
# up with. netronome's create-user command would do the same, but it is not on
# the machine when netronome runs in a container. A user that is there already
# stays as it is, so an install over the database of an earlier one leaves its
# login alone.
#
# The password stays off the command line, which anyone on the machine can
# read: jq reads it from its environment, and curl the request from a pipe.
set -euo pipefail

url="http://127.0.0.1:${PORT}${BASE_URL}/api/auth"

answer=$(curl --fail --silent --show-error --max-time 60 "$url/status")

# jq 1.6 counts no input as true.
if [[ -z $answer ]] || ! jq --exit-status 'type == "object" and has("hasUsers")' <<<"$answer" >/dev/null 2>&1; then
	echo "netronome answered $url/status with no registration status" >&2
	exit 1
fi

if jq --exit-status '.hasUsers == true' <<<"$answer" >/dev/null; then
	exit 0
fi

answer=$(
	jq --null-input '{username: $ENV.USERNAME, password: $ENV.PASSWORD}' |
		curl --silent --show-error --max-time 60 \
			--header 'Content-Type: application/json' --data-binary @- \
			--write-out '\n%{http_code}' "$url/register"
)

status=${answer##*$'\n'}
if [[ $status == 2?? ]]; then
	exit 0
fi

echo "netronome refused the owner's sign-up with status $status: ${answer%$'\n'*}" >&2
exit 1
