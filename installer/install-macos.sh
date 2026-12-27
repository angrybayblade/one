#!/bin/sh
# Invoked by the host installer as the Mac's logged-in server account.
set -eu
umask 077
die() { echo "$*" >&2; exit 1; }
cd "$(dirname "$0")"
shasum -a 256 -c --quiet SHA256SUMS >&2
domain=$(plutil -extract domain raw config.json)
address=$(plutil -extract public_ip raw config.json)
port=$(plutil -extract https_port raw config.json)
case "$HOME" in *[!a-zA-Z0-9_./-]*) die "Use a short home path without spaces or special characters";; esac
case "$domain" in ''|*[!a-z0-9.-]*|.*|*.|*..*) die "Invalid dashboard hostname";; esac
case "$address" in ''|*[!0-9.]*) die "Expected an assigned IPv4 address";; esac
case "$port" in ''|*[!0-9]*) die "Invalid HTTPS port";; esac
[ "$port" = 443 ] || { [ "$port" -ge 1024 ] && [ "$port" -le 65535 ]; } || die "Use port 443 or 1024–65535"
[ "$(uname -sm)" = 'Darwin arm64' ] && [ "$(id -u)" != 0 ] || die "Run as a regular Apple silicon Mac user"
PATH="/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin:$PATH"
export PATH
[ -f web/index.html ] && ./one version >&2 || die "Incomplete macOS release"
[ "$(./one version --deployment-protocol)" = pool-v1 ] || die "Incompatible controller bundle. Rebuild with make release."
command -v limactl >/dev/null && command -v caddy >/dev/null || die "First install dependencies with brew install lima caddy"
limactl --version | awk -F'[ .]' '$3 > 2 || ($3 == 2 && $4 >= 3) {ok=1} END{exit !ok}' || die "Lima 2.3+ required"
ifconfig | awk -v ip="$address" '$1=="inet" && $2==ip {ok=1} END{exit !ok}' || die "IPv4 address is not assigned to this Mac"
target="gui/$(id -u)"
launchctl print "$target" >/dev/null || die "Log into macOS as the server account first"
root="$HOME/.one-vz"
agents="$HOME/Library/LaunchAgents"
[ ! -L "$root" ] || die "Refusing a symlinked installation directory"
mkdir -p "$root/run" "$root/releases" "$agents"
chmod 700 "$root" "$root/run"
export XDG_DATA_HOME="$root/tls" XDG_CONFIG_HOME="$root/config"
export ONE_SSH_SOCKET_DIR="$root/run"
[ "${#root}" -le 52 ] || die "Home path too long for Lima sockets"
lock="$root/install.lock"
mkdir "$lock" 2>/dev/null || die "Installation locked. Check for another installer before clearing $lock"
unlock() { rmdir "$lock" || echo "Could not release $lock" >&2; }
trap unlock EXIT
[ ! -e "$root/data/update.hold" ] || die "Interrupted deployment. Run one rollback first."
trap 'exit 1' HUP INT TERM
previous=$(readlink "$root/current" || true)
if [ -n "$previous" ]; then
    [ "$(cat "$root/current/endpoint")" = "$domain $address $port" ] || die "Existing macOS fleet has a different endpoint"
else
    for label in controller gateway caddy https; do
        [ ! -e "$agents/org.one.vz.$label.plist" ] || die "Existing launch agent org.one.vz.$label"
        if launchctl print "$target/org.one.vz.$label" >/dev/null 2>&1; then die "Existing service org.one.vz.$label"; fi
    done
    if nc -z -G 1 "$address" "$port" || nc -z -G 1 127.0.0.1 17081; then die "One's HTTPS or controller port is already occupied"; fi
fi
if grep -q '"management_ssh"' config.json; then
    ./one check-install --candidate config.json --existing "$root/current/config.json" --management-only
fi
release=$(mktemp -d "$root/releases/server.XXXXXXXX")
cp -R one web "$release/"
echo "$domain $address $port" > "$release/endpoint"
cp config.json "$release/"
touch "$release/pool.hold"
bind=$address internal=$port
if [ "$port" = 443 ]; then
    bind=127.0.0.1 internal=19443
    if [ -z "$previous" ] && nc -z -G 1 "$bind" "$internal"; then die "Port 19443 is occupied"; fi
fi
cat > "$release/Caddyfile" <<EOF
{
    admin off
    auto_https disable_redirects
    skip_install_trust
    servers {
        protocols h1 h2
    }
}
https://$domain:$internal, https://*.$domain:$internal {
    bind $bind
    tls internal
    @ssh {
        host $domain
        path /api/v1/ssh/connect
    }
    reverse_proxy @ssh unix/$root/run/http.sock {
        header_up X-One-Client-IP {http.request.remote.host}
    }
    reverse_proxy 127.0.0.1:17081 {
        header_up X-One-Client-IP {http.request.remote.host}
    }
}
EOF
caddy validate --config "$release/Caddyfile" >&2
agent() {
    label="org.one.vz.$1"
    shift
    plist="$release/$label.plist"
    {
        cat <<EOF
<?xml version="1.0" encoding="UTF-8"?>
<plist version="1.0"><dict>
<key>Label</key><string>$label</string>
<key>EnvironmentVariables</key><dict>
<key>PATH</key><string>/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin</string>
<key>HOME</key><string>$HOME</string>
<key>ONE_POOL_HOLD</key><string>$release/pool.hold</string>
<key>ONE_SSH_SOCKET_DIR</key><string>$ONE_SSH_SOCKET_DIR</string>
<key>XDG_DATA_HOME</key><string>$XDG_DATA_HOME</string>
<key>XDG_CONFIG_HOME</key><string>$XDG_CONFIG_HOME</string>
</dict>
<key>StandardErrorPath</key><string>$root/$label.log</string>
<key>ProgramArguments</key><array>
EOF
        for arg do printf '<string>%s</string>\n' "$arg"; done
        echo '</array>'
        if [ "$label" = org.one.vz.https ]; then
            cat <<EOF
<key>inetdCompatibility</key><dict><key>Wait</key><false/></dict>
<key>Sockets</key><dict><key>Listeners</key><dict>
<key>SockNodeName</key><string>$address</string>
<key>SockServiceName</key><string>443</string>
<key>SockFamily</key><string>IPv4</string>
<key>SockType</key><string>stream</string>
</dict></dict>
EOF
        else
            echo '<key>KeepAlive</key><true/>'
            # Lima's detached VZ host agents must survive controller upgrades.
            echo '<key>AbandonProcessGroup</key><true/>'
        fi
        echo '</dict></plist>'
    } > "$plist"
    plutil -lint -s "$plist" >&2
}
agent controller "$root/current/one" serve --config "$root/current/config.json"
agent gateway "$root/current/one" ssh-gateway
agent caddy "$(command -v caddy)" run --config "$root/current/Caddyfile"
if [ "$port" = 443 ]; then agent https /usr/bin/nc 127.0.0.1 19443; fi

ca="$XDG_DATA_HOME/caddy/pki/authorities/local/root.crt"
authority=$domain
if [ "$port" != 443 ]; then authority="$domain:$port"; fi

# launchd may still be tearing down a label after bootout returns.
unload() {
    attempt=0
    while launchctl print "$target/$1" >/dev/null 2>&1; do
        [ "$attempt" -lt 10 ] || return 1
        launchctl bootout "$target/$1" 2>/dev/null || true
        attempt=$((attempt+1))
        if launchctl print "$target/$1" >/dev/null 2>&1; then sleep 1; fi
    done
}
stop_agents() {
    stop_failed=0
    for file in "$release"/*.plist; do
        name=$(basename "$file" .plist)
        if ! unload "$name"; then
            echo "Could not unload $name" >&2
            stop_failed=1
        fi
    done
    return "$stop_failed"
}
load_agent() {
    dest="$agents/$(basename "$1")"
    cp "$1" "$dest" || return 1
    attempt=0
    while [ "$attempt" -lt 6 ]; do
        if launchctl bootstrap "$target" "$dest" &&
            launchctl print "$target/$(basename "$dest" .plist)" >/dev/null 2>&1; then
            return 0
        fi
        attempt=$((attempt+1))
        sleep 1
    done
    return 1
}
activate() {
    ln -sfn "$1" "$root/current" || return 1
    load_failed=0
    for file in "$1"/*.plist; do
        if ! load_agent "$file"; then
            echo "Could not load $file" >&2
            load_failed=1
        fi
    done
    return "$load_failed"
}
listener_ready() {
    netstat -an -p tcp | awk -v endpoint="$address.$port" '$1=="tcp4" && $4==endpoint && $6=="LISTEN" {ok=1} END{exit !ok}'
}
gateway_ready() {
    if [ "$1" = legacy ]; then
        # Previous releases have no gateway-to-broker health exchange.
        [ -S "$root/run/broker.sock" ] &&
            [ "$(curl --noproxy '*' --unix-socket "$root/run/http.sock" -s --max-time 3 -o /dev/null -w '%{http_code}' http://localhost/api/v1/ssh/connect)" = 403 ]
    else
        curl --noproxy '*' --unix-socket "$root/run/http.sock" -fs --max-time 3 -H "Host: $authority" http://localhost/ready -o /dev/null
    fi
}
wait_ready() {
    tries=0
    until [ -r "$ca" ] && listener_ready && gateway_ready "$1" &&
        curl --noproxy '*' -fs --max-time 3 --cacert "$ca" --connect-to "$domain:$port:$bind:$internal" "https://$domain:$port/" -o /dev/null; do
        tries=$((tries+1))
        [ "$tries" -lt 30 ] || return 1
        sleep 1
    done
}
rollback() {
    original=$?
    trap - EXIT HUP INT TERM
    set +e
    echo "Install failed during $phase (exit $original). Inspect $root/org.one.vz.*.log" >&2
    stop_agents || echo "Some labels failed to unload during rollback" >&2
    if [ -n "$previous" ]; then
        mode=legacy
        if [ "$("$previous/one" version --deployment-protocol 2>/dev/null)" = pool-v1 ]; then mode=current; fi
        activate "$previous" || echo 'Some previous agents failed to load' >&2
        wait_ready "$mode" || echo 'Previous release failed its readiness check' >&2
    else
        for file in "$release"/*.plist; do rm -f "$agents/$(basename "$file")"; done
        if [ "$(readlink "$root/current")" = "$release" ]; then unlink "$root/current"; fi
    fi
    unlock
    exit "$original"
}
phase=unload
trap rollback EXIT
if [ -n "$previous" ]; then stop_agents; fi
phase=activation
activate "$release"
phase=readiness
wait_ready current
phase=bootstrap
set --
if [ -s install-key.pub ]; then set -- --key "$PWD/install-key.pub"; fi
# Never return a partial response or write the bootstrap token to disk.
result=$("$root/current/one" bootstrap --config "$root/current/config.json" "$@")
[ -n "$result" ] || exit 1
unlink "$release/pool.hold"
trap unlock EXIT
cat "$ca"
printf '%s\n' "$result"
