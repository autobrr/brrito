#!/bin/sh
# Installs the brrito binary from a release: the archive for this machine's
# architecture, checked against the release's sha256 checksums.
#
#   curl -fsSL <url of this script> | sudo sh
#   curl -fsSL <url of this script> | sudo sh -s -- --version 0.1.0
#
# It asks nothing and needs no terminal. Each flag has an environment
# variable, which the flag wins over:
#
#   --version      BRRITO_VERSION      release to install, the latest when unset
#   --install-dir  BRRITO_INSTALL_DIR  where the binary goes, /usr/local/bin
#   --base-url     BRRITO_BASE_URL     where releases are, for a mirror or a test.
#                                      It serves latest/download/<file> and
#                                      download/v<version>/<file>, as GitHub does.
#
# The script does not know where it is served from, so it can move.

set -eu

DEFAULT_BASE_URL="https://github.com/autobrr/brrito/releases"
CHECKSUMS="checksums.txt"
# The releases brrito supports, as ID-VERSION_ID from os-release. A test holds
# this list to the one in internal/recipe/apt.go.
RELEASES="debian-12 debian-13 ubuntu-22.04 ubuntu-24.04 ubuntu-26.04"

tmp=""
staged=""

say() {
  printf 'brrito: %s\n' "$*"
}

die() {
  printf 'brrito: %s\n' "$*" >&2
  exit 1
}

cleanup() {
  if [ -n "$tmp" ]; then
    rm -rf "$tmp"
  fi
  if [ -n "$staged" ]; then
    rm -f "$staged"
  fi
}

usage() {
  cat <<EOF
Usage: install.sh [--version <version>] [--install-dir <dir>] [--base-url <url>]

Installs brrito on Debian or Ubuntu, x86_64 or arm64.

  --version <version>   release to install, such as 0.1.0. The latest when unset
  --install-dir <dir>   where the binary goes. /usr/local/bin when unset
  --base-url <url>      where releases are. $DEFAULT_BASE_URL when unset
EOF
}

need() {
  command -v "$1" >/dev/null 2>&1 || die "$1 is needed and was not found"
}

# fetch <url> <file>
fetch() {
  if command -v curl >/dev/null 2>&1; then
    curl --fail --silent --show-error --location --retry 3 --output "$2" "$1"
  elif command -v wget >/dev/null 2>&1; then
    wget --quiet --tries=3 --output-document="$2" "$1"
  else
    die "curl or wget is needed to download brrito"
  fi
}

# Prints the architecture as the release archives name it.
detect_arch() {
  machine=$(uname -m)
  case "$machine" in
    x86_64 | amd64) echo x86_64 ;;
    aarch64 | arm64) echo arm64 ;;
    *) die "unsupported architecture '$machine': brrito has builds for x86_64 and arm64" ;;
  esac
}

check_distro() {
  system=$(uname -s)
  [ "$system" = Linux ] || die "unsupported system '$system': brrito runs on Debian and Ubuntu"

  # BRRITO_OS_RELEASE is for tests, which run on machines of any distro.
  os_release="${BRRITO_OS_RELEASE:-/etc/os-release}"
  [ -r "$os_release" ] || die "could not read $os_release: brrito runs on Debian and Ubuntu"

  # os-release is a file of shell assignments, read in a subshell so that its
  # variables stay out of this script.
  # shellcheck disable=SC1090 # the path is only known at run time
  release=$(. "$os_release" && printf '%s-%s' "${ID:-unknown}" "${VERSION_ID:-unknown}")

  for supported in $RELEASES; do
    if [ "$release" = "$supported" ]; then
      return
    fi
  done

  die "unsupported distro '$release': brrito supports $RELEASES"
}

main() {
  version="${BRRITO_VERSION:-}"
  install_dir="${BRRITO_INSTALL_DIR:-/usr/local/bin}"
  base_url="${BRRITO_BASE_URL:-$DEFAULT_BASE_URL}"

  while [ $# -gt 0 ]; do
    case "$1" in
      --version | --install-dir | --base-url)
        [ $# -ge 2 ] || die "$1 needs a value"
        case "$1" in
          --version) version="$2" ;;
          --install-dir) install_dir="$2" ;;
          --base-url) base_url="$2" ;;
        esac
        shift 2
        ;;
      -h | --help)
        usage
        exit 0
        ;;
      *)
        usage >&2
        die "unknown argument '$1'"
        ;;
    esac
  done

  # A tag is the version with a v in front. Either form is taken.
  version="${version#v}"
  case "$version" in
    *[!0-9A-Za-z.+-]*) die "invalid version '$version'" ;;
  esac
  base_url="${base_url%/}"

  check_distro
  arch=$(detect_arch)

  need sha256sum
  need tar
  need mktemp
  need install

  [ -d "$install_dir" ] || die "$install_dir is not a directory"
  [ -w "$install_dir" ] || die "cannot write to $install_dir: run this script as root, or set --install-dir"

  tmp=$(mktemp -d)
  trap cleanup EXIT
  trap 'exit 1' HUP INT TERM

  if [ -n "$version" ]; then
    release_url="$base_url/download/v$version"
  else
    release_url="$base_url/latest/download"
  fi

  fetch "$release_url/$CHECKSUMS" "$tmp/$CHECKSUMS" ||
    die "could not download $release_url/$CHECKSUMS${version:+: is $version a brrito release?}"

  # The archive's name carries the version, so the latest release's checksums
  # are also what names the latest version.
  archive=""
  expected=""
  while read -r sum name || [ -n "$sum" ]; do
    # sha256sum marks a file it read in binary mode with a star.
    name="${name#\*}"
    case "$name" in
      brrito_*_linux_"$arch".tar.gz) ;;
      *) continue ;;
    esac
    if [ -z "$version" ] || [ "$name" = "brrito_${version}_linux_$arch.tar.gz" ]; then
      archive="$name"
      expected="$sum"
      break
    fi
  done <"$tmp/$CHECKSUMS"

  [ -n "$archive" ] || die "$release_url/$CHECKSUMS lists no brrito archive for linux $arch"

  if [ -z "$version" ]; then
    version="${archive#brrito_}"
    version="${version%_linux_"$arch".tar.gz}"
    case "$version" in
      "" | *[!0-9A-Za-z.+-]*) die "could not read a version from '$archive'" ;;
    esac
    # From here on the release is named by its version, so that a release
    # published between the two downloads cannot swap the archive.
    release_url="$base_url/download/v$version"
  fi

  say "downloading brrito $version for linux $arch"
  fetch "$release_url/$archive" "$tmp/$archive" || die "could not download $release_url/$archive"

  actual=$(sha256sum "$tmp/$archive")
  actual="${actual%% *}"
  if [ "$actual" != "$expected" ]; then
    die "checksum mismatch for $archive: expected $expected, got $actual. Nothing was installed"
  fi

  mkdir "$tmp/unpacked"
  tar -xzf "$tmp/$archive" -C "$tmp/unpacked" brrito || die "could not unpack brrito from $archive"

  # Written beside its target and moved over it, so that a brrito that is
  # there is replaced whole, also while it runs.
  staged="$install_dir/.brrito.$$"
  install -m 0755 "$tmp/unpacked/brrito" "$staged" || die "could not write to $install_dir"
  mv -f "$staged" "$install_dir/brrito" || die "could not write $install_dir/brrito"
  staged=""

  say "installed brrito $version to $install_dir/brrito"
}

# The script runs from its last line, so one cut short by a broken download
# runs nothing.
main "$@"
