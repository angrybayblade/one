# Deploy One on a Linux host

For Apple silicon servers, follow the [macOS installation guide](MACOS.md).

One installs the controller and one VM runtime on a server you already operate. All machines in that fleet share the server’s public IPv4. Compute hosting and DNS hosting can come from different providers.

## Deployment configuration

Use `one up NAME --config fleet.json` to install a host and create or resume a VM. The same command works for Linux and [Apple silicon](MACOS.md). Use the host settings only for installation and upgrades. Once you have a profile, run `one up NAME` to create another VM.

```json
{
  "host": "root@203.0.113.10",
  "domain": "vm.example.com",
  "provider": "incus",
  "dns_provider": "cloudflare"
}
```

The file accepts `host`, `domain`, `provider`, `public_ip`, `dns_provider`, `https_port`, `ssh_mode`, `management_ssh`, `allow_public_management_ssh` and `bundle`. The bundled VM providers also accept [`warm_pool`](#faster-vm-creation) in the deployment file. Equivalent flags override the file. Use `--dns` for `dns_provider`. Supply `public_ip` when your SSH alias differs from the address clients use. It can be a private IPv4 on an internal network. HTTPS defaults to port 443. The `vz` provider also accepts 1024–65535 and uses existing DNS records with the dashboard at the domain apex. Linux hosts use `one.<domain>`. Supply VM size, key selection and consent on the command line. Keep credentials out of this file.

For [native management SSH](SSH.md#enable-the-listener), add `"management_ssh": "auto"` to use port 22 on the dashboard IPv4. Public addresses also require `"allow_public_management_ssh": true`. Use an SSH alias for `host` if you administer the server on a separate port or address. The installer checks for conflicts and leaves the administrator's SSH configuration unchanged.

## Faster VM creation

Firecracker, QEMU, Incus and Apple Virtualization support an optional pool of prebooted guests. The pool is disabled by default for server deployments. To keep one guest ready for a default-sized request, add `"warm_pool": {"size": 1}` to `fleet.json` and deploy with the same `one up NAME --config fleet.json` command. For a different size, specify all three resource values.

```json
{
  "size": 1,
  "resources": { "cpu": 2, "memory_mib": 2048, "disk_gib": 20 }
}
```

The object above is the value of `warm_pool`. With `resources` omitted, each spare reserves 1 vCPU, 1024 MiB of memory and 10 GiB of disk. The pool consumes host capacity while idle. One starts spares in the background, including after an upgrade. A request uses a spare only when its resources match exactly and the guest is ready. Other requests follow the regular boot path, subject to available capacity.

Run `one host status --json` and check `capacity.warm_pool.ready` before a demo. `total` includes guests still being prepared. `last_error` reports refill failures. A successful `one create NAME --json` includes `"warm": true` when it claimed a spare. The operation timestamps exclude the time spent preparing the spare and the client’s network requests.

Each spare has a fresh disk and host key. It stays out of `one list` and has no fleet keys until assignment. One installs the requested hostname, welcome page, current authorized keys and, for SSH over HTTPS, a host certificate before reporting success. Assigned disks never return to the pool. Removing `warm_pool` or setting `size` to zero on the next deployment removes only unassigned guests. The first reservation pins the fleet to controllers supporting the `pool-v1` deployment protocol. This persists when refill is disabled. Rebuild the workstation and server bundles together with `make release`. Roll back only to a release that prints `pool-v1` for `one version --deployment-protocol`. Older controllers cannot safely interpret the mapping between a VM and its disk.

The controller reserves names matching `vm-` followed by 16 lowercase hexadecimal digits. It checks unclaimed Linux guests against provider inventory and retries failed preparations independently. After three failed attempts it retires the unclaimed guest. Its reservation stays charged until the provider confirms deletion. A failed activation of an assigned guest keeps its disk. Fix the reported problem and run `one start NAME` to retry.

If an earlier downgrade listed internal names, restart with a compatible build. Reconciliation archives a duplicate only when the runtime name and ID match a pooled disk and the database confirms a separate assignment or spare. Verify `one list` and `one host status --json` before resuming creates. Avoid deleting internal names to repair inventory.

On Linux, deploy the controller and bundled driver together. One keeps a stable internal name for the systemd unit or Incus instance so an assignment needs no runtime rename or restart. Use the requested name with `one ssh`, `one show` and the dashboard. The pool shares the same network and capacity limits as ordinary VMs.

## Host compatibility

| Environment | How it fits |
| --- | --- |
| Dedicated bare metal | The intended deployment. Use a supported Linux distribution with hardware virtualization enabled and the public address assigned to the host. |
| VM in a VPC or VPS | Can meet the same requirements if the instance exposes nested KVM and supports the guest networking required by the runtime. The installer checks that the chosen public IPv4 appears on a host interface. A public address translated to a private interface upstream fails that check, even with `--public-ip`. |
| Cloud-native instances | The bundled runtimes create guests on the enrolled host. Provisioning an instance per machine through a cloud API would require a new provider and a deployment path for that network. |
| Local development | The demo runs without a hypervisor or public domain. The Lima setup on a compatible Mac runs real Firecracker guests with loopback HTTP. See [local development](DEVELOPMENT.md). |

To check a candidate host, run `uname -m`, `cat /etc/os-release`, `ls -l /dev/kvm`, and `ip -o -4 addr show scope global` over SSH. The release includes Linux amd64 and arm64 binaries. Firecracker and QEMU also require `/dev/net/tun`. Check the provider firewall before starting. Allow your host SSH port and TCP 80 and 443 for the gateway. New built-in installations use [hostname SSH](SSH.md) over 443. Restrict TCP 2201–2299 to trusted clients on direct and migration installations only.

## Verify your SSH login

Your workstation is the computer running the One CLI. The Linux host is the server that will run your VMs. Get its login and public IPv4 from your hosting provider. Replace `root@203.0.113.10` in the examples with that login. First connect interactively with SSH. Check the presented host-key fingerprint against the one from the provider’s console before accepting it. Then check that the installer can connect without a password prompt.

```sh
ssh -o BatchMode=yes -o StrictHostKeyChecking=yes root@203.0.113.10 'if [ "$(id -u)" = 0 ]; then id -u; else sudo -n id -u; fi'
```

The command should print `0`. SSH aliases and custom SSH ports can be configured in your workstation SSH config. If the alias cannot be resolved to one IPv4 locally, pass the host’s assigned address with `--public-ip`. On the host, TCP ports 80 and 443 must be free before a first install. Check with `ss -ltn '( sport = :80 or sport = :443 )'`.

## Build the workstation CLI

Install Git, Make, Go 1.26 or later, and Node.js 24 or later with npm on your Mac or Linux workstation. The release script also uses `tar` and `shasum`. On Debian and Ubuntu, the latter comes from `libdigest-sha-perl`. From the directory where you keep your projects, run the following. For an existing checkout, start at `make release` in its root directory.

```sh
git clone https://github.com/angrybayblade/one.git
cd one
make release
export PATH="$HOME/.local/bin:$PATH"
one version
```

You should see the CLI version. The `dist/` directory contains Linux amd64, Linux arm64 and macOS arm64 release bundles. Keep this terminal in the checkout for the remaining steps.

## Authorize DNS changes in Cloudflare

Cloudflare is One’s default DNS provider. Run `one providers dns` on your workstation to list the DNS adapters in your build and the credential variable each expects. On first install, `--dns NAME` selects the DNS adapter independently of the VM runtime. [DNS provider guide](DNS_PROVIDERS.md)

1. **Choose a suffix.** If you own `example.com`, you can dedicate `vm.example.com` to the fleet. One creates a dashboard at `one.vm.example.com` and an app named `sandbox` at `sandbox.vm.example.com`.
2. **Check the zone.** A zone is the domain whose DNS records Cloudflare manages. Open `example.com` in Cloudflare and check for **Active**. If it is new, add the registered domain, review existing web and mail records, and follow Cloudflare’s nameserver and DNSSEC instructions at your registrar. [Cloudflare domain setup](https://developers.cloudflare.com/dns/zone-setups/full-setup/setup/)
3. **Create a token.** Open **API Tokens** in your Cloudflare user settings and create a custom token. Give it **Zone → Zone → Read** to find the active zone and **Zone → DNS → Edit** to manage records. Limit zone resources to the specific parent zone. Copy the value to your password manager when it is displayed. [Create a Cloudflare API token](https://developers.cloudflare.com/fundamentals/api/get-started/create-token/)
4. **Load the token on your workstation.** In Bash or zsh, run the single line below, paste the token at the hidden prompt and press Enter. The installer reads `CLOUDFLARE_API_TOKEN`. A Global API Key or a variable named `CLOUDFLARE_API_KEY` will not work.

```sh
printf 'Paste Cloudflare token, then press Enter: '; IFS= read -rs CLOUDFLARE_API_TOKEN && export CLOUDFLARE_API_TOKEN; printf '\n'
```

Confirm the export without displaying the value. Run the install from this same terminal.

```sh
sh -c 'if [ -n "$CLOUDFLARE_API_TOKEN" ]; then echo "Token is set"; else echo "Token is missing"; fi'
```

## Install and create the first machine

Replace the example host login and domain suffix in this command. `sandbox` is the name of your first VM. Run it from the repository root on your workstation.

```sh
one up sandbox --host root@203.0.113.10 --domain vm.example.com
```

One installs Incus by default. Incus is the software that boots KVM virtual machines and manages their disks and network bridge on your server. For Firecracker microVMs or direct QEMU/KVM guests, add `--provider firecracker` or `--provider qemu` on the first install and check for both `/dev/kvm` and `/dev/net/tun` on the host. One records the provider for the fleet. [Runtime details](VM_PROVIDERS.md)

The command detects the server architecture, uploads the matching local release bundle over SSH, verifies its checksums, installs the selected runtime and Caddy, configures the guest network and firewall isolation, creates DNS records, starts persistent services, waits for trusted dashboard HTTPS, creates the VM, waits for guest cloud-init, and verifies its HTTPS endpoint. The first image download can take several minutes. The CLI asks permission once to register an existing public key or generate a dedicated key for this computer.

Open the private **Owner claim URL** printed by the installer within 24 hours. Include the full fragment after `#`. Create and confirm the owner password, then choose either an authenticator app or a passkey. For an authenticator, scan the QR code and enter the six-digit code. For a passkey, confirm the browser’s device prompt. Save the eight recovery codes offline before continuing to Machines.

- Open the dashboard at `https://one.vm.example.com`.
- Open the first VM’s app at `https://sandbox.vm.example.com`.
- Connect with `one ssh sandbox` using the approved device key and stable guest SSH endpoint.

No per-VM DNS, certificate, bridge, NAT, or public-IP allocation is necessary. One creates the dashboard and wildcard records under the chosen suffix.

One configures its own nftables isolation and adds rules when UFW is active. Provider firewalls and unrelated custom firewall chains must permit this traffic; One reports HTTPS readiness failures rather than claiming success. Bare-metal ordering, OS installation, domain registration, and nameserver delegation are prerequisites.

The workstation profile is saved under the OS user-config directory at `one/profile.json`, mode 0600. `ONE_PROFILE` selects another profile; Set `ONE_ENDPOINT` and `ONE_TOKEN` together to override the saved credentials for subsequent commands. Login uses the browser unless you explicitly pass `--token-env NAME`. The server stores the Cloudflare token separately in `/etc/one/cloudflare.token`, mode 0600, and reconciles its DNS records every five minutes.

Use the saved profile for subsequent machines.

```sh
one up worker --cpu 2 --memory 4GiB --disk 30GiB
one ssh worker
```

One has a single owner account. Sign in with the owner password and one enrolled factor. A single-use recovery code can substitute for the second factor. Add a backup passkey or configure an authenticator in **Settings → Account security → Set up a factor**. To enroll a second workstation, run the following command on it.

```sh
one login --endpoint https://one.vm.example.com
```

The CLI opens the dashboard’s device approval page. Enter the code from the terminal where you started login. Review the source IP and request age, and compare the SSH fingerprint with your terminal before approving. The device name is chosen by the requester. Approval grants control of the fleet. Approving a key also grants SSH with sudo on your machines. When upgrading, install the matching CLI before enrolling another workstation. No API token needs to be created or pasted. If needed, One generates a dedicated local key; the private key stays on your computer. Use `--no-browser` to print the approval link on a headless workstation, `--key PATH.pub` to choose a key, or `--skip-ssh-key` to defer SSH access. Requests expire after ten minutes and can be exchanged only once.

For API-only automation, use `one login --endpoint https://one.vm.example.com --token-env ONE_TOKEN --skip-ssh-key`. An automation token alone cannot open an SSH tunnel. To approve a new device, run `one login` with the dashboard endpoint. Enter the new terminal code on the dashboard to review that request.

Approved account keys apply to all existing and future machines. Add or revoke them in Settings; running machines synchronize automatically, stopped machines update on next start through One. Access status and sync failures appear in Settings. Revocation closes affected tunnels. Direct sessions may stay open while guest allowlists update. Machine creation in the dashboard only asks for name and resources. Connect with `one ssh NAME`.

Tunnel connections require a host certificate signed by the fleet authority pinned at enrollment. See [trust and rotation](SSH.md#trust-and-rotation) if that check fails. In direct mode, OpenSSH may ask you to trust the guest’s host key on first connection. Verify the displayed fingerprint through a trusted guest console when available. OpenSSH records the accepted key in your workstation’s known-hosts file.

**App hostnames and HTTPS.** Opening a private app requires a browser tab and an owner sign-in. Applications that make requests or open WebSockets must do so from their own origin. A route visibility or port change closes active gateway connections to that app. Signing out closes all active private-app connections. A publicly trusted certificate for an app can publish its hostname in Certificate Transparency logs even when its content requires sign-in. Choose VM names accordingly.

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

For software releases, use [incremental updates and rollback](UPDATES.md). Re-run the original `one up ... --host ... --domain ...` command to retry installation or apply host configuration changes. Existing disk data and matching DNS records are reused. An existing installation with a different domain/IP, unrelated Caddy configuration, or conflicting DNS record is rejected. Installation does not overwrite unrelated DNS records or flush host firewall rules.

One stores desired state and operation history in `/var/lib/one/one.db`. Running operations are retried after controller restart, and previously running VMs are started after host reboot. Missing instances are marked missing rather than recreated with empty disks. Existing `user.metalfleet.managed=true` Incus VMs are imported with their SSH endpoints preserved and app visibility private. Do not manage the same host concurrently with the legacy local dashboard or external Incus mutations.

Back up the outbound credential encryption key separately from the fleet database. The production default is `/etc/one/egress.key`. Restore the matching key before starting a restored controller. [Credential storage and recovery](EGRESS.md#credential-storage-and-recovery)

### Apply security updates

For security updates that change the firewall, Caddy or service definitions, build matching workstation and host bundles with `make release` and repeat the original `one up --host` installation with the same domain, host and VM name. Review the displayed workstation key before approving it. Reinstallation updates the controller, host firewall, systemd unit and Caddy configuration. The installer restarts Caddy. For subsequent manual Caddyfile changes, validate the file with `sudo caddy validate --config /etc/caddy/Caddyfile`, then use `sudo systemctl restart caddy`. The admin HTTP endpoint is disabled.

In **Settings → Account security**, enter your current password to change it or choose **Sign out everywhere**. Either action revokes all browser and private-app sessions, API tokens, and pending device approvals. You can then sign in again and reapprove the CLI. Management SSH sessions close and their keys require approval again. Guest SSH keys remain authorized until removed in Settings. Removing a key closes its active tunnels and schedules guest allowlist updates. Existing direct connections can remain open.

Earlier versions did not record which device created independent tokens or enrolled additional keys. If a device was lost or revoked on an earlier release, review the SSH key list and remove unfamiliar entries, then use **Sign out everywhere** and reissue trusted automation tokens.

### Pin the Incus guest image

For a new Incus fleet, optionally export `ONE_INCUS_IMAGE_FINGERPRINT` on the workstation before installation. Supply the full 64-character lowercase SHA-256 fingerprint of a Debian trixie **cloud VM** image for your host architecture that you have independently approved. The installer asks the image remote for that fingerprint and stores it on the managed profile. Without this setting, the first VM creation resolves the upstream Debian alias once and pins its fingerprint for future VMs. To inspect the pin on the host, run `sudo incus profile get metal-fleet user.one.image`. Existing VMs keep their disks. Pinned base images require deliberate maintenance to receive new image builds.

### Recover owner access

If the first claim expires, or you upgrade a dashboard that previously used only a password, SSH into the host and run the following command. Open the new claim URL. On upgrade, enter the existing owner password before enrolling a factor.

```sh
sudo /opt/one/current/one claim --config /etc/one/config.json
```

Reissuing a claim invalidates earlier claim links. Once you have enrolled a factor, use **Settings → Account security** to add a passkey, replace an authenticator, remove a lost device’s passkey or regenerate all eight recovery codes. Each change requires the current password and an existing factor. Add a backup before removing your only method. Removing a factor leaves existing sessions open. If you suspect unauthorized access, also change your password and review SSH keys.

If you lose your device, use your password and a recovery code to sign in. You need a second unused code or another enrolled method to make a change. Regenerating codes immediately invalidates the previous set.

If you forget the password or run out of ways to verify your identity, SSH into the **controller host** as an administrator and run

```sh
sudo /opt/one/current/one reset-owner --config /etc/one/config.json
```

1. Open the full private URL in a trusted browser within 15 minutes. Anyone with this URL can take over the account. Running the command again invalidates the previous link. Issuing the link leaves the current account active.
2. Choose a new password and verify a new authenticator or passkey. This replaces all previous factors and codes, signs out browsers and private apps, and revokes CLI tokens, API tokens, SSH management access and pending device approvals.
3. Save the new codes and sign in again. Reapprove your CLI with `one login` and replace any automation tokens. Review authorized SSH keys separately. The reset preserves SSH keys and running machines.

Back up the fleet database and the fleet encryption key together for disaster recovery. The encrypted authenticator seed requires that key.

Before depending on a deployment, verify a guest boot, its public hostname, TLS, and recovery after a host reboot. [Real-host acceptance](ACCEPTANCE.md)
