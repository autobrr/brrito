#!/bin/sh
# Starts Jellyfin for one instance. brrito writes this file and puts it back
# when it changes: what is yours to edit is Jellyfin's own config beside it.
#
# Jellyfin takes the port it listens on, the address and its base URL from
# config/network.xml alone, and has no option or variable for them. So this
# sets the three in the file before each start and leaves the rest of it to
# Jellyfin, which writes the whole file when its network settings are saved:
# a change of a port or a proxy installed later then reaches an instance
# that is there already.
#
# Usage: brrito-start.sh <jellyfin> <web> <ffmpeg> <config> <host> <port> <base>/
set -eu

jellyfin=$1
web=$2
ffmpeg=$3
config=$4
host=$5
port=$6
# The base comes with a slash at its end, so that it is never nothing,
# which a unit cannot pass. Jellyfin reads / as no base, as it does nothing.
base=${7%/}

network="$config/config/network.xml"

# Jellyfin listens on every address when it finds no network interface
# with the one it is told, where another app would fail to start. It tells
# no one, so this takes the two addresses brrito checks health on.
case $host in
127.0.0.1 | 0.0.0.0) ;;
*)
	echo "brrito-start.sh: Jellyfin listens on 127.0.0.1 or on every address, 0.0.0.0, and not on '$host'" >&2
	exit 1
	;;
esac

# A value as XML text.
xml() {
	printf '%s' "$1" | sed -e 's/&/\&amp;/g' -e 's/</\&lt;/g' -e 's/>/\&gt;/g'
}

mkdir -p "$config/config"

# What brrito sets, as Jellyfin writes it.
set="$network.brrito"
{
	printf '  <BaseUrl>%s</BaseUrl>\n' "$(xml "$base")"
	printf '  <InternalHttpPort>%s</InternalHttpPort>\n' "$port"
	printf '  <LocalNetworkAddresses>\n    <string>%s</string>\n  </LocalNetworkAddresses>\n' "$(xml "$host")"
} >"$set"

# A file of Jellyfin's has the three taken out of it, and the ones above
# put in after its first element. One that has no such element is not
# Jellyfin's to read either, and is made again.
#
# The first file is made here as well. Jellyfin would look for other
# servers' clients on the network and answer them, which a seedbox has no
# use for. It hears the client's address from nginx, on 127.0.0.1, which
# it would take for every client's otherwise.
if [ -f "$network" ] && grep -q '<NetworkConfiguration[ >]' "$network"; then
	sed \
		-e '/<BaseUrl>.*<\/BaseUrl>/d' -e '/<BaseUrl *\/>/d' \
		-e '/<InternalHttpPort>.*<\/InternalHttpPort>/d' -e '/<InternalHttpPort *\/>/d' \
		-e '/<LocalNetworkAddresses>.*<\/LocalNetworkAddresses>/d' -e '/<LocalNetworkAddresses *\/>/d' \
		-e '/<LocalNetworkAddresses>/,/<\/LocalNetworkAddresses>/d' \
		-e "/<NetworkConfiguration[ >]/r $set" \
		"$network" >"$network.new"
else
	{
		echo '<?xml version="1.0" encoding="utf-8"?>'
		echo '<NetworkConfiguration xmlns:xsi="http://www.w3.org/2001/XMLSchema-instance" xmlns:xsd="http://www.w3.org/2001/XMLSchema">'
		cat "$set"
		echo '  <AutoDiscovery>false</AutoDiscovery>'
		echo '  <KnownProxies>'
		echo '    <string>127.0.0.1</string>'
		echo '  </KnownProxies>'
		echo '</NetworkConfiguration>'
	} >"$network.new"
fi

mv "$network.new" "$network"
rm -f "$set"

exec "$jellyfin" \
	--datadir "$config" \
	--configdir "$config/config" \
	--cachedir "$config/cache" \
	--logdir "$config/log" \
	--webdir "$web" \
	--ffmpeg "$ffmpeg"
