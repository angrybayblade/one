#!/bin/sh
set -eu

incus() { command incus --force-local --project default "$@"; }
fail() { printf '%s\n' "$1" >&2; exit 1; }

list_vms() {
    incus list type=virtual-machine user.metalfleet.managed=true -f csv \
        -c 'ns,user.metalfleet.ssh-port,user.metalfleet.ssh-ip'
}

create_vm() {
    listen_ip=$1
    key=$2
    ips=$(ip -o -4 addr show scope global)
    if ! printf '%s\n' "$ips" | awk '{split($4, address, "/"); print address[1]}' | grep -Fxq "$listen_ip"; then
        fail 'The configured SSH IPv4 must be assigned to the Incus host.'
    fi

    bridge=$(incus network get mfbr0 ipv4.address)
    if ! printf '%s\n' "$bridge" | grep -Eq '^([0-9]{1,3}\.){3}[0-9]{1,3}/24$'; then
        fail 'The Metal Fleet bridge must have an IPv4 /24.'
    fi
    gateway=${bridge%/*}
    prefix=${gateway%.*}
    reservations=$(incus list -f csv -c 'user.metalfleet.ssh-port,devices:eth0.ipv4.address')
    leases=$(incus network list-leases mfbr0 -f csv)
    listeners=$(ss -H -ltn)
    used_ports=$(printf '%s\n' "$reservations" | cut -d , -f 1)
    used_addresses=$(printf '%s\n' "$reservations" | cut -d , -f 2; printf '%s\n' "$leases" | cut -d , -f 3)
    listening_ports=$(printf '%s\n' "$listeners" | awk '{n=split($4,address,":"); if (n>1) print address[n]}')

    port=2201
    while [ "$port" -le 2299 ]; do
        guest="$prefix.$((port - 2100))"
        if [ "$guest" != "$gateway" ] && ! printf '%s\n' "$used_addresses" | grep -Fxq "$guest" &&
           ! printf '%s\n%s\n' "$used_ports" "$listening_ports" | grep -Fxq "$port"; then
            break
        fi
        port=$((port + 1))
    done
    [ "$port" -le 2299 ] || fail 'No guest IP and SSH port pair is available in 2201–2299.'
    # Use a locally administered MAC derived from the reserved address.
    mac=$(printf '%s' "$guest" | awk -F . '{printf "02:6d:%02x:%02x:%02x:%02x", $1, $2, $3, $4}')

    incus init images:debian/trixie/cloud "$name" --vm --profile metal-fleet >&2 <<CONFIG
config:
  user.metalfleet.managed: "true"
  user.metalfleet.ssh-port: "$port"
  user.metalfleet.ssh-ip: "$listen_ip"
  limits.cpu: "1"
  limits.memory: 1GiB
  cloud-init.user-data: |
    #cloud-config
    users:
      - name: fleet
        groups: [sudo]
        shell: /bin/bash
        lock_passwd: true
        sudo: "ALL=(ALL) NOPASSWD:ALL"
        ssh_authorized_keys:
          - "$key"
    ssh_pwauth: false
    disable_root: true
    packages: [openssh-server]
  cloud-init.network-config: |
    version: 1
    config:
      - type: physical
        name: eth0
        mac_address: "$mac"
        subnets:
          - type: static
            address: $guest/24
            gateway: $gateway
            dns_nameservers: [$gateway]
devices:
  eth0:
    type: nic
    name: eth0
    network: mfbr0
    hwaddr: "$mac"
    ipv4.address: "$guest"
    security.ipv4_filtering: "true"
  cloud-init:
    type: disk
    source: cloud-init:config
  fleet-ssh:
    type: proxy
    nat: "true"
    listen: "tcp:$listen_ip:$port"
    connect: "tcp:$guest:22"
CONFIG
    if ! incus start "$name" >&2; then
        fail "Created $name, but it did not start. Check the Incus error above and retry Start."
    fi
}

[ "$#" -ge 1 ] || fail 'Missing VM action.'
if [ "$1" = list ]; then
    list_vms
    exit
fi

[ "$#" -ge 2 ] || fail 'Missing VM name.'
name=$2
printf '%s\n' "$name" | grep -Eq '^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$' || fail 'Invalid VM name.'
exec 9>/run/lock/metal-fleet.lock
flock -w 15 9 || fail 'The host is busy with another Metal Fleet operation.'

if [ "$1" = create ]; then
    create_vm "$3" "$4"
else
    [ "$(incus config get "$name" user.metalfleet.managed)" = true ] || fail 'VM is not managed by Metal Fleet.'
    state=$(incus list "$name" type=virtual-machine -f csv -c ns)
    state=$(printf '%s\n' "$state" | awk -F , -v name="$name" '$1 == name { print tolower($2) }')
    [ -n "$state" ] || fail 'VM is not managed by Metal Fleet.'
    case "$1" in
        start) [ "$state" = running ] || incus start "$name" >&2 ;;
        stop) [ "$state" = stopped ] || incus stop "$name" --timeout 60 >&2 ;;
        delete)
            [ "$state" = stopped ] || incus stop "$name" --timeout 60 >&2
            incus delete "$name" >&2
            ;;
        *) fail 'Unknown VM action.' ;;
    esac
fi
list_vms
