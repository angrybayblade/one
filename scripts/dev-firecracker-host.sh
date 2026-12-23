#!/bin/sh
# Run as root inside One's dedicated Lima host.
set -eu
umask 077
cd /var/lib/one-dev/stage
port=$1
ui_port=$2
dev_login=$3
export DEBIAN_FRONTEND=noninteractive
export ONE_PROVIDER_DIR=/opt/one/current/providers
state=/var/lib/one-dev
if [ -e /etc/one/config.json ] && [ ! -e "$state/owned" ]; then
    echo 'This Linux VM already has a One installation.' >&2
    exit 1
fi
touch "$state/owned"
install -d -m 0700 /etc/one "$ONE_PROVIDER_DIR/firecracker"
driver="$ONE_PROVIDER_DIR/firecracker/driver"
install -m 0644 installer/egress-guest.py "$ONE_PROVIDER_DIR/firecracker/egress-guest.py"
# Publish complete executables while existing processes can finish using the old copy.
if ! cmp -s installer/linuxvm/driver.py "$driver" || [ ! -e "$state/prepared" ]; then
    rm -f "$state/prepared"
    install -m 0755 installer/linuxvm/driver.py "$driver.next"
    mv "$driver.next" "$driver"
    echo "Preparing Firecracker and its Ubuntu guest image…"
    "$driver" prepare firecracker
    touch "$state/prepared"
fi
binary=/opt/one/current/one
if ! cmp -s dist/one-dev-linux "$binary"; then
    install -m 0755 dist/one-dev-linux "$binary.next"
    mv "$binary.next" "$binary"
fi
mode=$(python3 - "$port" "$4" "${5:-}" <<'PY'
import json, pathlib, subprocess, sys
route = json.loads(subprocess.check_output(["ip", "-j", "-4", "route", "get", "1.1.1.1"]))[0]
if route["dev"] != "labwan":
    sys.exit("The development host needs labwan as its preferred IPv4 route for workstation SSH.")
config = dict(provider="firecracker", domain="localhost", public_ip=route["prefsrc"],
              listen="127.0.0.1:" + sys.argv[1], data_dir="/var/lib/one-dev/fleet",
              warm_pool=dict(size=int(sys.argv[2])),
              reserve=dict(cpu=1, memory_mib=1024, disk_gib=4))
if sys.argv[3]:
    config["management_ssh"] = "127.0.0.1:" + str(int(sys.argv[3]))
path = pathlib.Path("/etc/one/config.json")
if path.exists():
    previous = json.loads(path.read_text())
    config["ssh_mode"] = previous.get("ssh_mode", "direct")
    if config["ssh_mode"] not in ("direct", "migration", "tunnel"):
        sys.exit("Invalid SSH mode in development host config")
    if "ssh_limits" in previous:
        config["ssh_limits"] = previous["ssh_limits"]
print(config.get("ssh_mode", "direct"))
temp = path.with_suffix(".next")
temp.write_text(json.dumps(config))
temp.replace(path)
PY
)
sh installer/ssh-gateway.sh "$mode" one-dev.service
"$driver" firewall firecracker
sh installer/setup-firewall.sh
login_flag=
if [ "$dev_login" = 1 ]; then login_flag=--dev-login; fi
cat > /etc/systemd/system/one-dev.service <<UNIT
[Unit]
Description=One local Firecracker development controller
After=network-online.target one-firewall.service
Wants=network-online.target
Requires=one-firewall.service
[Service]
Environment=ONE_PROVIDER_DIR=$ONE_PROVIDER_DIR
ExecStart=$binary serve --config /etc/one/config.json --dev-ui http://127.0.0.1:$ui_port $login_flag
Restart=on-failure
UMask=0077
[Install]
WantedBy=multi-user.target
UNIT
if [ ! -s "$state/bootstrap.json" ]; then
    "$binary" bootstrap --config /etc/one/config.json --key "$PWD/install-key.pub" > "$state/bootstrap.next"
    mv "$state/bootstrap.next" "$state/bootstrap.json"
fi
systemctl daemon-reload
systemctl enable one-firewall.service one-dev.service
systemctl restart one-firewall.service
systemctl restart one-dev.service
if [ "$mode" != direct ]; then
    systemctl enable one-ssh-gateway.service
    systemctl restart one-ssh-gateway.service
fi
