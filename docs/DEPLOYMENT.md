# Deploy One on a Linux host

One installs the controller and one VM runtime on a server you already operate. All machines in that fleet share the server’s public IPv4. Compute hosting and DNS hosting can come from different providers.

## Host compatibility

| Environment | How it fits |
| --- | --- |
| Dedicated bare metal | The intended deployment. Use a supported Linux distribution with hardware virtualization enabled and the public address assigned to the host. |
| VM in a VPC or VPS | Can meet the same requirements if the instance exposes nested KVM and supports the guest networking required by the runtime. The installer checks that the chosen public IPv4 appears on a host interface. A public address translated to a private interface upstream fails that check, even with `--public-ip`. |
| Cloud-native instances | The bundled runtimes create guests on the enrolled host. Provisioning an instance per machine through a cloud API would require a new provider and a deployment path for that network. |
| Local development | The demo runs without a hypervisor or public domain. The Lima setup on a compatible Mac runs real Firecracker guests with loopback HTTP. See [local development](DEVELOPMENT.md). |

To check a candidate host, run `uname -m`, `cat /etc/os-release`, `ls -l /dev/kvm`, and `ip -o -4 addr show scope global` over SSH. The release includes Linux amd64 and arm64 binaries. Firecracker and QEMU also require `/dev/net/tun`. Check the provider firewall before starting. Allow your host SSH port, TCP 80 and 443 for the gateway, and TCP 2201–2299 for guest SSH from the clients that need it.

## Install and create the first machine

Prepare an existing Debian 13 or Ubuntu 24.04 LTS server with KVM, systemd, APT access, one assigned public IPv4, and root SSH or passwordless sudo. Ubuntu needs its `universe` repository. Use an SSH destination whose host key you have already verified. SSH aliases are supported with an explicit `--public-ip` when their address cannot be resolved locally.

Your domain must already be delegated to Cloudflare with an **active zone**. Supply a Cloudflare API token with **Zone Read** and **DNS Edit**, scoped to that zone, through `CLOUDFLARE_API_TOKEN`. One creates DNS-only A records that point clients directly to your host.

From the repository root on your workstation, build both Linux release bundles and the native CLI.

```sh
make release
```

Add `~/.local/bin` to your PATH if needed. With the token exported in your workstation environment, run the following command from the repository root. Replace the SSH destination and DNS suffix with your own.

```sh
one up dev \
  --host root@YOUR_SERVER_IP \
  --domain vm.example.com
```

The command detects the server architecture, uploads the matching local release bundle over SSH, verifies its checksums, installs the selected runtime and Caddy, configures the guest network and firewall isolation, creates DNS records, starts persistent services, waits for trusted dashboard HTTPS, creates the VM, waits for guest cloud-init, and verifies its HTTPS endpoint. The first image download can take several minutes. The CLI asks permission once to register an existing public key or generate a dedicated key for this computer.

The installer prints a setup credential that is valid for 24 hours. Use it to set the owner password, then use these endpoints.

- Open the dashboard at `https://one.vm.example.com`.
- Open the first VM’s app at `https://dev.vm.example.com`.
- Connect with `one ssh dev` using the approved device key and stable guest SSH endpoint.

No per-VM DNS, certificate, bridge, NAT, or public-IP allocation is necessary. One creates the dashboard and wildcard records under the chosen suffix.

One configures its own nftables isolation and adds rules when UFW is active. Provider firewalls and unrelated custom firewall chains must permit this traffic; One reports HTTPS readiness failures rather than claiming success. Bare-metal ordering, OS installation, domain registration, and nameserver delegation are prerequisites.

The workstation profile is saved under the OS user-config directory at `one/profile.json`, mode 0600. `ONE_PROFILE` selects another profile; `ONE_ENDPOINT` and `ONE_TOKEN` override saved endpoint/token values. The server stores the Cloudflare token separately in `/etc/one/cloudflare.token`, mode 0600, and reconciles its DNS records every five minutes.

Use the saved profile for subsequent machines.

```sh
one up sandbox --cpu 2 --memory 4GiB --disk 30GiB
one ssh sandbox
```

One has a single owner account. Sign in to the dashboard with the owner password; no external identity provider is required. To enroll a second workstation, run the following command on it.

```sh
one login --endpoint https://one.vm.example.com
```

The CLI opens the owner approval page. Confirm that its code and SSH-key fingerprint match your terminal, then approve. No API token needs to be created or pasted. If needed, One generates a dedicated local key; the private key stays on your computer. Use `--no-browser` to print the approval link on a headless workstation, `--key PATH.pub` to choose a key, or `--skip-ssh-key` to defer SSH access. Requests expire after ten minutes and can be exchanged only once.

For explicit automation, `--token-env ONE_TOKEN` continues to support an existing API token; `--yes` approves key registration in that automation path. An already-set `ONE_TOKEN` also selects this compatibility path. It never bypasses owner approval for token-free browser login.

Approved account keys apply to all existing and future machines. Add or revoke them in Settings; running machines synchronize automatically, stopped machines update on next start through One. Access status and sync failures appear in Settings. Revocation is asynchronous and does not close existing SSH sessions. Machine creation in the dashboard only asks for name and resources. Connect with `one ssh NAME`.

## Capacity and machine operations

New machines default to 1 vCPU, 1 GiB of memory, and a 10 GiB disk. One reserves 1 vCPU, 2 GiB of memory, and 10 GiB of disk for the host. To adjust those reserves, edit `/etc/one/config.json` and restart the One service. Machine admission accounts for the reserves and available physical disk.

Repeating `one up NAME` reuses a machine with matching resources and starts it if stopped. Stop a machine before resizing. Disk growth takes effect in the filesystem on the next boot. Lifecycle commands wait for completion by default. Pass `--wait=false` to return after queuing and `--json` for scripts. Deleting a machine permanently removes its disk.

## Operations and recovery

```sh
sudo systemctl status one one-firewall caddy
sudo journalctl -u one -u caddy -f
sudo cat /etc/one/config.json
```

For the default Incus runtime, also check `systemctl status incus`. Firecracker and QEMU have per-guest units such as `one-firecracker@dev` and `one-qemu@dev`.

Re-run the original `one up ... --host ... --domain ...` command to retry installation or install a rebuilt release. Existing disk data and matching DNS records are reused. An existing installation with a different domain/IP, unrelated Caddy configuration, or conflicting DNS record is rejected. Installation does not overwrite unrelated DNS records or flush host firewall rules.

One stores desired state and operation history in `/var/lib/one/one.db`. Running operations are retried after controller restart, and previously running VMs are started after host reboot. Missing instances are marked missing rather than recreated with empty disks. Existing `user.metalfleet.managed=true` Incus VMs are imported with their SSH endpoints preserved and app visibility private. Do not manage the same host concurrently with the legacy local dashboard or external Incus mutations.

Back up the outbound credential encryption key separately from the fleet database. The production default is `/etc/one/egress.key`. Restore the matching key before starting a restored controller. [Credential storage and recovery](EGRESS.md#credential-storage-and-recovery)

If administrator setup expires before completion, run the following over your existing server SSH access to issue a new setup credential.

```sh
sudo /opt/one/current/one bootstrap --config /etc/one/config.json
```

This also issues a new CLI token; old CLI tokens remain valid until revoked through Settings. Once the administrator password is configured, bootstrap does not reset it.

Before depending on a deployment, verify a guest boot, its public hostname, TLS, and recovery after a host reboot. [Real-host acceptance](ACCEPTANCE.md)
