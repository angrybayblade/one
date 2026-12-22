#!/usr/bin/python3
"""One v1 executable driver for Firecracker and QEMU/KVM on Linux."""

from contextlib import contextmanager
import fcntl
import gzip
import hashlib
import ipaddress
import base64
import shlex
import json
import os
from pathlib import Path
import platform
import pwd
import re
import shutil
import socket
import subprocess
import sys
import tarfile
import tempfile
import time

# Root-owned control records and guest data are kept in separate directories.
BASE = Path("/var/lib/one-vmm")
CONFIG = Path("/etc/one/config.json")
FIRST_PORT = 2201
SLOTS = 99
IMAGE_RELEASE = "release-20261017"
FC_VERSION = "v1.18.0"
IMAGE_HASHES = {
    "amd64": ("04e8f2461a16a44e78a370284471f29616cdd9baf1893df25807b71f985b6c94",
              "41ba36d860aa0b0cd995f4ca8856d80249b244577e704929b55be13fbd1ebd2f",
              "bf276ffc12872256080890698b42db0dc9c5a469c896d8b59af6bc4e723cd186"),
    "arm64": ("50e24e1fb79e89116e939d90aa7738f7af48c442fa1bc2510131e0b39c50348e",
              "353bab8eeaad9caf931dd85fd7a7bf8800d2669d759c0369ffaba7abc03a7aff",
              "86e1b682fc0655e7b6d455c44f8ea2d7f0d35a8ff097e292da6ee46a206041fd"),
}
FC_HASHES = {
    "x86_64": "1ac8eec866dd5eea14efecf6323e22b23eea24054545338a5b34bc5bca6623cd",
    "aarch64": "2a6130ff0338901ff9d7fbd73ce046c6b1c6123889dc84a34d678aa53bd0c0c2",
}


def run(*args, **kwargs):
    kwargs.setdefault("stdout", subprocess.PIPE)
    return subprocess.run(args, check=True, **kwargs).stdout


def read_json(path):
    return json.loads(path.read_text())


def save_json(path, obj):
    with tempfile.NamedTemporaryFile(dir=path.parent, delete=False, mode="w") as f:
        json.dump(obj, f)
        f.flush()
        os.fsync(f.fileno())
    os.replace(f.name, path)


def checked_download(url, digest, dest):
    run("curl", "--fail", "--silent", "--show-error", "--location", "--retry", "3",
        "--proto", "=https", "--proto-redir", "=https", "--output", dest, url)
    with dest.open("rb") as f:
        checksum = hashlib.sha256()
        for block in iter(lambda: f.read(1024 * 1024), b""):
            checksum.update(block)
    if checksum.hexdigest() != digest:
        raise ValueError("checksum mismatch for " + dest.name)


def install_images(arch):
    # Publish the kernel, initrd and matching root disk as one immutable image.
    dest = BASE / IMAGE_RELEASE
    if dest.is_dir():
        return
    url = "https://cloud-images.ubuntu.com/releases/noble/" + IMAGE_RELEASE + "/"
    stem = "ubuntu-24.04-server-cloudimg-" + arch
    with tempfile.TemporaryDirectory(dir=BASE) as tmp:
        stage = Path(tmp) / "image"
        stage.mkdir()
        disk, kernel, initrd = IMAGE_HASHES[arch]
        qcow = Path(tmp) / "base.qcow2"
        checked_download(url + stem + ".img", disk, qcow)
        checked_download(url + "unpacked/" + stem + "-vmlinuz-generic", kernel, stage / "kernel")
        checked_download(url + "unpacked/" + stem + "-initrd-generic", initrd, stage / "initrd")
        if arch == "arm64":
            with gzip.open(stage / "kernel", "rb") as src, (stage / "Image").open("wb") as out:
                shutil.copyfileobj(src, out)
            (stage / "Image").replace(stage / "kernel")
        run("qemu-img", "convert", "-f", "qcow2", "-O", "raw", qcow, stage / "base.raw")
        for path in stage.iterdir():
            path.chmod(0o444)
        stage.rename(dest)


def install_firecracker():
    dest = BASE / FC_VERSION
    if dest.exists():
        return
    arch = platform.machine()
    pkg = "firecracker-" + FC_VERSION + "-" + arch + ".tgz"
    with tempfile.TemporaryDirectory(dir=BASE) as tmp:
        stage = Path(tmp) / "bin"
        stage.mkdir()
        archive = Path(tmp) / pkg
        checked_download("https://github.com/firecracker-microvm/firecracker/releases/download/"
                         + FC_VERSION + "/" + pkg, FC_HASHES[arch], archive)
        with tarfile.open(archive) as tar:
            for binary in ("jailer", "firecracker"):
                member = next(m for m in tar if Path(m.name).name == binary+"-"+FC_VERSION+"-"+arch and m.isfile())
                with tar.extractfile(member) as src, (stage/binary).open("wb") as out:
                    shutil.copyfileobj(src, out)
                (stage/binary).chmod(0o755)
        stage.rename(dest)


def choose_subnet():
    routes = json.loads(run("ip", "-j", "-4", "route", "show", "table", "all"))
    used = [ipaddress.ip_network(r["dst"], strict=False) for r in routes if r.get("dst") not in (None, "default", "0.0.0.0/0")]
    for i in range(231, 0, -1):
        subnet = ipaddress.ip_network("10.%d.0.0/23" % i)
        if not any(subnet.overlaps(net) for net in used):
            return str(subnet)
    raise ValueError("no free /23 guest network")


def prepare(kind):
    if not Path("/dev/kvm").is_char_device() or not Path("/dev/net/tun").is_char_device():
        raise ValueError("this provider needs Linux KVM and TAP devices")
    with open("/dev/kvm", "rb+", buffering=0) as device:
        if fcntl.ioctl(device, 0xAE00) != 12:  # KVM_GET_API_VERSION
            raise ValueError("unsupported KVM API")
    arch = {"x86_64": "amd64", "aarch64": "arm64"}[platform.machine()]
    packages = ["curl", "ca-certificates", "cloud-image-utils", "iproute2", "nftables",
                "qemu-utils", "openssh-client", "python3-yaml", "genisoimage", "procps"]
    if kind == "qemu":
        packages.append("qemu-system-x86" if arch == "amd64" else "qemu-system-arm")
    run("apt-get", "update")
    run("apt-get", "install", "-y", "--no-install-recommends", *packages)
    BASE.mkdir(mode=0o700, exist_ok=True)
    with (BASE / "prepare.lock").open("a") as lock:
        fcntl.flock(lock, fcntl.LOCK_EX)
        if not (BASE / "network.json").exists():
            save_json(BASE / "network.json", choose_subnet())
        install_images(arch)
        if kind == "firecracker":
            install_firecracker()
        (BASE / kind / "machines").mkdir(parents=True, exist_ok=True)
    # Systemd starts only machines One's reconciler wants running.
    unit_path = Path("/etc/systemd/system/one-" + kind + "@.service")
    if unit_path.exists() and not unit_path.read_text().startswith("# Managed by One\n"):
        raise ValueError("unowned service template " + str(unit_path))
    driver = "/opt/one/current/providers/" + kind + "/driver"
    unit_path.write_text(f"""# Managed by One
[Unit]
Description=One {kind} guest %i
After=network-online.target one-firewall.service
Wants=one-firewall.service
[Service]
Type=simple
UMask=0077
ExecStart={driver} run {kind} %i
ExecStop={driver} poweroff {kind} %i
ExecStopPost={driver} detach {kind} %i
TimeoutStopSec=100s
KillMode=control-group
LimitCORE=0
StandardOutput=null
StandardError=journal
""")
    run("systemctl", "daemon-reload")


def addressing(slot, subnet):
    if slot not in range(SLOTS):
        raise ValueError("invalid VM network slot")
    start = subnet.network_address + slot * 4
    return str(start + 1), str(start + 2)


def firewall(kind):
    subnet = ipaddress.ip_network(read_json(BASE / "network.json"))
    public = str(ipaddress.IPv4Address(read_json(CONFIG)["public_ip"]))
    routes = json.loads(run("ip", "-j", "-4", "route", "get", "1.1.1.1"))
    wan = routes[0]["dev"]
    if not re.fullmatch(r"[\w.-]{1,15}", wan):
        raise ValueError("unexpected uplink interface")
    pairs, forwards = [], []
    for slot in range(SLOTS):
        _, guest = addressing(slot, subnet)
        pairs.append(f'"onetap{slot}" . {guest}')
        forwards.append(f'        tcp dport {FIRST_PORT+slot} dnat ip to {guest}:22')
    # Only ports belonging to a running VM enter the NAT chain.
    sources = ", ".join(pairs)
    rules = "" if read_json(CONFIG).get("ssh_mode") == "tunnel" else "\n".join(forwards)
    Path("/etc/one/provider-input.nft").write_text(
        '        iifname "onetap*" ct direction reply ct state established accept\n'
        '        iifname "onetap*" iifname . ip saddr @vm_sources ct status dnat tcp dport 7443 accept\n'
        '        iifname "onetap*" drop\n')
    Path("/etc/one/provider-chains.nft").write_text(f"""
    set vm_ports {{ type inet_service; }}
    set vm_sources {{ type ifname . ipv4_addr; elements = {{ {sources} }} }}
    chain vm_ssh {{
{rules}
    }}
    chain vm_nat_in {{
        type nat hook prerouting priority dstnat; policy accept;
        iifname "onetap*" ip daddr 192.0.2.1 tcp dport 443 redirect to :7443
        iifname "{wan}" ip daddr {public} tcp dport @vm_ports jump vm_ssh
    }}
    chain vm_forward {{
        type filter hook forward priority -5; policy accept;
        iifname "onetap*" oifname "{wan}" iifname . ip saddr @vm_sources ct direction reply ct state established,related accept
        iifname "onetap*" ip daddr @non_internet_v4 drop
        iifname "onetap*" oifname "{wan}" iifname . ip saddr @vm_sources accept
        iifname "onetap*" drop
        oifname "onetap*" ct state established,related accept
        oifname "onetap*" ct status dnat tcp dport 22 accept
        oifname "onetap*" drop
    }}
    chain vm_nat_out {{
        type nat hook postrouting priority srcnat; policy accept;
        ip saddr {subnet} oifname "{wan}" masquerade
    }}
""")
    dropins = Path("/etc/systemd/system/one-firewall.service.d")
    dropins.mkdir(parents=True, exist_ok=True)
    (dropins / "provider.conf").write_text(
        f"[Service]\nExecStartPost=/opt/one/current/providers/{kind}/driver restore {kind}\n")
    Path("/etc/sysctl.d").mkdir(exist_ok=True)
    Path("/etc/sysctl.d/80-one-vm-forward.conf").write_text("net.ipv4.ip_forward=1\n")
    run("sysctl", "-w", "net.ipv4.ip_forward=1")
    if shutil.which("ufw") and b"Status: active" in run("ufw", "status"):
        run("ufw", "allow", "in", "on", "onetap+", "from", str(subnet), "to", "any", "port", "7443", "proto", "tcp")
        run("ufw", "route", "allow", "out", "on", wan, "from", str(subnet))
        if read_json(CONFIG).get("ssh_mode") != "tunnel":
            run("ufw", "route", "allow", "in", "on", wan, "to", str(subnet), "port", "22", "proto", "tcp")


@contextmanager
def forwarding_lock():
    # Firewall reloads and systemd hooks run independently of driver mutations.
    with (BASE / "forwarding.lock").open("a") as lock:
        fcntl.flock(lock, fcntl.LOCK_EX)
        yield


def set_port(record, enabled):
    if read_json(CONFIG).get("ssh_mode") == "tunnel":
        return
    port = record["network"]["ssh_port"] or FIRST_PORT + record["slot"]
    op = "add" if enabled else "destroy"
    run("nft", op, "element", "inet", "one", "vm_ports", "{", str(port), "}")


def tap_alias(record):
    try:
        return (Path("/sys/class/net") / tap_name(record) / "ifalias").read_text().strip()
    except FileNotFoundError:
        return None


def restore_forwarding(kind):
    with forwarding_lock():
        for directory in (BASE / kind / "machines").iterdir():
            if directory.name.startswith("."):
                continue
            record = read_json(directory / "record.json")
            if tap_alias(record) == "one:" + record["id"] + ":ssh":
                set_port(record, True)


def capacity():
    memory = next(line for line in Path("/proc/meminfo").read_text().splitlines() if line.startswith("MemTotal:"))
    stat = os.statvfs(BASE)
    return {"total": {"cpu": len(os.sched_getaffinity(0)), "memory_mib": int(memory.split()[1]) // 1024,
                      "disk_gib": stat.f_blocks * stat.f_frsize >> 30},
            "free_disk_gib": stat.f_bavail * stat.f_frsize >> 30}


def plan_network(public, reserved, private=False):
    subnet = ipaddress.ip_network(read_json(BASE / "network.json"))
    for slot in range(SLOTS):
        _, ip = addressing(slot, subnet)
        port = FIRST_PORT + slot
        if any(n["ip"] == ip or (not private and n["ssh_port"] == port) for n in reserved):
            continue
        if Path("/sys/class/net/onetap%d" % slot).exists():
            continue
        if private:
            return {"ip": ip, "slot": slot + 1, "ssh_host": "", "ssh_port": 0}
        with socket.socket() as sock:
            try:
                sock.bind((public, port))
            except OSError:
                continue
        return {"ip": ip, "slot": slot + 1, "ssh_host": public, "ssh_port": port}
    raise ValueError("no available VM network slots")


def valid_name(name):
    if not re.fullmatch(r"[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?", name):
        raise ValueError("invalid machine name")
    return name


def unit(kind, name):
    return "one-%s@%s.service" % (kind, valid_name(name))


def machine_dir(kind, name):
    return BASE / kind / "machines" / valid_name(name)


def state(kind, name):
    value = run("systemctl", "show", "--property=ActiveState", "--value", unit(kind, name)).decode().strip()
    states = {"active": "running", "activating": "starting", "deactivating": "stopping",
              "inactive": "stopped", "failed": "error"}
    if value not in states:
        raise ValueError("unexpected systemd state: " + value)
    return states[value]


def inventory(kind):
    found = []
    for entry in sorted((BASE / kind / "machines").iterdir()):
        if entry.name.startswith("."):
            continue  # interrupted staging directories are never published
        record = read_json(entry / "record.json")
        if record["name"] != entry.name or not (entry / "data/root.raw").is_file():
            raise ValueError("incomplete VM record for " + entry.name)
        record["network"]["slot"] = record["slot"] + 1
        observed = state(kind, entry.name)
        ready = ("one:" + record["id"] + ":ssh", "one:" + record["id"] + ":empty")
        found.append({k: record[k] for k in ("id", "name", "resources", "network")} |
                     {"pooled": record.get("pooled", False), "state": observed, "access_pending": observed == "running" and tap_alias(record) not in ready})
    return found


def account_for(slot):
    name = "one-vmm-%d" % slot
    try:
        pw = pwd.getpwnam(name)
    except KeyError:
        run("useradd", "--system", "--user-group", "--no-create-home", "--home-dir", "/nonexistent",
            "--shell", "/usr/sbin/nologin", "--comment", "One VM runtime", name)
        pw = pwd.getpwnam(name)
    if pw.pw_gecos != "One VM runtime" or pw.pw_uid == 0 or pw.pw_gid == 0:
        raise ValueError("unowned service account " + name)
    return pw


def guest_seed(directory, machine, cloud_init, gateway, mac):
    import yaml
    for key in ("management", "host"):
        run("ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-f", directory / key)
    ip = machine["network"]["ip"]
    hostkey = (directory / "host.pub").read_text().strip()
    (directory / "known_hosts").write_text(ip + " " + hostkey + "\n")
    bootstrap = yaml.safe_load(cloud_init)
    # These packages ship in both pinned Noble images. Avoid a full apt index
    # refresh on first boot, while honoring any additional requested packages.
    installed = ("openssh-server", "cloud-guest-utils", "python3", "curl", "rsync")
    packages = [p for p in bootstrap.pop("packages", []) if p not in installed]
    if packages:
        bootstrap["packages"] = packages
    bootstrap["ssh_keys"] = {"ed25519_private": (directory / "host").read_text(), "ed25519_public": hostkey}
    bootstrap.setdefault("write_files", []).extend([
        {"path": "/etc/ssh/sshd_config.d/00-one-access.conf", "permissions": "0644",
         "content": "AuthorizedKeysFile /etc/ssh/one_authorized_keys /etc/ssh/one_management_key\n"
                    "AllowUsers fleet\nPasswordAuthentication no\nKbdInteractiveAuthentication no\n"},
        {"path": "/etc/ssh/one_management_key", "permissions": "0644",
         "content": f'from="{gateway}",restrict ' + (directory / "management.pub").read_text()},
        {"path": "/etc/ssh/one_authorized_keys", "permissions": "0644", "content": ""},
    ])
    # cloud-init's ssh module restarts ssh after installing the pinned host key.
    user = directory / "user-data"
    user.write_text("#cloud-config\n" + yaml.safe_dump(bootstrap))
    meta = directory / "meta-data"
    meta.write_text(json.dumps({"instance-id": machine["id"], "local-hostname": machine["name"]}))
    network = directory / "network-config"
    network.write_text(json.dumps({"version": 2, "ethernets": {"one": {
        "match": {"macaddress": mac}, "dhcp4": False, "addresses": [ip + "/30"],
        "routes": [{"to": "default", "via": gateway}],
        "nameservers": {"addresses": ["1.1.1.1", "9.9.9.9"]}}}}))
    run("cloud-localds", "--network-config=" + str(network), directory / "data/seed.img", user, meta)
    for path in (directory / "host", directory / "host.pub", user, meta, network):
        path.unlink()


def create_disk(kind, machine, cloud_init):
    directory = machine_dir(kind, machine["name"])
    subnet = ipaddress.ip_network(read_json(BASE / "network.json"))
    net = machine["network"]
    if "slot" not in net:
        # A pre-upgrade create may have been queued before its disk existed.
        net["slot"] = (int(ipaddress.IPv4Address(net["ip"])) - int(subnet.network_address)) // 4 + 1
    slot = net["slot"] - 1
    gateway, ip = addressing(slot, subnet)
    if machine["network"]["ip"] != ip or machine["network"]["ssh_port"] not in (0, FIRST_PORT + slot):
        raise ValueError("invalid VM network reservation")
    pw = account_for(slot)
    mac = "02:01:00:00:00:%02x" % slot
    with tempfile.TemporaryDirectory(prefix=".create-" + machine["id"] + "-", dir=directory.parent) as tmp:
        stage = Path(tmp) / "vm"
        data = stage / "data"
        data.mkdir(parents=True)
        guest_seed(stage, machine, cloud_init, gateway, mac)
        for asset in ("kernel", "initrd"):
            os.link(BASE / IMAGE_RELEASE / asset, data / asset)
        disk = data / "root.raw"
        run("cp", "--sparse=always", "--reflink=auto", BASE / IMAGE_RELEASE / "base.raw", disk)
        disk.chmod(0o600)
        size = machine["resources"]["disk_gib"] << 30
        if disk.stat().st_size > size:
            raise ValueError("requested disk is smaller than the base image")
        os.truncate(disk, size)
        os.chown(disk, pw.pw_uid, pw.pw_gid)
        os.chown(data / "seed.img", 0, pw.pw_gid)
        (data / "seed.img").chmod(0o440)
        data.chmod(0o711)
        record = dict(machine, slot=slot, uid=pw.pw_uid, gid=pw.pw_gid, mac=mac)
        save_json(stage / "record.json", record)
        stage.rename(directory)
    return record


def tap_name(record):
    return "onetap%d" % record["slot"]


def detach(record):
    with forwarding_lock():
        tap = tap_name(record)
        owner = "one:" + record["id"]
        alias = tap_alias(record)
        if alias not in (None, owner, owner + ":ssh", owner + ":empty"):
            raise ValueError("network device belongs to another owner: " + tap)
        set_port(record, False)
        if alias:
            run("ip", "link", "del", "dev", tap)


def attach(record):
    tap = tap_name(record)
    detach(record)
    run("nft", "list", "set", "inet", "one", "vm_ports")
    run("ip", "tuntap", "add", "dev", tap, "mode", "tap", "user", str(record["uid"]))
    run("ip", "link", "set", "dev", tap, "alias", "one:" + record["id"])
    gateway = ipaddress.ip_address(record["network"]["ip"]) - 1
    run("ip", "address", "add", str(gateway) + "/30", "dev", tap)
    run("ip", "link", "set", tap, "up")


BOOT_ARGS = "root=LABEL=cloudimg-rootfs rootwait rw ds=nocloud panic=1"


def qemu_args(record):
    arch = platform.machine()
    machine = "q35" if arch == "x86_64" else "virt"
    r = record["resources"]
    return ["qemu-system-" + arch, "-machine", machine + ",accel=kvm", "-cpu", "host",
            "-smp", str(r["cpu"]), "-m", str(r["memory_mib"]), "-nodefaults", "-no-reboot",
            "-display", "none", "-monitor", "none", "-serial", "none", "-kernel", "kernel",
            "-initrd", "initrd", "-append", BOOT_ARGS,
            "-drive", "file=root.raw,format=raw,if=virtio", "-drive", "file=seed.img,format=raw,if=virtio,readonly=on",
            "-netdev", "tap,id=net0,ifname="+tap_name(record)+",script=no,downscript=no",
            "-device", "virtio-net-pci,romfile=,netdev=net0,mac="+record["mac"]]


def fc_config(record):
    r = record["resources"]
    return {"machine-config": {"vcpu_count": r["cpu"], "mem_size_mib": r["memory_mib"]},
            "boot-source": {"kernel_image_path": "kernel", "initrd_path": "initrd", "boot_args": BOOT_ARGS},
            "drives": [{"drive_id": "root", "path_on_host": "root.raw", "is_root_device": False, "is_read_only": False},
                       {"drive_id": "seed", "path_on_host": "seed.img", "is_root_device": False, "is_read_only": True}],
            "network-interfaces": [{"iface_id": "net0", "host_dev_name": tap_name(record), "guest_mac": record["mac"]}]}


def jail_id(machine_id):
    # Firecracker accepts alphanumerics and hyphens. Keep previously valid
    # vm- names distinct from One's canonical vm_ identities.
    return machine_id.replace("vm_", "one-", 1)


def launch(kind, record, directory):
    attach(record)
    data = directory / "data"
    if kind == "firecracker":
        # Jailer creates its own binary/devices and drops to the per-VM UID.
        base = BASE / "jails"
        instance = jail_id(record["id"])
        jail = base / "firecracker" / instance / "root"
        # Jailer creates devices and the executable exclusively. Discard the
        # old jail on each start. The durable disk has a separate hard link.
        if jail.parent.exists():
            shutil.rmtree(jail.parent)
        jail.mkdir(mode=0o755, parents=True)
        for name in ("root.raw", "seed.img", "kernel", "initrd"):
            os.link(data / name, jail / name)
        save_json(jail / "config.json", fc_config(record))
        (jail / "config.json").chmod(0o444)
        binary = BASE / FC_VERSION
        args = [str(binary/"jailer"), "--id", instance, "--exec-file", str(binary/"firecracker"),
                "--uid", str(record["uid"]), "--gid", str(record["gid"]), "--chroot-base-dir", str(base),
                "--", "--no-api", "--config-file", "config.json", "--enable-pci"]
    else:
        import grp
        os.chdir(data)
        os.setgroups([grp.getgrnam("kvm").gr_gid])
        os.setgid(record["gid"])
        os.setuid(record["uid"])
        args = qemu_args(record)
    os.execvp(args[0], args)


def ssh(directory, record, command, **kwargs):
    kwargs.setdefault("stdout", subprocess.DEVNULL)
    kwargs.setdefault("stderr", subprocess.DEVNULL)
    return run("ssh", "-F", "/dev/null", "-i", directory / "management",
               "-o", "IdentitiesOnly=yes", "-o", "BatchMode=yes", "-o", "ConnectTimeout=3",
               "-o", "StrictHostKeyChecking=yes", "-o", "UserKnownHostsFile="+str(directory/"known_hosts"),
               "-o", "GlobalKnownHostsFile=/dev/null", "-o", "LogLevel=ERROR",
               "fleet@" + record["network"]["ip"], command, **kwargs)


def boot(kind, directory, record):
    name = record["name"]
    run("systemctl", "start", unit(kind, name))
    deadline = time.monotonic() + 300
    while time.monotonic() < deadline:
        if state(kind, name) in ("stopped", "error"):
            raise ValueError("VM exited during boot; inspect journalctl -u " + unit(kind, name))
        try:
            # Seed the clock during the retried readiness probe. Noble on
            # arm64 Firecracker lacks the PL031 RTC driver. A busy guest may
            # accept an SSH connection before it can run sudo reliably.
            probe = "true"
            if kind == "firecracker" and platform.machine() == "aarch64":
                host_time = int(time.time())
                probe = (f'guest=$(date +%s) && if [ "$guest" -lt {host_time - 5} ] '
                         f'|| [ "$guest" -gt {host_time + 5} ]; then sudo -n date -s @{host_time}; fi')
            ssh(directory, record, probe, timeout=10)
            break
        except (subprocess.CalledProcessError, subprocess.TimeoutExpired):
            time.sleep(1)
    else:
        raise ValueError("timed out waiting for guest SSH on " + name)
    helper = Path(__file__).with_name("egress-guest.py").read_bytes()
    ssh(directory, record, "sudo -n python3 - --wait-for-cloud-init", input=helper, timeout=600,
        stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)


def shutdown(kind, directory, record):
    name = record["name"]
    if state(kind, name) in ("stopped", "error"):
        return
    # Let the guest flush its filesystem. Never substitute a forced power-off.
    try:
        ssh(directory, record, "sudo -n systemctl --no-block poweroff", timeout=15)
    except subprocess.CalledProcessError as exc:
        if exc.returncode != 255:
            raise  # SSH can disconnect while the guest is shutting down.
    for _ in range(90):
        if state(kind, name) in ("stopped", "error"):
            return
        time.sleep(1)
    raise ValueError("guest did not power off: " + name)


def service_poweroff(directory, record):
    # During host shutdown the controller may already be gone. systemd waits
    # here before sending its final signal to the VMM.
    main_pid = os.environ.get("MAINPID")
    if not main_pid or not Path("/proc", main_pid).exists():
        return
    try:
        ssh(directory, record, "sudo -n systemctl --no-block poweroff", timeout=10)
    except (subprocess.CalledProcessError, subprocess.TimeoutExpired):
        pass
    deadline = time.monotonic() + 80
    while Path("/proc", main_pid).exists() and time.monotonic() < deadline:
        time.sleep(0.5)


def apply(kind, request):
    action = request["action"]
    machine = {k: request[k] for k in ("id", "name", "resources", "network")}
    machine["pooled"] = request.get("pooled", False)
    if machine["pooled"] and machine["name"] != machine["id"].replace("_", "-"):
        raise ValueError("invalid pool name")
    directory = machine_dir(kind, machine["name"])
    if not re.fullmatch(r"vm[_-][a-f0-9]{16}", machine["id"]):
        raise ValueError("invalid One machine identity")
    tomb = directory.with_name(".delete-" + machine["id"])
    if action in ("create", "delete"):
        for stage in directory.parent.glob(".create-" + machine["id"] + "-*"):
            shutil.rmtree(stage)
    if action == "delete" and tomb.exists():
        shutil.rmtree(tomb)
    if directory.exists():
        record = read_json(directory / "record.json")
        if record["id"] != machine["id"] or record.get("pooled", False) != machine["pooled"]:
            raise ValueError("name belongs to a different machine ID")
        if machine["pooled"] and (record["network"]["ip"] != machine["network"]["ip"] or
                                  (action == "create" and record["resources"] != machine["resources"])):
            raise ValueError("pool reservation changed")
    elif action == "create":
        record = create_disk(kind, machine, request["cloud_init"])
    elif action == "delete":
        return {}
    else:
        raise ValueError("managed VM is missing")

    if action in ("create", "start"):
        boot(kind, directory, record)
    elif action == "stop":
        shutdown(kind, directory, record)
    elif action == "restart":
        if record.get("restart") != request["operation_id"]:
            shutdown(kind, directory, record)
            record["restart"] = request["operation_id"]
            save_json(directory / "record.json", record)
        boot(kind, directory, record)
    elif action == "resize":
        if state(kind, record["name"]) != "stopped":
            raise ValueError("stop the VM before resizing")
        disk = directory / "data/root.raw"
        size = machine["resources"]["disk_gib"] << 30
        if size < disk.stat().st_size:
            raise ValueError("disk shrinking is unsupported")
        os.truncate(disk, size)
        record["resources"] = machine["resources"]
        save_json(directory / "record.json", record)
    elif action == "delete":
        shutdown(kind, directory, record)
        detach(record)
        jail = BASE / "jails/firecracker" / jail_id(record["id"])
        if kind == "firecracker" and jail.exists():
            shutil.rmtree(jail)
        directory.rename(tomb)
        shutil.rmtree(tomb)
        return {}
    else:
        raise ValueError("unsupported action: " + action)
    return dict(record["network"], slot=record["slot"] + 1)


def ssh_forwarding(record, status):
    owner = "one:" + record["id"]
    with forwarding_lock():
        if tap_alias(record) not in (owner, owner + ":ssh", owner + ":empty"):
            raise ValueError("guest TAP ownership changed")
        if status == ":ssh":
            set_port(record, True)
        run("ip", "link", "set", "dev", tap_name(record), "alias", owner + status)
        if status != ":ssh":
            set_port(record, False)


def sync_keys(kind, machine, keys, activation=None):
    directory = machine_dir(kind, machine["name"])
    record = read_json(directory / "record.json")
    if record["id"] != machine["id"]:
        raise ValueError("guest identity changed")
    if activation is not None:
        if (not record.get("pooled") or not machine.get("pooled") or
                record["network"]["ip"] != machine["network"]["ip"] or record["name"] != machine["name"]):
            raise ValueError("pool identity changed")
    if any("\n" in k or "\r" in k for k in keys):
        raise ValueError("expected one SSH public key per line")
    # The guest's sshd reads this file for every fresh connection.
    cmd = """sudo -n sh -ec 'umask 077; f=$(mktemp /etc/ssh/one-keys.XXXXXX); trap "rm -f -- \\"$f\\"" EXIT; cat > "$f"; chmod 644 "$f"; mv -f "$f" /etc/ssh/one_authorized_keys'"""
    if activation is not None:
        cmd = "sudo -n sh -c " + shlex.quote(activation)
    ssh_forwarding(record, "")
    ssh(directory, record, cmd, input="".join(k+"\n" for k in keys).encode(), timeout=20)
    ssh_forwarding(record, ":ssh" if keys and machine["network"]["ssh_port"] else ":empty")
    return {}


def sync_egress(kind, machine, manifest):
    directory = machine_dir(kind, machine["name"])
    record = read_json(directory / "record.json")
    if record["id"] != machine["id"] or manifest["machine"] != record["id"]:
        raise ValueError("guest identity changed")
    helper = Path(__file__).with_name("egress-guest.py").read_bytes()
    command = "sudo -n python3 -c " + shlex.quote(helper.decode()) + " " + base64.b64encode(helper).decode()
    ssh(directory, record, command, input=json.dumps(manifest).encode(), timeout=45,
        stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
    return {}


def dispatch(req):
    if req["version"] != 1 or req["provider"] not in ("qemu", "firecracker"):
        raise ValueError("unsupported provider or protocol")
    kind, method = req["provider"], req["method"]
    if method == "capacity":
        return capacity()
    private = req.get("private", False)

    def network(net):
        if net and private:
            return dict(net, ssh_host="", ssh_port=0)
        if net and not net["ssh_port"]:
            # Explicit rollback after creating a private-only machine.
            return dict(net, ssh_host=req["public_ip"], ssh_port=FIRST_PORT + net["slot"] - 1)
        return net

    if method == "capabilities":
        return {"host_enrollment": True, "warm_pool": True}
    if method == "inventory":
        items = inventory(kind)
        for item in items:
            item["network"] = network(item["network"])
        return items
    if method == "plan_network":
        return plan_network(req["public_ip"], req.get("reserved", []), private)
    # A cancelled controller may retry before the old helper has exited.
    # Serialize retries per network slot. A refill waiting for cloud-init must
    # not block activation of another guest. Forwarding has its own lock.
    machine = req["change"] if method == "apply" else req["machine"]
    slot = machine["network"].get("slot", 0)
    if not isinstance(slot, int) or not 0 <= slot <= SLOTS:
        raise ValueError("invalid network slot")
    with (BASE / kind / ("mutation-%d.lock" % slot)).open("a") as lock:
        fcntl.flock(lock, fcntl.LOCK_EX)
        if method == "apply":
            return network(apply(kind, req["change"]))
        if method in ("host_key", "host_certificate", "warm_ssh"):
            machine = req["machine"]
            directory = machine_dir(kind, machine["name"])
            record = read_json(directory / "record.json")
            if record["id"] != machine["id"] or record["network"]["ip"] != machine["network"]["ip"]:
                raise ValueError("guest identity changed")
            if method in ("host_key", "warm_ssh"):
                address, key = (directory / "known_hosts").read_text().split(" ", 1)
                if address != record["network"]["ip"]:
                    raise ValueError("invalid provisioned host key")
                if method == "warm_ssh":
                    if (not private or not record.get("pooled") or not machine.get("pooled")
                            or record["name"] != machine["name"] or record["resources"] != machine["resources"]):
                        raise ValueError("invalid private pool guest")
                    # No published port. The controller authenticates directly
                    # with the existing per-disk management identity.
                    ssh_forwarding(record, ":empty")
                    return {"host_key": key, "identity": str(directory / "management")}
                return key
            ssh(directory, record, "sudo -n sh -c " + shlex.quote(req["script"]),
                input=req["certificate"].encode(), timeout=20)
            return {}
        if method == "sync_egress":
            return sync_egress(kind, req["machine"], req["egress"])
        if method == "activate_warm":
            return sync_keys(kind, req["machine"], req["keys"], req["script"])
        if method == "sync_keys":
            return sync_keys(kind, req["machine"], req["keys"])
    raise ValueError("unknown method")


def main(args):
    os.umask(0o077)
    if not args:
        print(json.dumps({"version": 1, "result": dispatch(json.load(sys.stdin))}))
        return
    cmd, kind, *names = args
    if kind not in ("firecracker", "qemu"):
        raise ValueError("unknown runtime")
    if cmd == "prepare":
        prepare(kind)
    elif cmd == "firewall":
        firewall(kind)
    elif cmd == "restore":
        restore_forwarding(kind)
    elif cmd in ("run", "detach", "poweroff"):
        directory = machine_dir(kind, names[0])
        record = read_json(directory / "record.json")
        if cmd == "run":
            launch(kind, record, directory)
        elif cmd == "poweroff":
            service_poweroff(directory, record)
        else:
            detach(record)
    else:
        raise ValueError("unknown command")


if __name__ == "__main__":
    try:
        main(sys.argv[1:])
    except (OSError, ValueError, KeyError, subprocess.SubprocessError) as exc:
        print(exc, file=sys.stderr)
        sys.exit(1)
