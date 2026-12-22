#!/usr/bin/python3
"""Lima owns cloud-init. Apply One's first-boot files from its system provisioner."""
# Instance {{.Param.oneID}}, slot {{.Param.oneSlot}}, pool {{.Param.onePool}}
import base64
import hashlib
import hmac
import os
import pathlib
import subprocess

import yaml

def run(*args):
    subprocess.run(args, check=True)

# Each VZ guest has a separate NAT network with the same DHCP address.
# Give services a stable, guest-local address for One's reverse proxy.
run("ip", "addr", "replace", "{{.Param.oneIP}}/32", "dev", "lo")
marker = pathlib.Path("/etc/one-host-proof")
if marker.exists():
    raise SystemExit(0)

config = yaml.safe_load(base64.b64decode("{{.Param.oneConfig}}"))
# The pinned image already includes cloud-init, Python and OpenSSH.
missing = [name for name in config["packages"] if subprocess.run(
    ["dpkg", "--status", name], stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL
).returncode]
if missing:
    os.environ["DEBIAN_FRONTEND"] = "noninteractive"
    run("apt-get", "-o", "Acquire::Retries=3", "-o", "Acquire::Languages=none", "update")
    run("apt-get", "-y", "--no-install-recommends", "install", *missing)

run("hostnamectl", "set-hostname", "{{.Param.oneName}}")
if subprocess.run(["id", "-u", "fleet"]).returncode:
    run("useradd", "--create-home", "--shell", "/bin/bash", "--groups", "sudo", "fleet")
sudoers = pathlib.Path("/etc/sudoers.d/one-fleet")
sudoers.write_text("fleet ALL=(ALL) NOPASSWD:ALL\n")
sudoers.chmod(0o440)
for item in config["write_files"]:
    path = pathlib.Path(item["path"])
    path.parent.mkdir(parents=True, exist_ok=True)
    content = item["content"].encode()
    path.write_bytes(base64.b64decode(content) if item.get("encoding") == "b64" else content)
    path.chmod(int(item["permissions"], 8))
for command in config["runcmd"]:
    run("sh", "-c", command)

# Bind the SSH handshake to a per-instance secret delivered via the seed disk.
key = pathlib.Path("/etc/ssh/ssh_host_ed25519_key.pub").read_bytes().split()
proof = hmac.new(b"{{.Param.oneSecret}}", b" ".join(key[:2]), hashlib.sha256).hexdigest()
marker.write_text(proof + "\n")
