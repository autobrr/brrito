#!/bin/sh
# Builds rtorrent from the sources the lock pins, on either builder: rTorrent
# and the libtorrent of the same release, which is rakshasa's and not the
# libtorrent qBittorrent uses.
#
# In the container it compiles both into one static program on Alpine's
# musl, with curl, OpenSSL and zlib from the image's packages. That program
# needs nothing of the machine it runs on.
#
# On the host it compiles libtorrent, which every release ships in a version
# from 2019, and links it into an rtorrent that uses the release's curl,
# OpenSSL and zlib. That program runs on the release it was built on.
set -eu

work="$TMPDIR/build"
deps="$work/deps"

mkdir -p "$work/libtorrent" "$work/rtorrent"

export PKG_CONFIG_PATH="$deps/lib/pkgconfig"

# brrito unpacks a source with the time of the build on every file, so make
# takes what autoconf and automake wrote for the release as older than what
# they wrote it from, and asks for both. Neither is a package of the build:
# the release's own configure and Makefile.in are what compile.
tools="ACLOCAL=: AUTOCONF=: AUTOHEADER=: AUTOMAKE=:"

link=""

if [ "$BRRITO_BUILDER" = container ]; then
	# pkg-config names the libraries curl's static library needs after it,
	# and the linker takes the static library of everything.
	export PKG_CONFIG="pkg-config --static"
	export LDFLAGS="-static"

	# libtool keeps -static for itself, and only -all-static has it link a
	# program with no shared library at all. configure's own checks run the
	# compiler without libtool, which knows no -all-static, so make gets it.
	link="LDFLAGS=-all-static"
else
	# Alpine's compiler hardens what it builds by itself, and Debian's and
	# Ubuntu's leave it to these flags, which their own packages get.
	# rTorrent reads what peers and trackers send. Ubuntu adds link-time
	# optimization to the flags, which a build has no memory to spare for.
	export DEB_BUILD_MAINT_OPTIONS="hardening=+all optimize=-lto"

	CPPFLAGS=$(dpkg-buildflags --get CPPFLAGS)
	CFLAGS=$(dpkg-buildflags --get CFLAGS)
	CXXFLAGS=$(dpkg-buildflags --get CXXFLAGS)
	LDFLAGS=$(dpkg-buildflags --get LDFLAGS)
	export CPPFLAGS CFLAGS CXXFLAGS LDFLAGS
fi

# libtorrent is a static library on both builders, and no part of what the
# instance gets.
cd "$work/libtorrent"
"$BRRITO_SRC_LIBTORRENT/configure" --prefix="$deps" --enable-static --disable-shared --disable-debug
# shellcheck disable=SC2086 # tools is a list of words
make -j "$BRRITO_JOBS" $tools
# shellcheck disable=SC2086
make $tools install

# rTorrent runs under a unit with no terminal, so it is built with no
# ncurses and has no screen to draw. Its XML-RPC is the tinyxml2 in its own
# tree.
cd "$work/rtorrent"
"$BRRITO_SRC_RTORRENT/configure" --prefix="$deps" --without-ncurses --with-xmlrpc-tinyxml2 --disable-debug
# shellcheck disable=SC2086 # link is one word, or none
make -j "$BRRITO_JOBS" $tools $link

# The program is all an instance runs: no man page and no example config.
install -D -m 0755 "$work/rtorrent/src/rtorrent" "$BRRITO_OUT/bin/rtorrent"
strip "$BRRITO_OUT/bin/rtorrent"
