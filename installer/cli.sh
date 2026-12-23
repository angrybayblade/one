#!/bin/sh
# Bootstrap the One CLI. Run only after the entire script has arrived.
install_one() (
    set -eu
    umask 077
    die() { printf 'one: %s\n' "$*" >&2; exit 1; }

    bin=${ONE_BIN_DIR:-"$HOME/.local/bin"}
    case "$bin" in /*) ;; *) die 'ONE_BIN_DIR must be absolute' ;; esac
    if [ -e "$bin/one" ] || [ -L "$bin/one" ]; then
        die "$bin/one already exists. Use one update --self to update it."
    fi
    case "$(uname -s)-$(uname -m)" in
        Darwin-arm64)
            target=darwin-arm64
            config="$HOME/Library/Application Support/one" ;;
        Linux-x86_64) target=linux-amd64 ;;
        Linux-arm64|Linux-aarch64) target=linux-arm64 ;;
        *) die 'Supported platforms are Apple silicon macOS and Linux amd64/arm64' ;;
    esac
    if [ "$target" != darwin-arm64 ]; then
        config=${XDG_CONFIG_HOME:-"$HOME/.config"}/one
        command -v jq >/dev/null || command -v python3 >/dev/null || die 'Install jq or Python 3 first'
    fi
    ssl=openssl
    if [ "$target" = darwin-arm64 ] && [ -x /opt/homebrew/opt/openssl@3/bin/openssl ]; then
        ssl=/opt/homebrew/opt/openssl@3/bin/openssl
    fi
    case "$("$ssl" version 2>/dev/null)" in
        OpenSSL\ [3-9].*) ;;
        *) die 'OpenSSL 3 or newer is required. On macOS run brew install openssl@3' ;;
    esac

    mkdir -p "$bin"
    case "$target" in
        darwin-*) perms=$(stat -Lf '%u %Lp' "$bin") ;;
        *) perms=$(stat -Lc '%u %a' "$bin") ;;
    esac
    case "$perms" in
        "$(id -u) "*[0-7][0145][0145]) ;;
        *) die "Install directory must be user-owned and not group or world writable: $bin" ;;
    esac
    tmp=$(mktemp -d "$bin/.one-install.XXXXXXXX")
    trap 'rm -rf "$tmp"' EXIT
    trap 'exit 1' HUP INT TERM
    cd "$tmp"
    printf '%s\n' '-----BEGIN PUBLIC KEY-----' \
        'MCowBQYDK2VwAyEARmuBdjoP9Y7u4/5JiVohNUgp2oSKgs6hINrUl5nX3Es=' \
        '-----END PUBLIC KEY-----' > release.pub
    root=https://github.com/angrybayblade/one/releases
    fetch() {
        curl -q -fsSL --proto '=https' --proto-redir '=https' --max-time 120 \
            --max-filesize "$2" -o "$3" "$root/$1" || die "Could not download $1. Check that a signed release is published."
    }
    fetch latest/download/one-release.json 2097152 index.json
    fetch latest/download/one-release.json.sig 64 index.sig
    "$ssl" pkeyutl -verify -pubin -inkey release.pub -rawin -in index.json -sigfile index.sig >/dev/null ||
        die 'Invalid release signature'
    field() {
        if [ "$target" = darwin-arm64 ]; then
            /usr/bin/plutil -extract "$1" raw -o - index.json
        elif command -v jq >/dev/null; then
            jq -er --arg key "$1" 'getpath($key | split("."))' index.json
        else
            python3 -I -c 'import functools,json,sys; print(functools.reduce(dict.__getitem__, sys.argv[1].split("."), json.load(sys.stdin)))' "$1" < index.json
        fi
    }
    version=$(field version)
    printf '%s\n' "$version" | grep -Eq '^[0-9]+\.[0-9]+\.[0-9]+$' || die 'Invalid release version'
    [ "$(field "releases.$target.platform")" = "$target" ] && [ "$(field "releases.$target.version")" = "$version" ] ||
        die 'Release metadata mismatch'
    expected=$(field "releases.$target.files.one.sha256")
    fetch "download/$version/one-cli-$target.gz" 134217728 cli.gz
    (ulimit -f 262144; gzip -dc cli.gz > one) || die 'Invalid CLI archive'
    actual=$("$ssl" dgst -sha256 -r one)
    [ "${actual%% *}" = "$expected" ] || die 'CLI checksum mismatch'
    chmod 755 one
    mkdir -p "$config"
    if [ ! -e "$config/release.pub" ]; then
        (set -C; cat release.pub > "$config/release.pub") || die 'Cannot install release public key'
    fi
    cmp -s release.pub "$config/release.pub" || die 'Existing release public key differs. Check the trusted key before installing.'
    ln one "$bin/one" || die 'Cannot install CLI'
    printf 'Installed One %s in %s/one\n' "$version" "$bin"
    case ":${PATH:-}:" in
        *:"$bin":*) ;;
        *) printf 'Add %s to PATH before running one.\n' "$bin" ;;
    esac
    printf 'Next, run one login YOUR-DASHBOARD-HOST\n'
)
install_one
