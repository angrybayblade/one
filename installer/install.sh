#!/bin/sh
set -eu
exec 3>&1
exec 1>&2
stage() { printf 'ONE:%s\n' "$1"; }
fail() { printf '%s\n' "$1" >&2; exit 1; }
[ "$(id -u)" = 0 ] || fail 'Root or passwordless sudo is required.'
cd "$(dirname "$0")"
[ "$(uname -s)" = Linux ] || fail 'Linux required.'
. /etc/os-release
case "$ID:$VERSION_ID" in debian:13|ubuntu:24.04) ;; *) fail 'Use Debian 13 or Ubuntu 24.04.' ;; esac
# Refuse to replace an unrelated web server or Caddy configuration.
if [ ! -e /etc/one/installer-owned ]; then
    if ss -H -ltn | awk '{print $4}' | grep -Eq ':(80|443)$'; then
        fail 'Ports 80 or 443 already in use. Existing web service left unchanged.'
    fi
    [ ! -e /etc/systemd/system/one.service ] || fail 'Unowned one.service already exists.'
    [ ! -e /etc/caddy/Caddyfile ] || fail 'Existing Caddy configuration left unchanged.'
fi
mkdir -p /opt/one
mkdir /opt/one/install.lock || fail "Another One installation or update holds the deployment lock"
trap 'rmdir /opt/one/install.lock' EXIT
[ ! -e /var/lib/one/update.hold ] || fail "Interrupted deployment. Run one rollback first."
stage verify-bundle
sha256sum -c SHA256SUMS
[ "$(./one version --deployment-protocol)" = pool-v1 ] || fail 'Incompatible controller bundle. Rebuild with make release.'
if [ -d providers ]; then
    export ONE_PROVIDER_DIR="$PWD/providers"
    chmod 0755 providers/*/driver
fi
./one check-install --candidate config.json --existing /etc/one/config.json --require-providers || fail 'Host preflight failed. Check the error above and use matching CLI and server bundles from make release.'
if grep -q '"management_ssh"' config.json; then
    ./one check-install --candidate config.json --existing /etc/one/config.json --management-only
fi
mkdir -p /etc/one
chmod 700 /etc/one
export DEBIAN_FRONTEND=noninteractive
stage provider
set --
if [ -f incus-image.sha256 ]; then set -- "$(cat incus-image.sha256)"; fi
sh ./prepare.sh "$@"
touch /etc/one/installer-owned
# The driver is supplied by the workstation. Verify its protocol separately
# after provider dependencies are available and before switching releases.
for kind in firecracker qemu; do
    if [ -x "providers/$kind/driver" ]; then
        printf '{"version":1,"provider":"%s","method":"capabilities"}' "$kind" |
            "providers/$kind/driver" | python3 -c 'import json,sys; r=json.load(sys.stdin); sys.exit(0 if r["version"]==1 and r["result"].get("warm_pool") is True else 1)' ||
            fail 'Incompatible VM driver. Rebuild with make release.'
    fi
done
stage packages
apt-get update </dev/null
apt-get install -y caddy nftables curl python3 </dev/null
stage deploy
mode=$(python3 -c 'import json;print(json.load(open("config.json")).get("ssh_mode","direct"))')
domain=$(python3 -c 'import json;print(json.load(open("config.json"))["domain"])')
sh ./ssh-gateway.sh "$mode" one.service
mkdir -p /etc/one /var/lib/one /opt/one/releases
chmod 700 /etc/one /var/lib/one
release=$(sha256sum one | cut -c1-16)
if [ -d providers ]; then
    release=$( { sha256sum one providers/*/*; } | sha256sum | cut -c1-16)
fi
release_dir="/opt/one/releases/$release"
mkdir -p "$release_dir"
install -m 0755 one "$release_dir/one"
cp -R web "$release_dir/"
if [ -d providers ]; then
    cp -R providers "$release_dir/"
fi
# Package preparation can take minutes. Freeze the old controller and check
# the verified fleet again before changing release, configuration or routing.
if [ "$mode" = tunnel ] && [ -f verified-ssh.json ]; then
    systemctl stop one.service
    if ! ./one check-install --candidate config.json --existing /etc/one/config.json --require-providers; then
        systemctl start one.service
        fail 'SSH cutover preflight failed. Kept migration mode.'
    fi
fi
if [ -d providers ]; then
    export ONE_PROVIDER_DIR="$release_dir/providers"
fi
# The release ID includes the binary; source builds inject the dashboard hash.
ln -sfn "$release_dir" /opt/one/current
install -m 0600 config.json /etc/one/config.json
install -m 0600 dns/*.token /etc/one/
stage dns
/opt/one/current/one dns-sync --config /etc/one/config.json
stage firewall
if command -v ufw >/dev/null && ufw status | grep -q "Status: active"; then
    ufw allow 80/tcp comment "One HTTP"
    ufw allow 443/tcp comment "One HTTPS"
fi
# The hook supplies guest-specific firewall rules and service dependencies.
: > /etc/one/provider-input.nft
: > /etc/one/provider-chains.nft
ONE_SSH_MODE="$mode" sh ./provider-firewall.sh
sh ./setup-firewall.sh
cat > /etc/systemd/system/one.service <<'UNIT'
[Unit]
Description=One VM controller and gateway
After=network-online.target one-firewall.service
Wants=network-online.target
Requires=one-firewall.service
[Service]
Environment=ONE_PROVIDER_DIR=/opt/one/current/providers
ExecStart=/opt/one/current/one serve --config /etc/one/config.json
Restart=on-failure
RestartSec=3
UMask=0077
NoNewPrivileges=yes
PrivateTmp=yes
ProtectKernelModules=yes
ProtectKernelLogs=yes
ProtectClock=yes
LockPersonality=yes
RestrictRealtime=yes
[Install]
WantedBy=multi-user.target
UNIT
cat > /etc/caddy/Caddyfile <<'CADDY'
{
    admin off
    on_demand_tls {
        ask http://127.0.0.1:7081/
    }
}
https:// {
    tls {
        on_demand
    }
CADDY
if [ "$mode" != direct ]; then
    cat >> /etc/caddy/Caddyfile <<CADDY
    @ssh {
        host one.$domain
        path /api/v1/ssh/connect
    }
    reverse_proxy @ssh unix//run/one-ssh-gateway/http.sock {
        header_up X-One-Client-IP {http.request.remote.host}
    }
CADDY
fi
cat >> /etc/caddy/Caddyfile <<'CADDY'
    reverse_proxy 127.0.0.1:7080 {
        header_up X-One-Client-IP {http.request.remote.host}
    }
}
CADDY
caddy validate --config /etc/caddy/Caddyfile --adapter caddyfile
stage bootstrap
systemctl stop one.service 2>/dev/null || true
set --
if [ -f install-key.pub ]; then set -- --key "$PWD/install-key.pub"; fi
/opt/one/current/one bootstrap --config /etc/one/config.json "$@" > bootstrap.json
chmod 600 bootstrap.json
stage services
systemctl daemon-reload
systemctl enable one-firewall.service one.service caddy.service
systemctl restart one-firewall.service
systemctl restart one.service
if [ "$mode" != direct ]; then
    systemctl enable one-ssh-gateway.service
    systemctl restart one-ssh-gateway.service
fi
systemctl restart caddy.service
stage ready
cat bootstrap.json >&3
