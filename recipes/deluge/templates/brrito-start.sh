#!/bin/sh
# Starts Deluge for one instance. brrito writes this file and puts it back
# when it changes: what is yours to edit is Deluge's own config beside it.
#
# Deluge is two programs: deluged, the daemon that holds the torrents, and
# deluge-web, the web UI, which is a client of the daemon. An instance has
# one unit, or one container, so this starts both and ends both when either
# ends. The unit then starts them again together, and the web UI finds its
# daemon as it did at the first start.
#
# Usage: brrito-start.sh <bin> <config> <daemon port> <web port> <peer port> <base>
set -eu

bin=$1
config=$2
daemon_port=$3
web_port=$4
peer_port=$5
base=$6

daemon=""
console=""
web=""

# What the console says while this waits for the daemon, further down.
said="$config/brrito-start.out"

running() {
	kill -0 "$1" 2>/dev/null
}

# Ends what runs, waits for the daemon, which writes each torrent's state
# before it ends, and exits.
stop() {
	trap '' TERM INT
	# shellcheck disable=SC2086 # each is one PID, or nothing
	kill $console $web $daemon 2>/dev/null || true
	wait
	rm -f "$said"
	exit "$1"
}

# A stop reaches this script alone in a container, so it hands the signal
# on. systemd signals every process of a unit at once, the two programs
# with this script, and a Deluge that is told twice writes a traceback into
# the journal. So under systemd the programs get a few seconds to end on the
# signal they have before this hands it on, which it still does for a
# signal that was sent to this script alone.
# shellcheck disable=SC2329 # the trap below calls it
stopped() {
	trap '' TERM INT

	if [ -n "${INVOCATION_ID:-}" ]; then
		n=0
		while [ "$n" -lt 5 ] && { running "$daemon" || running "$web"; }; do
			sleep 1
			n=$((n + 1))
		done
	fi

	stop 0
}

trap 'stopped' TERM INT

# Deluge unpacks a plugin that is an egg before it loads it, into the
# owner's ~/.cache unless it is told a place. This one goes with the config
# directory when the instance is purged.
export PYTHON_EGG_CACHE="$config/.cache/Python-Eggs"

"$bin/deluged" --do-not-daemonize --config "$config" --port "$daemon_port" &
daemon=$!

# The daemon has no option for the port it takes peers on, so it is told
# over its own port, as its owner: the console reads the login from the auth
# file the daemon wrote. brrito gives the port on every start, as it gives
# the other two. The daemon's own port goes into its config as well, which
# would name the one before otherwise.
#
# The console exits 0 whether or not it reached the daemon, so what counts
# is that it says it set all three values. That answer is also how this
# knows the daemon is up, and the web UI starts after it: it connects once,
# at its start.
#
# The console waits for as long as whatever has the port says nothing, so
# it runs beside the look at the daemon, which may have found the port
# taken and ended.
until
	"$bin/deluge-console" --config "$config" --daemon 127.0.0.1 --port "$daemon_port" \
		"config --set random_port False; config --set listen_ports ($peer_port, $peer_port); config --set daemon_port $daemon_port" >"$said" 2>/dev/null &
	console=$!

	while running "$console"; do
		running "$daemon" || stop 1
		sleep 1 &
		wait $!
	done

	[ "$(grep -c 'successfully updated' "$said")" -eq 3 ]
do
	console=""
	running "$daemon" || stop 1
	sleep 1 &
	wait $!
done

console=""
rm -f "$said"

"$bin/deluge-web" --do-not-daemonize --config "$config" --interface 127.0.0.1 --port "$web_port" --base "$base" &
web=$!

# A shell waits for one child it names or for all of them, and not for
# whichever ends first, so it looks every two seconds.
while running "$daemon" && running "$web"; do
	sleep 2 &
	wait $!
done

stop 1
