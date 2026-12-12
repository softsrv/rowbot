#!/bin/sh
# Install the standalone Tailwind CLI from literal pins in the Makefile.
# Local mode prints the cached executable path; Docker mode installs to $3.
set -eu

fail() {
    printf 'Tailwind: %s\n' "$*" >&2
    exit 1
}

# Count declarations by name before validating the literal assignment. In
# particular, a second declaration using a different operator is still a duplicate.
read_pin() {
    awk -v key="$1" -v pattern="$2" '
        $0 ~ "^[[:blank:]]*(override[[:blank:]]+|export[[:blank:]]+|private[[:blank:]]+)*" key "([[:blank:]:+?!=]|$)" {
            count++
            if (!sub("^[[:blank:]]*" key "[[:blank:]]*:=[[:blank:]]*", "")) next
            sub(/[[:blank:]]+$/, "")
            if ($0 ~ pattern && (key == "TAILWIND_VERSION" || length($0) == 64)) value = $0
        }
        END { if (count == 1 && value != "") print value; else exit 1 }
    ' "$pins" || fail "missing, malformed or duplicate $1 in $pins"
}

mode=$1 pins=$2 target=$3
machine=$(uname -m)
case "$mode:$machine" in
    docker:x86_64 | local:x86_64) arch=x64; arch_key=X64 ;;
    docker:aarch64 | local:aarch64 | local:arm64) arch=arm64; arch_key=ARM64 ;;
    *) fail "unsupported architecture: $machine" ;;
esac

case "$mode" in
    docker) platform=linux; key=LINUX; suffix=-musl; key_suffix=_MUSL ;;
    local)
        suffix= key_suffix=
        case "$(uname -s)" in
            Linux) platform=linux; key=LINUX ;;
            Darwin) platform=macos; key=MACOS ;;
            *) fail 'unsupported local operating system (need Linux or macOS)' ;;
        esac ;;
esac
asset=tailwindcss-$platform-$arch$suffix
version=$(read_pin TAILWIND_VERSION '^v[0-9]+[.][0-9]+[.][0-9]+$')
hash=$(read_pin "TAILWIND_${key}_${arch_key}${key_suffix}_SHA256" '^[0-9a-f]+$')

if [ "$mode" = local ]; then
    target=$target/$version/$hash/$asset
    if [ -f "$target" ] && [ -x "$target" ]; then
        printf '%s\n' "$target"
        exit 0
    fi
fi

parent=$(dirname "$target")
mkdir -p "$parent"
stage=$(mktemp "$parent/.tailwindcss.XXXXXX")
trap 'rm -f "$stage"' EXIT
trap 'exit 1' HUP INT TERM
curl -q -fsSL --connect-timeout 10 --max-time 60 --output "$stage" \
    "https://github.com/tailwindlabs/tailwindcss/releases/download/$version/$asset" ||
    fail "download failed for $asset ($version)"
printf '%s  %s\n' "$hash" "$stage" | sha256sum -c - >&2 ||
    fail "checksum verification failed for $asset ($version)"
chmod +x "$stage"
[ ! -d "$target" ] || fail "install path is a directory: $target"
mv -f "$stage" "$target"
if [ "$mode" = local ]; then
    printf '%s\n' "$target"
fi
