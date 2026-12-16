#!/bin/sh
# Shared sandbox for the production ingress and the loopback Lima proxy.
set -eu
fail() { printf '%s\n' "$1" >&2; exit 1; }
mode=$1
case "$2" in
    one.service) controller=one.service; group=caddy; state=/var/lib/one ;;
    one-dev.service) controller=one-dev.service; group=one-ssh; state=/var/lib/one-dev ;;
    *) exit 2 ;;
esac
if [ "$mode" != direct ]; then
    if [ ! -e /etc/one/ssh-gateway-owned ]; then
        if getent passwd one-ssh >/dev/null || getent group one-ssh >/dev/null || [ -e /etc/systemd/system/one-ssh-gateway.service ]; then
            fail 'Unowned one-ssh account or service already exists.'
        fi
        touch /etc/one/ssh-gateway-owned
    fi
    getent group one-ssh >/dev/null || groupadd --system one-ssh
    if ! id one-ssh >/dev/null 2>&1; then
        useradd --system -g one-ssh --no-create-home --home-dir /nonexistent --shell /usr/sbin/nologin one-ssh
    fi
    [ "$(id -u one-ssh)" != 0 ] || fail 'Invalid SSH gateway account.'
    mkdir -p /etc/systemd/system/$controller.d
    cat > /etc/systemd/system/$controller.d/ssh.conf <<'UNIT'
[Service]
ExecStartPre=/usr/bin/install -d -o root -g one-ssh -m 2750 /run/one-ssh-control
UNIT
    cat > /etc/systemd/system/one-ssh-gateway.service <<UNIT
[Unit]
Description=One SSH byte transport
After=$controller
Wants=$controller
[Service]
User=one-ssh
Group=$group
SupplementaryGroups=one-ssh
RuntimeDirectory=one-ssh-gateway
RuntimeDirectoryMode=0750
ExecStart=/opt/one/current/one ssh-gateway
Restart=on-failure
RestartSec=2
UMask=0077
NoNewPrivileges=yes
CapabilityBoundingSet=
AmbientCapabilities=
ProtectSystem=strict
ProtectHome=yes
ProtectProc=invisible
ProtectKernelModules=yes
ProtectKernelTunables=yes
ProtectControlGroups=yes
ProtectKernelLogs=yes
PrivateTmp=yes
PrivateDevices=yes
PrivateNetwork=yes
RestrictAddressFamilies=AF_UNIX
RestrictNamespaces=yes
RestrictSUIDSGID=yes
LockPersonality=yes
MemoryDenyWriteExecute=yes
InaccessiblePaths=/etc/one $state -/var/lib/one-vmm -/run/dbus -/run/systemd/private -/var/lib/incus -/run/incus -/var/lib/caddy -/etc/caddy
LimitCORE=0
MemoryMax=192M
TasksMax=128
LimitNOFILE=1536
[Install]
WantedBy=multi-user.target
UNIT
elif [ -e /etc/one/ssh-gateway-owned ] && [ -e /etc/systemd/system/one-ssh-gateway.service ]; then
    systemctl disable --now one-ssh-gateway.service
fi
