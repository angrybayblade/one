# Apply an owner-approved, public egress manifest inside this guest.
import fcntl
import base64
import json
import os
from pathlib import Path
import re
import subprocess
import sys
import tempfile

state = Path("/etc/one/egress")
anchors = Path("/usr/local/share/ca-certificates/one-egress")
hosts = Path("/etc/hosts")
marker = "# one-managed-egress"
service = "one-egress.service"
systemd = Path("/etc/systemd/system")
legacy_link = systemd / "multi-user.target.wants" / service
unit = """[Unit]
Description=Restore One credential egress mappings
After=cloud-final.service
[Service]
Type=oneshot
ExecStart=/usr/bin/python3 /usr/local/lib/one/egress.py
[Install]
WantedBy=cloud-init.target
"""


def replace(path, data, mode):
    fd, tmp = tempfile.mkstemp(dir=path.parent)
    try:
        with os.fdopen(fd, "w") as stream:
            stream.write(data)
            os.fchmod(stream.fileno(), mode)
        os.replace(tmp, path)
    finally:
        Path(tmp).unlink(missing_ok=True)


def apply(manifest):
    entries = {entry["host"]: entry for entry in manifest["entries"]}
    # Preserve guest-owned mappings. A conflicting name needs an explicit decision.
    lines = [line for line in hosts.read_text().splitlines() if not line.endswith(marker)]
    for line in lines:
        if entries.keys() & set(line.partition("#")[0].split()[1:]):
            sys.exit("an approved hostname already has a guest-owned /etc/hosts entry")
    anchors.mkdir(parents=True, exist_ok=True)
    for host, entry in entries.items():
        replace(anchors / (host + ".crt"), entry["ca"], 0o644)
        replace(state / (host + ".token"), entry["placeholder"] + "\n", 0o644)
        lines.append("192.0.2.1 " + host + " " + marker)
    for directory, suffix in [(anchors, ".crt"), (state, ".token")]:
        for item in directory.glob("*" + suffix):
            if item.stem not in entries:
                item.unlink()
    # A failed run is retryable with the same manifest.
    subprocess.run(["update-ca-certificates", "--fresh"], check=True, stdout=subprocess.DEVNULL)
    replace(hosts, "\n".join(lines) + "\n", 0o644)
    apply_ssh_environment(entries.values())


def apply_ssh_environment(entries):
    # sshd sets these for the fleet user in both login shells and remote commands.
    # Values come from the same public manifest as the per-host token files.
    variables = {}
    for entry in entries:
        name = entry.get("guest_env")
        if not name:
            continue
        if not re.fullmatch(r"[A-Za-z_][A-Za-z0-9_]{0,127}", name) or name in variables:
            sys.exit("invalid or duplicate guest environment variable")
        value = entry["placeholder"]
        if not re.fullmatch(r"one_[0-9a-f]{64}", value):
            sys.exit("invalid guest placeholder")
        variables[name] = value

    path = Path("/etc/ssh/sshd_config.d/40-one-egress-env.conf")
    previous = path.read_text() if path.exists() else None
    if not variables and previous is None:
        return
    config = "# Managed by One. Contains guest placeholders.\n"
    if variables:
        assignments = " ".join(f"{k}={variables[k]}" for k in sorted(variables))
        config += f"Match User fleet\n    SetEnv {assignments}\nMatch all\n"
    replace(path, config, 0o644)
    try:
        subprocess.run(["/usr/sbin/sshd", "-t"], check=True)
        subprocess.run(["systemctl", "reload", "ssh"], check=True)
    except subprocess.CalledProcessError:
        if previous is None:
            path.unlink(missing_ok=True)
        else:
            replace(path, previous, 0o644)
        raise


def install_unit():
    # cloud-final itself starts after multi-user.target on Ubuntu. Install under
    # cloud-init.target so the restore can run after cloud-final on every boot.
    replace(systemd / service, unit, 0o644)
    if legacy_link.is_symlink():
        # Remove the previous enablement, including its implicit Before=multi-user.target.
        subprocess.run(["systemctl", "reenable", service], check=True)
        # systemd may have dropped the final job to break the cycle on this boot.
        subprocess.run(["systemctl", "start", "--no-block", "cloud-final.service", service], check=True)
    else:
        subprocess.run(["systemctl", "enable", service], check=True)


if sys.argv[1:] == ["--wait-for-cloud-init"]:
    # A stopped guest can boot old unit files before its controller has a
    # chance to synchronize credentials. Repair those files before waiting.
    if legacy_link.is_symlink():
        with (state / "lock").open("a") as lock:
            fcntl.flock(lock, fcntl.LOCK_EX)
            if legacy_link.is_symlink():
                install_unit()
    os.execlp("cloud-init", "cloud-init", "status", "--wait")

state.mkdir(mode=0o755, parents=True, exist_ok=True)
with (state / "lock").open("a") as lock:
    fcntl.flock(lock, fcntl.LOCK_EX)
    manifest_file = state / "manifest.json"
    old = json.loads(manifest_file.read_text()) if manifest_file.exists() else None
    if len(sys.argv) == 1:
        if old:
            apply(old)
    else:
        manifest = json.load(sys.stdin)
        if old and (old["machine"] != manifest["machine"] or old["revision"] > manifest["revision"]):
            sys.exit("stale egress manifest or changed machine identity")
        # The controller sends the bundled helper once with the public manifest.
        # Keep a copy to restore /etc/hosts after cloud-init on later boots.
        helper = Path("/usr/local/lib/one/egress.py")
        helper.parent.mkdir(mode=0o755, parents=True, exist_ok=True)
        replace(helper, base64.b64decode(sys.argv[1]).decode(), 0o644)
        install_unit()
        replace(manifest_file, json.dumps(manifest), 0o600)
        apply(manifest)
