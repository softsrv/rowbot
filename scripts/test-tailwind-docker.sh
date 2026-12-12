#!/bin/sh
# Unit fixtures; stub only external platform detection and the HTTP transfer.
set -eu
cd "$(dirname "$0")/.."
root=$PWD
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
trap 'exit 1' HUP INT TERM
fail() { printf '%s\n' "$*" >&2; exit 1; }
mkdir "$work/bin" "$work/out"
export PATH="$work/bin:$PATH" CASE_DIR="$work" MACHINE=x86_64
export EXPECTED_URL= FETCH=ok
cat >"$work/bin/uname" <<'EOF'
#!/bin/sh
case "$1" in -m) echo "$MACHINE";; -s) echo Linux;; *) exit 1;; esac
EOF
cat >"$work/bin/curl" <<'EOF'
#!/bin/sh
set -eu
printf '%s\n' "$*" >>"$CASE_DIR/calls"
[ "$#" = 9 ] && [ "$1 $2 $3 $4 $5 $6 $7" = '-q -fsSL --connect-timeout 10 --max-time 60 --output' ] &&
    [ "$9" = "$EXPECTED_URL" ] || { touch "$CASE_DIR/bad-call"; exit 2; }
case "$FETCH" in
    fail) printf 'partial' >"$8"; exit 22 ;;
    timeout) printf 'partial' >"$8"; exit 28 ;;
    *) cp "$CASE_DIR/payload" "$8" ;;
esac
EOF
chmod +x "$work/bin/uname" "$work/bin/curl"
cat >"$work/payload" <<'EOF'
#!/bin/sh
set -eu
while [ "$#" -gt 0 ]; do
    if [ "$1" = -o ]; then
        mkdir -p "$(dirname "$2")"
        printf 'compiled CSS\n' >"$2"
        exit 0
    fi
    shift
done
exit 1
EOF
hash=$(sha256sum "$work/payload")
hash=${hash%% *}
url=https://github.com/tailwindlabs/tailwindcss/releases/download
version_key=TAILWIND_VERSION
local_key=TAILWIND_LINUX_X64_SHA256
pins=$work/Makefile
exe=$work/out/tailwindcss
log=$work/log

pin() { awk -v key="$1" '$1 == key && $2 == ":=" { print $3 }' Makefile; }
rewrite() {
    awk -v key="$1" -v line="$2" '$1 == key { if (line != "") print line; next } { print }' Makefile >"$pins"
}
docker_install() { sh "$root/scripts/install-tailwind-docker.sh" docker "$pins" "$exe"; }
local_css() { make --no-print-directory -C "$work" tailwind; }
local_setup() {
    mkdir -p "$work/scripts"
    cp scripts/install-tailwind-docker.sh "$work/scripts/"
}
prior() { printf 'prior install\n' >"$exe"; chmod +x "$exe"; }
no_temp() {
    [ -z "$(find "$work" -name '.tailwindcss.*' -print)" ] || fail 'temporary download survived'
}
failed() {
    message=$1; shift
    if "$@" >"$log" 2>&1; then fail "unexpected success: $*"; fi
    if ! grep -F "Tailwind: $message" "$log"; then
        printf 'Missing diagnostic: %s\n' "$message" >&2
        exit 1
    fi
    [ ! -e "$work/bad-call" ] || fail 'wrong curl options or URL'
    no_temp
}
select_docker() {
    case "$1" in
        x86_64) asset=tailwindcss-linux-x64-musl; key=TAILWIND_LINUX_X64_MUSL_SHA256 ;;
        aarch64) asset=tailwindcss-linux-arm64-musl; key=TAILWIND_LINUX_ARM64_MUSL_SHA256 ;;
    esac
    MACHINE=$1
    EXPECTED_URL=$url/v4.3.0/$asset
}
updated_pins() {
    awk -v key="$1" -v hash="$hash" '
        $1 == "TAILWIND_VERSION" { print "TAILWIND_VERSION := v99.1.2"; next }
        $1 == key { print key " := " hash; next }
        { print }
    ' Makefile >"$pins"
}

case "$1" in
    success)
        # Real pins select the original assets; the synthetic release lets us
        # verify publication and execution with the real checksum tool offline.
        for arch in x86_64 aarch64; do
            select_docker "$arch"
            cp Makefile "$pins"
            FETCH=fail
            rm -f "$work/calls"
            failed 'download failed' docker_install
            [ -s "$work/calls" ] && [ ! -e "$exe" ] || fail 'default Docker selection did not fail at fetch'
            FETCH=ok
            updated_pins "$key"
            EXPECTED_URL=$url/v99.1.2/$asset
            docker_install
            [ -x "$exe" ] && cmp "$exe" "$work/payload" || fail 'updated Docker release not installed'
            rm "$exe"
        done
        local_setup
        MACHINE=x86_64
        cp Makefile "$pins"
        FETCH=fail
        EXPECTED_URL=$url/v4.3.0/tailwindcss-linux-x64
        failed 'download failed' local_css
        FETCH=ok
        updated_pins "$local_key"
        EXPECTED_URL=$url/v99.1.2/tailwindcss-linux-x64
        local_css
        [ "$(cat "$work/web/static/css/dist/app.css")" = 'compiled CSS' ] || fail 'local CSS not compiled'
        [ -x "$work/bin/tailwind/v99.1.2/$hash/tailwindcss-linux-x64" ] || fail 'updated local binary missing'
        rm "$work/calls"
        local_css
        [ ! -e "$work/calls" ] || fail 'cache hit fetched again'
        no_temp
        ;;
    local-failures)
        local_setup
        cp Makefile "$pins"
        EXPECTED_URL=$url/v4.3.0/tailwindcss-linux-x64
        old=$work/bin/tailwind/v3.0.0/$hash/tailwindcss-linux-x64
        mkdir -p "$(dirname "$old")"
        cp "$work/payload" "$old"
        chmod +x "$old"
        for FETCH in fail timeout ok; do
            rm -f "$work/calls"
            case "$FETCH" in ok) message='checksum verification failed';; *) message='download failed';; esac
            failed "$message" local_css
            [ -s "$work/calls" ] || fail 'curl not reached'
            [ -x "$old" ] && cmp "$old" "$work/payload" || fail 'prior cached executable changed'
            [ ! -e "$work/bin/tailwind/v4.3.0/$(pin "$local_key")/tailwindcss-linux-x64" ] || fail 'bad payload published'
            [ ! -e "$work/web/static/css/dist/app.css" ] || fail 'CSS compiled after failed download'
        done
        ;;
    docker-failures)
        for arch in x86_64 aarch64; do
            select_docker "$arch"
            cp Makefile "$pins"
            prior
            for FETCH in fail timeout ok; do
                rm -f "$work/calls"
                case "$FETCH" in ok) message='checksum verification failed';; *) message='download failed';; esac
                failed "$message" docker_install
                [ -s "$work/calls" ] || fail 'curl not reached'
                [ -x "$exe" ] && [ "$(cat "$exe")" = 'prior install' ] || fail 'prior Docker executable changed'
            done
        done
        ;;
    docker-pins)
        reject() {
            rm -f "$work/calls"
            failed "$1" docker_install
            [ ! -e "$work/calls" ] || fail 'curl invoked with invalid input'
            if [ "$state" = prior ]; then
                [ -x "$exe" ] && [ "$(cat "$exe")" = 'prior install' ] || fail 'prior Docker executable changed'
            else
                [ ! -e "$exe" ] || fail 'Docker executable created with invalid input'
            fi
        }
        for state in fresh prior; do
            if [ "$state" = prior ]; then prior; fi
            for arch in x86_64 aarch64; do
                select_docker "$arch"
                for entry in "$version_key" "$key"; do
                    message="missing, malformed or duplicate $entry "
                    rewrite "$entry" ''
                    reject "$message"
                    for value in '' latest '$(OTHER)' 'v4.3.0 extra' v4x3x0 xyz; do
                        rewrite "$entry" "$entry := $value"
                        reject "$message"
                    done
                    if [ "$entry" = "$key" ]; then
                        value=$(pin "$key")
                        for malformed in "${value%?}" "${value}0" "${value%?}z"; do
                            rewrite "$entry" "$entry := $malformed"
                            reject "$message"
                        done
                    fi
                    for operator in ':=' '::=' '=' '+=' '?=' '!='; do
                        cp Makefile "$pins"
                        printf '%s%s%s\n' "$entry" "$operator" "$(pin "$entry")" >>"$pins"
                        reject "$message"
                    done
                done
            done
            cp Makefile "$pins"
            MACHINE=riscv64
            reject 'unsupported architecture: riscv64'
        done
        ;;
    *) fail 'unknown test selection' ;;
esac
