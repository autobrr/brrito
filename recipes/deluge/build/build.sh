#!/bin/sh
# Builds Deluge as a bundle from the sources the lock pins: a Python of its
# own, Deluge and every Python package it imports, and libtorrent's Python
# binding, compiled here for the libtorrent line the instance asked for.
#
# The Python is python-build-standalone's, which runs from wherever it is
# unpacked and needs glibc 2.17. The packages are wheels, unpacked as they
# are. Nothing is fetched: the wheels are the lock's, each by its sha256, so
# the bundle is the same packages whenever it is built.
#
# The binding is the one part that compiles: Boost.Python and libtorrent as
# static libraries, linked into one module that Python loads. It uses the
# release's C++ runtime and OpenSSL, so a bundle runs on the release it was
# built on and on those with a newer glibc.
set -eu

work="$TMPDIR/build"
python="$BRRITO_OUT/python"

mkdir -p "$work" "$BRRITO_OUT/bin"

# Debian's and Ubuntu's compilers leave hardening to these flags, which
# their own packages get. Deluge reads what peers and trackers send. Ubuntu
# adds link-time optimization to the flags, which a build has no memory to
# spare for.
export DEB_BUILD_MAINT_OPTIONS="hardening=+all optimize=-lto"

CPPFLAGS=$(dpkg-buildflags --get CPPFLAGS)
CFLAGS=$(dpkg-buildflags --get CFLAGS)
CXXFLAGS=$(dpkg-buildflags --get CXXFLAGS)
LDFLAGS=$(dpkg-buildflags --get LDFLAGS)
export CPPFLAGS CFLAGS CXXFLAGS LDFLAGS

# The Python goes in first, since the binding compiles against its headers
# and the wheels install with its pip.
cp -R "$BRRITO_SRC_PYTHON" "$python"

abi=$("$python/bin/python3" -I -c 'import sys; print(f"{sys.version_info.major}{sys.version_info.minor}")')
site=$("$python/bin/python3" -I -c 'import sysconfig; print(sysconfig.get_path("purelib"))')

# Boost.Python is all of Boost that compiles: the rest libtorrent uses is
# headers. It is a static library for this Python, with code that can go
# into a module, and stays in Boost's own tree, where CMake finds it beside
# the headers. b2 reads no CXXFLAGS, so it gets them here.
cd "$BRRITO_SRC_BOOST"
./bootstrap.sh --with-python="$python/bin/python3"
./b2 -j "$BRRITO_JOBS" -d0 --with-python variant=release link=static runtime-link=shared \
	cxxstd=17 cxxflags="$CPPFLAGS $CXXFLAGS -fPIC" stage

line=""

if [ "$BRRITO_VARIANT_LIBTORRENT" != 1.2 ]; then
	# libtorrent 2.1's CMake build turns off what its b2 build and its
	# wheels keep: the deprecated settings, one of which Deluge 2.2.0 sets
	# at its start, and exits when libtorrent does not know it.
	sed -i 's/ENABLED TORRENT_ABI_VERSION=2/ENABLED TORRENT_ABI_VERSION=1/' "$BRRITO_SRC_LIBTORRENT/CMakeLists.txt"
	grep -q 'ENABLED TORRENT_ABI_VERSION=1' "$BRRITO_SRC_LIBTORRENT/CMakeLists.txt"

	# WebTorrent is peers in a browser, over WebRTC. Deluge has no setting
	# for it, and it brings libdatachannel and the libraries under it into
	# the build and the module.
	line="-Dwebtorrent=OFF"
fi

# libtorrent is a static library too, and the module is all of it that is
# installed. It is copied from the build, so CMake is told to look up no
# place to install it: libtorrent 1.2 asks Python's distutils for one, which
# Python 3.12 no longer has.
# shellcheck disable=SC2086 # line is one word, or none
cmake -S "$BRRITO_SRC_LIBTORRENT" -B "$work/libtorrent" -G Ninja \
	-DCMAKE_BUILD_TYPE=Release \
	-DCMAKE_POSITION_INDEPENDENT_CODE=ON \
	-DBUILD_SHARED_LIBS=OFF \
	-DBOOST_ROOT="$BRRITO_SRC_BOOST" \
	-DBoost_NO_BOOST_CMAKE=ON \
	-DBoost_USE_STATIC_LIBS=ON \
	-DPython3_ROOT_DIR="$python" \
	-DPython3_FIND_STRATEGY=LOCATION \
	-Dboost-python-module-name="python$abi" \
	-Dpython-bindings=ON \
	-Dpython-install-system-dir=ON \
	-Dbuild_tests=OFF -Dbuild_examples=OFF -Dbuild_tools=OFF $line
cmake --build "$work/libtorrent" -j "$BRRITO_JOBS" --target python-libtorrent

module=$(find "$work/libtorrent/bindings/python" -maxdepth 1 -name 'libtorrent*.so')
install -m 0644 "$module" "$site/"
strip --strip-unneeded "$site"/libtorrent*.so

# Every other source is a wheel. pip unpacks them and looks nothing up: the
# lock lists what Deluge needs, each at its version.
wheels=$(env | sed -n 's/^BRRITO_SRC_[A-Z0-9_]*=//p' | while read -r dir; do
	find "$dir" -maxdepth 1 -name '*.whl'
done)

# shellcheck disable=SC2086 # wheels is a list of paths, none with a space
"$python/bin/python3" -I -m pip install --no-index --no-deps --no-compile \
	--no-warn-script-location --disable-pip-version-check $wheels

# The binding has to load, and be the line that was asked for, before
# anything becomes an instance's.
"$python/bin/python3" -I -c 'import sys, libtorrent
print("libtorrent", libtorrent.__version__)
sys.exit(not libtorrent.__version__.startswith(sys.argv[1] + "."))' "$BRRITO_VARIANT_LIBTORRENT"
"$python/bin/python3" -I -c 'import deluge.core.daemon_entry, deluge.ui.web.server'

# What an instance never runs: pip, which installed the wheels and would
# change the bundle, the headers and the static library the binding
# compiled against, the scripts pip wrote, which name this build's path,
# and the parts of Python and Deluge that draw windows or test.
lib="$python/lib/python$(echo "$abi" | sed 's/^\(.\)/\1./')"
"$python/bin/python3" -I -m pip uninstall --yes --quiet --disable-pip-version-check pip
rm -rf "$python/include" "$python/share" "$lib"/config-* "$lib/ensurepip" \
	"$lib/idlelib" "$lib/tkinter" "$lib/turtledemo" "$lib/test" "$lib/lib2to3" \
	"$site/deluge/tests" "$site/deluge/ui/gtk3" "$site/twisted/test"
find "$python/bin" -type f ! -name 'python3*' -delete
find "$python/bin" -type l ! -name 'python3*' -delete
find "$python" -depth -type d -name __pycache__ -exec rm -rf {} +

# The store keeps no time of a file, so bytecode that names its source's
# time would never match, and Python cannot write a new one into the store.
# These name nothing, and are taken as they are.
"$python/bin/python3" -I -m compileall -q -j "$BRRITO_JOBS" --invalidation-mode unchecked-hash \
	-s "$BRRITO_OUT/" "$lib"

# The programs are these, since a script of pip's starts with the path of
# the Python that installed it. Each finds the bundle from where it is
# itself, through the link an instance has to its version.
#
# Deluge 2.2.0 finds its plugins with pkg_resources, and setuptools says at
# every start that it will drop it. The setuptools is the lock's, so the
# notice has nothing to tell an instance's journal.
program() {
	cat >"$BRRITO_OUT/bin/$1" <<SH
#!/bin/sh
# $3
here=\$(dirname "\$(readlink -f "\$0")")
exec "\$here/../python/bin/python3" -I -W "ignore:pkg_resources is deprecated:UserWarning" -c 'import sys
from $2 import $4 as main
sys.argv[0] = "$1"
sys.exit(main())' "\$@"
SH
	chmod 0755 "$BRRITO_OUT/bin/$1"
}

program deluged deluge.core.daemon_entry "The daemon." start_daemon
program deluge-web deluge.ui.web "The web UI." start
program deluge-console deluge.ui.console "The console, which talks to a daemon." start
