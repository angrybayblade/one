#!/bin/sh
set -eu
root=${METALFLEET_FIXTURE:?}
case "${0##*/}" in
    ssh)
        [ "$1" = -T ]
        printf '%s\n' "$@" | grep -qx 'StrictHostKeyChecking=yes'
        printf '%s\n' "$@" | grep -qx 'ForwardAgent=no'
        while [ "$#" -gt 1 ]; do shift; done
        printf '%s\n' "$1" >> "$root/sessions"
        exec /bin/sh -c "$1"
        ;;
    id) printf '1000\n' ;;
    sudo)
        [ "$1" = -n ]
        shift
        if [ -e "$root/no-sudo" ]; then
            printf 'sudo: a password is required\n' >&2
            exit 1
        fi
        mkdir -p "$root/root-bin"
        printf '#!/bin/sh\nprintf "0\\n"\n' > "$root/root-bin/id"
        chmod +x "$root/root-bin/id"
        export PATH="$root/root-bin:$PATH"
        exec "$@"
        ;;
    uname) printf 'Linux\n' ;;
    df)
        printf 'Filesystem 1024-blocks Used Available Capacity Mounted on\n'
        printf '/dev/root 100000000 1000000 99000000 1%% /\n'
        ;;
    flock) [ "$*" = '-n 9' ] ;;
    systemctl)
        [ "$*" = 'start incus.service' ]
        printf '%s\n' "$*" >> "$root/mutations"
        ;;
    dpkg-query)
        if [ -e "$root/packages" ]; then
            printf 'install ok installed'
        fi
        ;;
    apt-get)
        printf 'apt-get %s\n' "$*" >> "$root/mutations"
        case "$1" in
            update) ;;
            install) touch "$root/packages" ;;
            *) exit 2 ;;
        esac
        ;;
    incus)
        [ "$1" = '--force-local' ]
        shift
        case "$1" in
            query|admin) ;;
            --project)
                [ "$2" = default ]
                shift 2
                case "$1" in query|admin) exit 2 ;; esac
                ;;
            *) exit 2 ;;
        esac
        case "$*" in
            'query /1.0') ;;
            'storage list -f csv -c n')
                if [ -e "$root/resources" ] || [ -e "$root/conflict" ]; then printf 'metal-fleet\n'; fi
                ;;
            'network list -f csv -c n')
                if [ -e "$root/resources" ]; then printf 'mfbr0\n'; fi
                ;;
            'profile list -f csv -c n')
                if [ -e "$root/resources" ]; then printf 'metal-fleet\n'; fi
                ;;
            'profile get metal-fleet user.one.image') ;;
            'network get mfbr0 ipv4.address') printf '10.42.0.1/24\n' ;;
            'admin init --preseed')
                cat > "$root/preseed"
                if [ -e "$root/configure-fails" ]; then
                    rm "$root/configure-fails"
                    printf 'Incus configuration interrupted\n' >&2
                    exit 1
                fi
                touch "$root/resources"
                ;;
            'storage show metal-fleet'|'network show mfbr0'|'profile show metal-fleet') [ -e "$root/resources" ] ;;
            *) printf 'unexpected Incus command: %s\n' "$*" >&2; exit 2 ;;
        esac
        ;;
    *) exit 2 ;;
esac
