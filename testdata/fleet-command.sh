#!/bin/sh
set -eu
root=${METALFLEET_FIXTURE:?}
case "${0##*/}" in
    ssh)
        [ "$1" = -T ]
        printf '%s\n' "$@" | grep -qx 'StrictHostKeyChecking=yes'
        while [ "$#" -gt 1 ]; do shift; done
        sed "s|/run/lock/metal-fleet.lock|$root/lock|g" | /bin/sh -c "$1"
        ;;
    ip) printf '2: eth0    inet 203.0.113.10/24 scope global eth0\n' ;;
    ss) printf 'LISTEN 0 4096 0.0.0.0:2201 0.0.0.0:*\n' ;;
    flock) [ "$*" = '-w 15 9' ] ;;
    incus)
        [ "$1 $2 $3" = '--force-local --project default' ]
        shift 3
        case "$*" in
            'network get mfbr0 ipv4.address') printf '10.42.0.1/24\n' ;;
            'network list-leases mfbr0 -f csv') printf 'other-vm,00:11:22:aa:bb:cc,10.42.0.102,DYNAMIC\n' ;;
            'list -f csv -c user.metalfleet.ssh-port,devices:eth0.ipv4.address')
                for vm in "$root"/vms/*; do
                    [ -d "$vm" ] || continue
                    awk -F, '{print $1 "," $3}' "$vm/endpoints"
                done
                ;;
            'list type=virtual-machine user.metalfleet.managed=true -f csv -c ns,user.metalfleet.ssh-port,user.metalfleet.ssh-ip')
                for vm in "$root"/vms/*; do
                    [ -d "$vm" ] || continue
                    printf '%s,%s,%s\n' "${vm##*/}" "$(cat "$vm/state")" "$(cut -d, -f1,2 "$vm/endpoints")"
                done
                ;;
            'init images:debian/trixie/cloud '*" --vm --profile metal-fleet")
                vm="$root/vms/$3"
                [ ! -e "$vm" ] || { printf 'Instance already exists\n' >&2; exit 1; }
                mkdir "$vm"
                cat > "$vm/config"
                port=$(sed -n 's/.*user.metalfleet.ssh-port: "\([0-9]*\)"/\1/p' "$vm/config")
                listen=$(sed -n 's/.*user.metalfleet.ssh-ip: "\([0-9.]*\)"/\1/p' "$vm/config")
                guest=$(sed -n 's/.*ipv4.address: "\([0-9.]*\)"/\1/p' "$vm/config")
                printf '%s,%s,%s\n' "$port" "$listen" "$guest" > "$vm/endpoints"
                printf 'STOPPED\n' > "$vm/state"
                ;;
            'config get '*" user.metalfleet.managed")
                if [ -d "$root/vms/$3" ]; then printf 'true\n'; fi
                ;;
            'list '*" type=virtual-machine -f csv -c ns")
                printf '%s,%s\n' "$2" "$(cat "$root/vms/$2/state")"
                ;;
            'start '*)
                if [ -f "$root/fail-start" ]; then
                    printf 'QEMU failed to start\n' >&2
                    exit 1
                fi
                printf 'RUNNING\n' > "$root/vms/$2/state"
                ;;
            'stop '*" --timeout 60") printf 'STOPPED\n' > "$root/vms/$2/state" ;;
            'delete '*)
                [ "$(cat "$root/vms/$2/state")" = STOPPED ]
                rm "$root/vms/$2/"*
                rmdir "$root/vms/$2"
                ;;
            *) printf 'unexpected Incus command %s\n' "$*" >&2; exit 2 ;;
        esac
        ;;
    *) exit 2 ;;
esac
