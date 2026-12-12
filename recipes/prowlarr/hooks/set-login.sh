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

# The key in config.xml, with the XML escapes undone: the ones brrito writes,
# and the ones Prowlarr writes when it saves the file. Prowlarr rewrites the
# file in place around its start, so a read can find it empty for a moment.
api_key() {
	local key
	for _ in {1..50}; do
		key=$(sed --quiet 's:.*<ApiKey>\(.*\)</ApiKey>.*:\1:p' "$CONFIG" |
			sed 's/&#34;/"/g; s/&quot;/"/g; s/&#39;/'"'"'/g; s/&apos;/'"'"'/g; s/&lt;/</g; s/&gt;/>/g; s/&amp;/\&/g')
		if [[ -n $key ]]; then
			printf '%s\n' "$key"
			return
		fi
		sleep 0.1
	done
	echo "found no ApiKey in $CONFIG" >&2
	return 1
}

# A curl config line, quoted the way curl reads one.
key_header() {
	local key
	key=$(api_key)
	key=${key//\\/\\\\}
	printf 'header = "X-Api-Key: %s"\n' "${key//\"/\\\"}"
}

# The fields Prowlarr refused, by name and reason. It also sends the value it
# got, which can be the password, and that stays out.
refusals() {
	jq --raw-output 'if type == "array" then .[] | objects | "\(.propertyName): \(.errorMessage)" else empty end' 2>/dev/null || true
}

# A URL base set in the web UI moves the API, and Prowlarr redirects there.
# The answer ends with the URL it came from.
answer=$(curl --fail --silent --show-error --max-time 60 --location --config <(key_header) \
	--write-out '\n%{url_effective}' "$url")
host_config=${answer%$'\n'*}
url=${answer##*$'\n'}

# jq 1.6 counts no input as true.
if [[ -z $host_config ]] || ! jq --exit-status 'type == "object"' <<<"$host_config" >/dev/null 2>&1; then
	echo "Prowlarr answered $url with no host config" >&2
	exit 1
fi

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

refusals <<<"${answer%$'\n'*}" >&2
echo "Prowlarr refused the login with status $status" >&2
exit 1
