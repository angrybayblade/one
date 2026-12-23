#!/bin/sh
# The Linux host owns KVM, guest disks and the controller. macOS owns Next.js.
set -eu
cd "$(dirname "$0")/.."
export LIMA_HOME="${XDG_DATA_HOME:-$HOME/.local/share}/one/dev-lima"
name=firecracker
state=.one/firecracker
ssh_config="$LIMA_HOME/$name/ssh.config"
remote() {
    ssh -T -F "$ssh_config" -o BatchMode=yes -o ForwardAgent=no "lima-$name" "$@"
}
boot() {
    command -v limactl >/dev/null || { echo 'Install Lima with brew install lima.' >&2; exit 1; }
    if [ -f "$LIMA_HOME/$name/lima.yaml" ]; then
        limactl start --tty=false "$name"
    else
        limactl start --tty=false --name="$name" --vm-type=vz --nested-virt --cpus=4 --memory=8 --disk=64 \
            --plain --mount-none --set='.ssh.loadDotSSHPubKeys = false | .networks = [{"vzNAT":true,"interface":"labwan","metric":50}]' template:debian-13
    fi
}
# These validated values also become arguments to the remote shell and systemd.
port() {
    case "$1" in ''|*[!0-9]*) return 1 ;; esac
    [ "$1" -ge 1024 ] && [ "$1" -le 65535 ]
}
case "$1" in
    prepare|tunnel|login) port "${2:-}" || { echo 'Invalid API port.' >&2; exit 2; } ;;
esac
case "$1" in
    prepare|tunnel) port "${3:-}" && [ "$2" != "$3" ] || { echo 'Invalid frontend port.' >&2; exit 2; } ;;
esac
management=${ONE_DEV_MANAGEMENT_PORT:-}
if [ -n "$management" ]; then
    port "$management" || { echo 'Invalid SSH management port.' >&2; exit 2; }
fi
case "$1" in
    boot) boot ;;
    prepare)
        case "${4:-}" in 0|1) ;; *) exit 2 ;; esac
        pool=${ONE_DEV_WARM_POOL_SIZE:-1}
        case "$pool" in [0-9]|[1-9][0-9]) ;; *) echo 'ONE_DEV_WARM_POOL_SIZE must be 0–99.' >&2; exit 2 ;; esac
        boot
        remote 'sudo test -c /dev/kvm && sudo test -c /dev/net/tun'
        arch=$(remote 'uname -m')
        case "$arch" in aarch64) arch=arm64 ;; *) echo "Unsupported local VZ architecture: $arch" >&2; exit 1 ;; esac
        mkdir -p dist
        CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go build -trimpath -o dist/one-dev-linux ./cmd/one
        remote 'sudo install -d -m 0700 /var/lib/one-dev/stage'
        if ! remote 'sudo test -s /var/lib/one-dev/bootstrap.json'; then
            mkdir -p "$state"
            if [ ! -e "$state/id_ed25519" ]; then
                ssh-keygen -q -t ed25519 -N '' -C one-local-firecracker -f "$state/id_ed25519"
            fi
            remote 'sudo tee /var/lib/one-dev/stage/install-key.pub >/dev/null' < "$state/id_ed25519.pub"
        fi
        COPYFILE_DISABLE=1 tar --no-xattrs -cf - dist/one-dev-linux installer/linuxvm/driver.py installer/egress-guest.py installer/setup-firewall.sh installer/ssh-gateway.sh scripts/dev-firecracker-host.sh |
            remote 'sudo tar --touch -xf - -C /var/lib/one-dev/stage'
        # shellcheck disable=SC2029 # All arguments are validated above.
        remote "sudo sh /var/lib/one-dev/stage/scripts/dev-firecracker-host.sh $2 $3 $4 $pool $management"
        ;;
    tunnel)
        api=$2
        web=$3
        set --
        if [ -n "$management" ]; then
            set -- -L "127.0.0.1:$management:127.0.0.1:$management"
        fi
        exec ssh -NT -F "$ssh_config" -S none -o ControlMaster=no -o ForwardAgent=no -o ExitOnForwardFailure=yes \
            -o ServerAliveInterval=15 -o ServerAliveCountMax=3 \
            "$@" -L "127.0.0.1:$api:127.0.0.1:$api" -R "127.0.0.1:$web:127.0.0.1:$web" "lima-$name"
        ;;
    login)
        umask 077
        mkdir -p "$state"
        endpoint="http://127.0.0.1:$2"
        # A restart must not enroll a revoked key again.
        # Keep an enrolled device and its CA pin across development restarts.
        if [ -f "$state/profile.json" ] && node -e '
            const p = JSON.parse(require("fs").readFileSync(process.argv[1]))
            process.exit(p.ssh_authority && p.endpoint === process.argv[2] ? 0 : 1)
        ' "$state/profile.json" "$endpoint"; then
            # Resuming a preview skips interactive login. Never prompt or
            # change the user's SSH config as a side effect of starting it.
            if ! grep -Fqx "Include \"$HOME/.ssh/one/localhost.conf\" # One localhost" "$HOME/.ssh/config" 2>/dev/null; then
                echo "To use ssh playground.localhost, enable hostname SSH in another terminal:"
                echo "  ONE_PROFILE=$state/profile.json one ssh-config install"
            fi
            exit 0
        fi
        token=$(remote 'sudo cat /var/lib/one-dev/bootstrap.json' | node -pe 'JSON.parse(require("fs").readFileSync(0,"utf8")).token')
        if [ ! -f "$state/profile.json" ] && [ -f "$state/id_ed25519.pub" ]; then
            ONE_ENDPOINT="$endpoint" ONE_TOKEN="$token" ONE_PROFILE="$PWD/$state/profile.json" \
                dist/one-dev login --endpoint "$endpoint" --token-env ONE_TOKEN --key "$PWD/$state/id_ed25519.pub" --yes
        else
            # Port overrides follow the running preview without changing SSH access.
            ONE_ENDPOINT="$endpoint" ONE_PROFILE="$PWD/$state/profile.json" ONE_TOKEN="$token" \
                dist/one-dev login --endpoint "$endpoint" --token-env ONE_TOKEN --skip-ssh-key
        fi
        ;;
    claim) remote 'sudo /opt/one/current/one claim --config /etc/one/config.json' ;;
    stop) exec limactl stop "$name" ;;
    *) echo 'Expected boot, prepare, tunnel, login, claim or stop.' >&2; exit 2 ;;
esac
