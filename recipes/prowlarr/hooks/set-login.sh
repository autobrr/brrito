#!/bin/bash
# Sets the first user of Prowlarr's web UI, which Prowlarr takes only through
# its API. A user that is there already stays as it is, so an install over the
# config of an earlier one leaves a login changed in the web UI alone. The API
# saves the whole host config at once, and refuses one that lacks a field, so
# this reads the config and sends it back with the login.
#
# The key comes from config.xml, where a reset in the web UI puts a new one.
# It and the password stay off the command line, which anyone on the machine
# can read: curl reads the key from a pipe, and jq the password from its
# environment.
set -euo pipefail

url="http://127.0.0.1:${PORT}/api/v1/config/host"

# The key in config.xml, with the XML escapes undone: the ones bale writes,
# and the ones Prowlarr writes when it saves the file.
api_key() {
	sed --quiet 's:.*<ApiKey>\(.*\)</ApiKey>.*:\1:p' "$CONFIG" |
		sed 's/&#34;/"/g; s/&quot;/"/g; s/&#39;/'"'"'/g; s/&apos;/'"'"'/g; s/&lt;/</g; s/&gt;/>/g; s/&amp;/\&/g'
}

# A curl config line, quoted the way curl reads one.
key_header() {
	local key
	key=$(api_key)
	key=${key//\\/\\\\}
	printf 'header = "X-Api-Key: %s"\n' "${key//\"/\\\"}"
}

host_config=$(curl --fail --silent --show-error --max-time 60 --config <(key_header) "$url")

if jq --exit-status '(.username // "") != ""' <<<"$host_config" >/dev/null; then
	exit 0
fi

answer=$(
	jq '.authenticationMethod = "forms"
		| .username = $ENV.USERNAME
		| .password = $ENV.PASSWORD
		| .passwordConfirmation = $ENV.PASSWORD' <<<"$host_config" |
		curl --silent --show-error --max-time 60 --config <(key_header) \
			--request PUT --header 'Content-Type: application/json' --data-binary @- \
			--write-out '\n%{http_code}' "$url/1"
)

status=${answer##*$'\n'}
if [[ $status == 2?? ]]; then
	exit 0
fi

# Prowlarr names each field it refused, and the value it got, which can be
# the password. Only the names and the reasons go out.
jq --raw-output 'if type == "array" then .[] | objects | "\(.propertyName): \(.errorMessage)" else empty end' \
	<<<"${answer%$'\n'*}" >&2 2>/dev/null || true
echo "Prowlarr refused the login with status $status" >&2
exit 1
