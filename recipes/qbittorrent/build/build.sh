#!/bin/sh
# Builds qbittorrent-nox from the sources the lock pins, on either builder.
#
# In the container it compiles Qt, libtorrent and qBittorrent into one static
# program on Alpine's musl, with OpenSSL, zlib and Boost's headers from the
# image's packages. That program needs nothing of the machine it runs on.
#
# On the host it compiles libtorrent, which no release ships in a line the
# recipe offers, and links it into a qBittorrent that uses the release's Qt,
# Boost, OpenSSL and zlib. That program runs on the release it was built on.
#
# It is brrito's own build and not userdocs's, which the download is: other
# flags, and other versions of the libraries.
set -eu

work="$TMPDIR/build"
deps="$work/deps"

mkdir -p "$deps"

# configure sets a CMake build up the way every part of this one is built:
# optimized, static libraries, and what was built before found first.
configure() {
	src="$1"
	dir="$2"
	shift 2

	cmake -S "$src" -B "$dir" -G Ninja \
		-DCMAKE_BUILD_TYPE=Release \
		-DCMAKE_CXX_STANDARD=20 \
		-DBUILD_SHARED_LIBS=OFF \
		-DCMAKE_PREFIX_PATH="$deps" \
		-DCMAKE_INSTALL_PREFIX="$deps" \
		"$@"
}

build() {
	cmake --build "$1" --parallel "$BRRITO_JOBS"
}

static=""
zlib=""

if [ "$BRRITO_BUILDER" = container ]; then
	# The linker takes the static library of everything, the C library too.
	# libtorrent links no zlib of its own, so Qt and qBittorrent alone are
	# told which one.
	static="-DCMAKE_EXE_LINKER_FLAGS=-static -DOPENSSL_USE_STATIC_LIBS=ON"
	zlib="-DZLIB_USE_STATIC_LIBS=ON"

	# Qt without what a program with no window has no use for: qBittorrent
	# links its core, network, SQL and XML modules. SQLite and PCRE2 are
	# the copies in Qt's own tree.
	# shellcheck disable=SC2086 # static is a list of words
	configure "$BRRITO_SRC_QTBASE" "$work/qtbase" $static $zlib \
		-DQT_BUILD_EXAMPLES=OFF \
		-DQT_BUILD_TESTS=OFF \
		-DFEATURE_gui=OFF \
		-DFEATURE_widgets=OFF \
		-DFEATURE_dbus=OFF \
		-DFEATURE_testlib=OFF \
		-DFEATURE_concurrent=OFF \
		-DFEATURE_androiddeployqt=OFF \
		-DFEATURE_icu=OFF \
		-DFEATURE_glib=OFF \
		-DFEATURE_zstd=OFF \
		-DFEATURE_libudev=OFF \
		-DFEATURE_system_zlib=ON \
		-DFEATURE_system_pcre2=OFF \
		-DFEATURE_system_doubleconversion=OFF \
		-DFEATURE_system_sqlite=OFF \
		-DFEATURE_sql_sqlite=ON \
		-DFEATURE_openssl_linked=ON
	build "$work/qtbase"
	cmake --install "$work/qtbase"

	# Of Qt's tools qBittorrent's build runs lrelease, on its translations.
	# shellcheck disable=SC2086
	configure "$BRRITO_SRC_QTTOOLS" "$work/qttools" $static $zlib \
		-DQT_BUILD_EXAMPLES=OFF \
		-DQT_BUILD_TESTS=OFF \
		-DFEATURE_linguist=ON \
		-DFEATURE_assistant=OFF \
		-DFEATURE_designer=OFF \
		-DFEATURE_distancefieldgenerator=OFF \
		-DFEATURE_kmap2qmap=OFF \
		-DFEATURE_pixeltool=OFF \
		-DFEATURE_qdbus=OFF \
		-DFEATURE_qev=OFF \
		-DFEATURE_qtattributionsscanner=OFF \
		-DFEATURE_qtdiag=OFF \
		-DFEATURE_qtplugininfo=OFF \
		-DFEATURE_clang=OFF
	build "$work/qttools"
	cmake --install "$work/qttools"
fi

# libtorrent is a static library on both builders, compiled to the C++
# standard qBittorrent is: its headers pick their string type by it.
# shellcheck disable=SC2086
configure "$BRRITO_SRC_LIBTORRENT" "$work/libtorrent" $static
build "$work/libtorrent"
cmake --install "$work/libtorrent"

# The stack trace of a crash needs execinfo, which musl has none of.
stacktrace=ON
if [ "$BRRITO_BUILDER" = container ]; then
	stacktrace=OFF
fi

# shellcheck disable=SC2086
configure "$BRRITO_SRC_QBITTORRENT" "$work/qbittorrent" $static $zlib \
	-DGUI=OFF \
	-DSTACKTRACE="$stacktrace"
build "$work/qbittorrent"

# The program is all an instance runs: no man page, and no desktop files.
install -D -m 0755 "$work/qbittorrent/qbittorrent-nox" "$BRRITO_OUT/bin/qbittorrent-nox"
strip "$BRRITO_OUT/bin/qbittorrent-nox"
