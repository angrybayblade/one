#!/usr/bin/env python3
"""Replace only Linux host/guest operations in the shipped executable driver."""
import importlib.util
import json
import os
from pathlib import Path
import sys

spec = importlib.util.spec_from_file_location("linuxvm", os.environ["ONE_TEST_DRIVER"])
vm = importlib.util.module_from_spec(spec)
spec.loader.exec_module(vm)
request = json.load(sys.stdin)
vm.BASE = Path(request["data_dir"])
kind = request["provider"]
(vm.BASE/kind/"machines").mkdir(parents=True, exist_ok=True)
vm.capacity = lambda: {"total": {"cpu": 8, "memory_mib": 32768, "disk_gib": 500}, "free_disk_gib": 450}
vm.state = lambda kind, name: (vm.machine_dir(kind, name)/"observed").read_text()
vm.detach = lambda record: None
def forwarding(record, status):
    (vm.BASE / "forwarding").write_text("one:" + record["id"] + status)
vm.ssh_forwarding = forwarding
vm.tap_alias = lambda record: (vm.BASE / "forwarding").read_text() if (vm.BASE / "forwarding").exists() else ""


def create(kind, machine, cloud_init):
    assert cloud_init.startswith("#cloud-config")
    folder = vm.machine_dir(kind, machine["name"])
    data = folder / "data"
    data.mkdir(parents=True)  # replay must never create another disk
    (data/"root.raw").touch()
    if (vm.BASE/"host.pub").exists():
        (folder/"known_hosts").write_text(machine["network"]["ip"]+" "+(vm.BASE/"host.pub").read_text())
    (folder/"observed").write_text("stopped")
    machine["slot"] = machine["network"].get("slot", 1) - 1
    vm.save_json(folder/"record.json", machine)
    return machine


def boot(kind, folder, record):
    if vm.state(kind, record["name"]) != "running":
        with (vm.BASE/"boots").open("a") as f:
            f.write("boot\n")
        (folder/"observed").write_text("running")


def shutdown(kind, folder, record):
    (folder/"observed").write_text("stopped")


def ssh(folder, record, command, **kwargs):
    if "one-host-cert.pub" in command:
        (vm.BASE/"host-cert.pub").write_bytes(kwargs["input"])
        return
    assert (vm.BASE/"forwarding").read_text() == "one:" + record["id"]
    assert "one_authorized_keys" in command
    (vm.BASE/"last-keys").write_bytes(kwargs["input"])


vm.create_disk, vm.boot, vm.shutdown, vm.ssh = create, boot, shutdown, ssh
print(json.dumps({"version": 1, "result": vm.dispatch(request)}))
