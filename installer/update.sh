# Invoked over the same authenticated SSH transport as the installer.
set -eu
umask 077
export LC_ALL=C
fail() { echo "$*" >&2; exit 1; }
mode=$1
platform=$(uname -sm)
case "$platform" in
    'Darwin arm64')
        platform=darwin-arm64
        root="$HOME/.one-vz"
        config="$root/current/config.json"
        data="$root/data"
        gateway="$root/run/http.sock"
        target="gui/$(id -u)"
        hash() { shasum -a 256 "$@"; }
        field() { plutil -extract "$1" raw "$config"; }
        ;;
    'Linux x86_64'|'Linux aarch64'|'Linux arm64')
        case "$platform" in *x86_64) platform=linux-amd64;; *) platform=linux-arm64;; esac
        root=/opt/one
        config=/etc/one/config.json
        data=/var/lib/one
        gateway=/run/one-ssh-gateway/http.sock
        [ "$(id -u)" = 0 ] && [ -f /etc/one/installer-owned ] || fail "Expected an installer-managed Linux host"
        hash() { sha256sum "$@"; }
        field() { python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))[sys.argv[2]])' "$config" "$1"; }
        ;;
    *) fail "Unsupported update platform $platform";;
esac

valid_path() {
    [ "$(dirname "$1")" = "$root/releases" ] && [ -d "$1" ] && [ ! -L "$1" ] &&
        [ "$(cd "$1" && pwd -P)" = "$1" ]
}
valid_release() {
    valid_path "$1" && [ -x "$1/one" ] && [ -f "$1/web/index.html" ]
}

# The child takes a lock on an inherited descriptor. The shell keeps it
# until exit, including while the controller and gateway are restarting.
lock_fd() {
    if [ "$platform" = darwin-arm64 ]; then
        /usr/bin/perl -e 'open my $f, ">&=$ARGV[0]" or die; flock($f, 6) or exit 1' "$1"
    else
        python3 -c 'import fcntl,sys
try: fcntl.flock(int(sys.argv[1]),fcntl.LOCK_EX|fcntl.LOCK_NB)
except BlockingIOError: sys.exit(1)' "$1"
    fi
}

# No timestamps or filesystem-dependent traversal order in a release fingerprint.
files() (
    cd "$1"
    set -- one web
    if [ -d providers ]; then set -- "$@" providers; fi
    invalid=$(find "$@" ! -type d ! -type f -print)
    [ -z "$invalid" ] || fail "Invalid release files"
    case "$platform" in
        darwin-*) sums=$(find "$@" -type f -exec shasum -a 256 {} +);;
        *) sums=$(find "$@" -type f -exec sha256sum {} +);;
    esac
    printf '%s\n' "$sums" | sort -k2
)
inventory() (
    name=$1
    cfg=$config
    if [ "$platform" = darwin-arm64 ]; then cfg="$name/config.json"; fi
    cfgsum=$(hash "$cfg")
    version=$("$name/one" version)
    printf '%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n' "$platform" "$provider" "$domain" "$version" "$name" "$address" "$port" "$ssh_mode" "${cfgsum%% *}"
    files "$name"
)
init_host() {
    old=$(readlink "$root/current") || fail "No current One deployment"
    valid_path "$old" || fail "Invalid current release"
    if [ "$mode" = inspect ] || [ "$mode" = apply ]; then
        [ ! -e "$hold" ] || fail "Interrupted deployment. Run one rollback to recover"
        valid_release "$old" || fail "Invalid current release"
        [ "$("$old/one" version --deployment-protocol)" = pool-v1 ] || fail "Upgrade the legacy installation with one up first"
    fi
    provider=$(field provider)
    domain=$(field domain)
    ssh_mode=$(field ssh_mode)
    address=$(field public_ip)
    port=443
    [ "$(field data_dir)" = "$data" ] && [ "$(field assets)" = "$root/current/web" ] || fail "Nonstandard deployment paths"
    case "$platform/$provider" in darwin-arm64/vz|linux-*/incus|linux-*/firecracker|linux-*/qemu) ;; *) fail "Unsupported provider";; esac
    case "$ssh_mode" in tunnel|migration|direct) ;; *) fail "Unsupported SSH mode";; esac
    authority="one.$domain"
    if [ "$platform" = darwin-arm64 ]; then
        authority="$domain"
        port=$(field https_port)
        if [ "$port" != 443 ]; then authority="$domain:$port"; fi
    fi
}

# Recovery never executes the active binary. Use the saved destination
# inventory, even if the interrupted switch already reached that destination.
hold="$data/update.hold"
receipt() {
    if [ -f "$hold" ]; then
        origin=$(head -n 1 "$hold")
        destination=$(awk -F '\t' 'NR==2 {print $5}' "$hold")
        [ "$old" = "$origin" ] || [ "$old" = "$destination" ] || fail "Unexpected current release during recovery"
        tail -n +2 "$hold"
    else
        [ -f "$old/.update-before" ] || fail "No previous incremental release"
        cat "$old/.update-before"
    fi
}
rollback_inventory() {
    saved=$(receipt)
    cfgsum=$(hash "$config")
    expected=$(printf '%s\n' "$saved" | awk -F '\t' 'NR==1 {print $9}')
    [ "${cfgsum%% *}" = "$expected" ] || fail "Configuration changed since update"
    target_path=$(printf '%s\n' "$saved" | awk -F '\t' 'NR==1 {print $5}')
    printf '%s\t%s\t%s\trollback to %s\t%s\t%s\t%s\t%s\t%s\n' "$platform" "$provider" "$domain" "$target_path" "$old" "$address" "$port" "$ssh_mode" "$expected"
    printf '%s\n' "$saved" | tail -n +2
}
previous() {
    saved=$(receipt)
    new=$(printf '%s\n' "$saved" | awk -F '\t' 'NR==1 {print $5}')
    valid_release "$new" || fail "Previous release is missing"
    prior_files=$(files "$new")
    [ "$prior_files" = "$(printf '%s\n' "$saved" | tail -n +2)" ] || fail "Previous release files changed"
    if [ "$platform" = darwin-arm64 ]; then
        for file in "$old/endpoint" "$old/Caddyfile" "$old"/*.plist "$new"/*.plist; do
            cmp -s "$old/${file##*/}" "$new/${file##*/}" || fail "Host configuration changed since update"
        done
    fi
    previous_state=$(inventory "$new")
    [ "$previous_state" = "$saved" ] || fail "Rollback target changed"
    echo "Rollback to $new"
}
case "$mode" in
    inspect) init_host; inventory "$old"; exit;;
    inspect-rollback) init_host; rollback_inventory; exit;;
    preview)
        init_host
        live=$(rollback_inventory)
        [ "$live" = "$(cat)" ] || fail "Deployment changed; retry"
        previous
        exit;;
    apply|rollback) ;;
    *) fail "Unknown update mode";;
esac

switch_link() {
    ln -s "$1" "$stage/next" || return 1
    case "$platform" in
        darwin-*) mv -fh "$stage/next" "$root/current";;
        *) mv -Tf "$stage/next" "$root/current";;
    esac
}
restart_agent() {
    label="org.one.vz.$1"
    if launchctl kickstart -k "$target/$label"; then return 0; fi
    # A stopped job can be kicked. A missing job must first be registered.
    [ "$mode" = rollback ] || return 1
    if launchctl print "$target/$label" >/dev/null 2>&1; then return 1; fi
    plist="$HOME/Library/LaunchAgents/$label.plist"
    cmp -s "$root/current/$label.plist" "$plist" || return 1
    launchctl bootstrap "$target" "$plist"
}
restart() {
    if [ "$platform" = darwin-arm64 ]; then
        restart_agent controller || return 1
        if [ "$restart_gateway" = yes ]; then restart_agent gateway || return 1; fi
    else
        systemctl restart one.service || return 1
        if [ "$restart_gateway" = yes ]; then systemctl restart one-ssh-gateway.service || return 1; fi
    fi
}
healthy() {
    if [ "$ssh_mode" != direct ]; then
        curl --noproxy '*' --unix-socket "$gateway" -fs --max-time 2 -H "Host: $authority" http://localhost/ready -o /dev/null || return 1
    fi
    set -- --noproxy '*' -fs --max-time 4
    if [ "$platform" = darwin-arm64 ]; then
        # macOS can time out connecting to its own WireGuard IP on 443.
        # Check launchd's listener separately and probe Caddy as the installer does.
        bind=$address internal=$port
        if [ "$port" = 443 ]; then
            netstat -an -p tcp | awk -v endpoint="$address.$port" '$1=="tcp4" && $4==endpoint && $6=="LISTEN" {ok=1} END{exit !ok}' || return 1
            bind=127.0.0.1 internal=19443
        fi
        set -- "$@" --cacert "$root/tls/caddy/pki/authorities/local/root.crt" --connect-to "$domain:$port:$bind:$internal"
    else
        set -- "$@" --resolve "$authority:443:127.0.0.1"
    fi
    curl "$@" "https://$authority/healthz" -o /dev/null &&
        curl "$@" "https://$authority/" -o "$stage/index" &&
        cmp -s "$stage/index" "$root/current/web/index.html"
}
ready() {
    tries=0
    until healthy; do
        tries=$((tries+1))
        [ "$tries" -lt 20 ] || return 1
        sleep 1
    done
}

# Older pool-v1 hosts don't expose a drain API. Check actual gateway sockets
# and SQLite operations as well as fencing new work on updated controllers.
idle() {
    if [ "$platform" = darwin-arm64 ]; then
        active=$(sqlite3 -readonly "$data/one.db" "SELECT count(*) FROM records WHERE kind='operation' AND json_extract(data,'$.status') IN ('pending','running')") || return 1
        jobs=$(launchctl list) || return 1
        pid=$(printf '%s\n' "$jobs" | awk '$3=="org.one.vz.gateway" {print $1}')
        case "$pid" in
            ''|-) [ "$mode" = rollback ] || return 1; restart_gateway=yes;;
            *[!0-9]*) return 1;;
            *)
                sockets=$(/usr/sbin/lsof -n -a -p "$pid" -U -Ff) || return 1
                [ "$(printf '%s\n' "$sockets" | grep -c '^f')" = 1 ] || return 1;;
        esac
    else
        active=$(python3 -c 'import sqlite3; db=sqlite3.connect("file:/var/lib/one/one.db?mode=ro",uri=True);print(db.execute("SELECT count(*) FROM records WHERE kind=? AND json_extract(data, ?) IN (?,?)",("operation","$.status","pending","running")).fetchone()[0])') || return 1
        if [ "$ssh_mode" != direct ]; then
            sockets=$(ss -xH) || return 1
            case "$sockets" in *"/run/one-ssh-control/broker.sock"*) return 1;; esac
        fi
    fi
    [ "$active" = 0 ]
}

switched=no
created=no
held=no
stage=
recovering=no
restore=yes
cleanup() {
    rc=$?
    trap - EXIT HUP INT TERM
    set +e
    if [ "$switched" = yes ] && [ "$(readlink "$root/current")" = "$new" ]; then
        if [ "$restore" = yes ] && switch_link "$old" && restart && ready; then
            echo "Activation failed. Previous release restored and healthy" >&2
        else
            echo "Recovery incomplete. Inspect $root/current and retry one rollback" >&2
            held=no
            created=no
        fi
    fi
    if [ "$held" = yes ]; then rm -f "$hold" || rc=1; fi
    if [ "$created" = yes ] && [ "$(readlink "$root/current")" = "$old" ]; then rm -rf "$new"; fi
    if [ -n "$stage" ]; then rm -rf "$stage"; fi
    unlink "$root/install.lock" || rc=1
    exit "$rc"
}
# Serialize stale marker recovery too. Never remove another installer's lock.
exec 9>>"$root/update.lock"
lock_fd 9 || fail "Another update is active"
lock="$root/install.lock"
if [ "$(readlink "$lock" 2>/dev/null || true)" = update.lock ]; then unlink "$lock"; fi
if [ "$platform" = darwin-arm64 ]; then
    /usr/bin/perl -e 'symlink "update.lock", $ARGV[0] or die "Installation locked\n"' "$lock"
else
    python3 -c 'import os,sys; os.symlink("update.lock",sys.argv[1])' "$lock"
fi
trap cleanup EXIT
trap 'exit 1' HUP INT TERM
init_host
# We hold the update lock. Remove only interrupted staging directories.
for stale in "$root"/releases/.update.????????; do
    [ -d "$stale" ] && [ ! -L "$stale" ] && [ "$stale" != "$old" ] || continue
    rm -rf "$stale"
done
stage=$(mktemp -d "$root/releases/.update.XXXXXXXX")
if [ "$mode" = rollback ]; then
    rollback_inventory > "$stage/live"
    cmp -s - "$stage/live" || fail "Deployment changed; retry"
    previous
    restore=no
    if [ -f "$hold" ]; then
        recovering=yes
    elif [ -f "$old/.update-after" ] && valid_release "$old" &&
        [ "$(files "$old")" = "$(tail -n +2 "$old/.update-after")" ]; then
        restore=yes
    fi
else
    inventory "$old" > "$stage/live"
    tar --no-same-owner -xzf - -C "$stage"
    cmp -s "$stage/before" "$stage/live" || fail "Deployment changed; retry"
    new=$(mktemp -d "$root/releases/rollout.XXXXXXXX")
    created=yes
    if [ ! -f "$stage/patch/one" ]; then cp -p "$old/one" "$new/one"; fi
    cp -Rp "$old/web" "$new/"
    if [ -d "$old/providers" ]; then cp -Rp "$old/providers" "$new/"; fi
    if [ "$platform" = darwin-arm64 ]; then
        cp -p "$old/config.json" "$old/endpoint" "$old/Caddyfile" "$old"/*.plist "$new/"
    fi
    while IFS= read -r file; do
        case "$file" in *../*|*/..) fail "Invalid path";; web/*) rm -f "$new/$file";; *) fail "Invalid removal";; esac
    done < "$stage/removed"
    if [ -d "$stage/patch" ]; then cp -R "$stage/patch/." "$new/"; fi
    # The sandboxed Linux gateway must be able to traverse the new release.
    if [ "$platform" != darwin-arm64 ]; then chmod 755 "$new"; fi
    chmod 755 "$new/one"
    files "$new" > "$stage/actual"
    cmp -s "$stage/actual" "$stage/after" || fail "Staged release failed checksum verification"
    [ "$("$new/one" version --release)" = "$(cat "$stage/identity")" ] || fail "Release version or build mismatch"
    cp "$stage/before" "$new/.update-before"
    inventory "$new" > "$new/.update-after"
fi
[ "$("$new/one" version --deployment-protocol)" = pool-v1 ] || fail "Incompatible release protocol"
case "$provider" in firecracker|qemu)
    driver="$new/providers/$provider/driver"
    chmod 755 "$driver"
    printf '{"version":1,"provider":"%s","method":"capabilities"}' "$provider" |
        "$driver" | python3 -c 'import json,sys; r=json.load(sys.stdin);sys.exit(0 if r["version"]==1 and r["result"].get("warm_pool") is True else 1)' || fail "Driver preflight failed"
    ;;
esac
restart_gateway=no
if [ "$mode" = apply ]; then
    if [ "$ssh_mode" != direct ] && ! cmp -s "$old/one" "$new/one"; then
        old_id=$("$old/one" version --runtime-id 2>/dev/null || true)
        new_id=$("$new/one" version --runtime-id 2>/dev/null || true)
        if [ -z "$old_id" ] || [ "$old_id" != "$new_id" ]; then restart_gateway=yes; fi
    fi
    echo "$restart_gateway" > "$new/.update-gateway"
    healthy || fail "Current deployment is unhealthy; no switch attempted"
elif [ "$ssh_mode" != direct ]; then
    if [ "$restore" = no ] || [ "$(cat "$old/.update-gateway" 2>/dev/null || true)" != no ] || ! healthy; then
        restart_gateway=yes
    fi
fi

# The first line identifies the candidate (apply) or source (rollback).
# Together with the recovery target these are the only allowed current links.
# The remaining lines are a
# complete inventory of the last known good release, usable without either daemon.
if [ "$recovering" = no ]; then
    [ ! -e "$hold" ] || fail "Another operation has paused updates"
    if [ "$mode" = apply ]; then
        echo "$new" > "$data/update.pending"
        cat "$stage/live" >> "$data/update.pending"
    else
        echo "$old" > "$data/update.pending"
        printf '%s\n' "$saved" >> "$data/update.pending"
    fi
    mv "$data/update.pending" "$hold"
    held=yes
fi
exec 8>>"$data/update.work"
attempt=0
until lock_fd 8 && idle; do
    attempt=$((attempt+1))
    [ "$attempt" -lt 15 ] || fail "Busy host or failed drain check. Finish machine operations, spare provisioning and SSH sessions, then retry."
    sleep 1
done
echo "Activating $new (restart gateway: $restart_gateway)"
switched=yes
if [ "$old" != "$new" ]; then switch_link "$new"; fi
restart
ready
switched=no
held=no
rm -f "$hold"
exec 8>&-
echo "Healthy $new"
# Only collect our own incremental directories, never installer releases.
if [ "$mode" = apply ]; then
    for dir in "$root"/releases/rollout.????????; do
        [ "$dir" != "$old" ] && [ "$dir" != "$new" ] && [ ! -L "$dir" ] &&
            [ -f "$dir/.update-before" ] && [ -f "$dir/.update-after" ] || continue
        rm -rf "$dir" || echo "Could not prune $dir" >&2
    done
fi
