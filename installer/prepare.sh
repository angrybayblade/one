#!/bin/sh
set -eu

phase() { printf 'METALFLEET:%s\n' "$1"; }
fail() { printf '%s\n' "$1" >&2; exit 1; }
incus() { command incus --force-local --project default "$@"; }

preflight() {
    [ "$(uname -s)" = Linux ] || fail 'The target must run Linux.'
    [ -r /etc/os-release ] || fail 'Cannot identify the target Linux distribution.'
    . /etc/os-release
    case "$ID:$VERSION_ID" in
        debian:13) packages='incus' ;;
        ubuntu:24.04) packages='incus qemu-system' ;;
        *) fail "Unsupported target: $ID $VERSION_ID. Use Debian 13 or Ubuntu 24.04 LTS." ;;
    esac
    [ -c /dev/kvm ] || fail 'KVM is unavailable. Verify that hardware virtualization is enabled.'
    command -v apt-get >/dev/null || fail 'APT is unavailable.'
    command -v systemctl >/dev/null || fail 'systemd is required.'
    command -v flock >/dev/null || fail 'flock is required.'
    df -Pk /var/lib | awk 'NR == 2 && $4 >= 10485760 { ready = 1 } END { exit !ready }' ||
        fail 'At least 10 GiB free under /var/lib is required.'
}

prepare() {
    [ "$(id -u)" = 0 ] || fail 'Use root or a login with noninteractive sudo.'
    preflight
    exec 9>/run/lock/metal-fleet.lock
    flock -n 9 || fail 'Another Metal Fleet installer is running on this host.'

    phase packages
    missing=0
    for package in $packages; do
        if [ "$(dpkg-query -W -f='${Status}' "$package" 2>/dev/null || true)" != 'install ok installed' ]; then
            missing=1
        fi
    done
    if [ "$missing" = 1 ]; then
        export DEBIAN_FRONTEND=noninteractive
        apt-get update </dev/null
        apt-get install -y $packages </dev/null
    fi
    systemctl start incus.service
    command incus --force-local query /1.0 >/dev/null

    phase configure
    state=/var/lib/metal-fleet-installer
    pools=$(incus storage list -f csv -c n)
    networks=$(incus network list -f csv -c n)
    profiles=$(incus profile list -f csv -c n)
    if [ ! -d "$state" ]; then
        if printf '%s\n%s\n%s\n' "$pools" "$networks" "$profiles" | grep -qxE 'metal-fleet|mfbr0'; then
            fail 'A Metal Fleet resource name is already in use. Resolve the conflict before enrolling.'
        fi
        mkdir -m 0700 "$state"
    fi

    ipv4=auto
    if printf '%s\n' "$networks" | grep -qx mfbr0; then
        ipv4=$(incus network get mfbr0 ipv4.address)
        case "$ipv4" in
            ''|*[!0-9./]*) fail 'The existing Metal Fleet bridge has an unexpected IPv4 configuration.' ;;
        esac
    fi
    image_config=""
    pin=""
    if printf '%s\n' "$profiles" | grep -qx metal-fleet; then
        pin=$(incus profile get metal-fleet user.one.image)
    fi
    if [ "$#" -gt 0 ]; then
        requested=$1
        printf '%s\n' "$requested" | grep -Eq '^[0-9a-f]{64}$' || fail 'Invalid requested Incus image fingerprint.'
        [ -z "$pin" ] || [ "$pin" = "$requested" ] || fail 'The requested image differs from the existing fleet pin.'
        if ! incus image info "local:$requested" >/dev/null 2>&1; then
            incus image copy "images:$requested" local: --vm --alias one-debian-trixie-vm
        fi
        pin=$requested
    fi
    if [ -n "$pin" ]; then
        printf '%s\n' "$pin" | grep -Eq '^[0-9a-f]{64}$' || fail 'Invalid pinned Incus image fingerprint.'
        image_config="  config: {user.one.image: '$pin'}"
    fi
    command incus --force-local admin init --preseed <<PRESEED
storage_pools:
- name: metal-fleet
  driver: dir
networks:
- name: mfbr0
  type: bridge
  config:
    ipv4.address: "$ipv4"
    ipv4.nat: "true"
    ipv6.address: "none"
profiles:
- name: metal-fleet
$image_config
  devices:
    root:
      type: disk
      path: /
      pool: metal-fleet
    eth0:
      type: nic
      name: eth0
      network: mfbr0
PRESEED

    phase verify
    incus storage show metal-fleet >/dev/null
    incus network show mfbr0 >/dev/null
    incus profile show metal-fleet >/dev/null
    phase ready
}

prepare "$@"
