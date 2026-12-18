#!/bin/sh
# Builds transmission-daemon and transmission-remote from the source the lock
# pins, on either builder, and puts the web UI of the release beside them.
#
# In the container it compiles them into static programs on Alpine's musl,
# with curl, OpenSSL and what curl links from the image's packages. Those
# programs need nothing of the machine they run on.
#
# On the host it links the release's curl and OpenSSL. Those programs run on
# the release they were built on.
#
# Everything else Transmission links is the copy in its own tree on both
# builders, libevent and libutp among them, so the two builds differ in curl,
# OpenSSL and the C library alone.
set -eu

work="$TMPDIR/build"

static=""
libs=""

if [ "$BRRITO_BUILDER" = container ]; then
	# The linker takes the static library of everything, the C library too.
	# CMake's module for curl links the shared library pkg-config leads it
	# to, so it gets the static one by name and no pkg-config. It knows
	# nothing of what that library needs after it, which curl itself names.
	static="-DCMAKE_EXE_LINKER_FLAGS=-static -DOPENSSL_USE_STATIC_LIBS=ON -DCMAKE_DISABLE_FIND_PACKAGE_PkgConfig=ON -DCURL_LIBRARY=$(pkg-config --variable=libdir libcurl)/libcurl.a"
	libs="$(pkg-config --static --libs libcurl)"
fi

# The prefix is where Transmission looks for its web UI when nothing tells
# it, and no path of the build: the instance names the web UI itself.
#
# No systemd: the static build has no libsystemd to link, and both builds
# start the same way.
# shellcheck disable=SC2086 # static is a list of words
cmake -S "$BRRITO_SRC_TRANSMISSION" -B "$work" -G Ninja $static \
	-DCMAKE_CXX_STANDARD_LIBRARIES="$libs" \
	-DCMAKE_BUILD_TYPE=Release \
	-DCMAKE_INSTALL_PREFIX=/usr \
	-DENABLE_DAEMON=ON \
	-DENABLE_UTILS=ON \
	-DENABLE_CLI=OFF \
	-DENABLE_GTK=OFF \
	-DENABLE_QT=OFF \
	-DENABLE_MAC=OFF \
	-DENABLE_TESTS=OFF \
	-DENABLE_NLS=OFF \
	-DINSTALL_DOC=OFF \
	-DINSTALL_WEB=OFF \
	-DREBUILD_WEB=OFF \
	-DRUN_CLANG_TIDY=OFF \
	-DWITH_CRYPTO=openssl \
	-DWITH_SYSTEMD=OFF \
	-DUSE_SYSTEM_EVENT2=OFF \
	-DUSE_SYSTEM_DEFLATE=OFF \
	-DUSE_SYSTEM_DHT=OFF \
	-DUSE_SYSTEM_MINIUPNPC=OFF \
	-DUSE_SYSTEM_NATPMP=OFF \
	-DUSE_SYSTEM_UTP=OFF \
	-DUSE_SYSTEM_B64=OFF \
	-DUSE_SYSTEM_PSL=OFF
cmake --build "$work" --parallel "$BRRITO_JOBS" --target transmission-daemon transmission-remote

# The daemon, the program that talks to it, and the web UI as the release
# ships it, built already: no man pages, and none of the other clients.
install -D -m 0755 "$work/daemon/transmission-daemon" "$BRRITO_OUT/bin/transmission-daemon"
install -D -m 0755 "$work/utils/transmission-remote" "$BRRITO_OUT/bin/transmission-remote"
strip "$BRRITO_OUT/bin/transmission-daemon" "$BRRITO_OUT/bin/transmission-remote"

mkdir -p "$BRRITO_OUT/share/transmission"
cp -R "$BRRITO_SRC_TRANSMISSION/web/public_html" "$BRRITO_OUT/share/transmission/public_html"
# The release has its index.html as a program, which no page is.
find "$BRRITO_OUT/share/transmission/public_html" -type f -exec chmod 0644 {} +
