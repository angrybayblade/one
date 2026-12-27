# Deploy One on an Apple silicon Mac

The `vz` provider runs one Debian 13 arm64 VM per machine through [Lima’s VZ driver](https://lima-vm.io/docs/config/vmtype/vz/). The controller, SSH gateway and Caddy run as launch agents on macOS. This works without a Linux host VM or nested virtualization.

Use this for a private, single-owner fleet. The server account must have a macOS graphical login session. You can lock the screen. Logging out, shutting the lid or allowing the Mac to sleep can interrupt service. After a reboot, sign in and make sure the VPN address is assigned. All agents run as the same user. Anyone with access to that account controls the fleet, VM disks and private CA. Only run trusted guests. They have outbound networking and may reach your LAN.

## Prepare the Mac and DNS

1. Install [Homebrew](https://brew.sh/) and run `brew install lima caddy` as the server user. Use Lima 2.3 or newer. Ensure that Remote Login is enabled for this account if deploying over SSH.
2. Verify `ssh personal-mb` works from your workstation with a trusted host key and no password prompt. On the Mac, run `uname -sm` and expect `Darwin arm64`. Find the assigned WireGuard IPv4 address using `ifconfig`.
3. Point both `one.personal` and `*.one.personal` to that address in private DNS. The example uses `10.8.0.3`. One leaves DNS management to you. Allow TCP 443 from your clients. The Mac needs outbound HTTPS for the pinned Debian image and packages.

**Existing servers** — Choose a free address and port. The installer refuses to take over an occupied endpoint. A Firecracker or Incus fleet has its own disks, users and authorities. Deploying `vz` creates a separate fleet. For a side-by-side trial use a distinct domain and wildcard, such as `trial.one.personal` and `*.trial.one.personal`, and `--https-port 8443`. Use a separate CLI profile, for example `export ONE_PROFILE="$HOME/.config/one/trial.json"`. Keep hostname SSH setup disabled for overlapping wildcard domains.

For the optional [native SSH prompt](SSH.md#enable-the-listener), use `"management_ssh": "auto"` when port 22 is free. If Remote Login already uses port 22, add `"management_ssh": "10.8.0.3:2222"` to the example below and connect with `ssh -p 2222 one.personal`. Restrict that port to trusted VPN clients.

## Install

Choose `vz` as the provider in your [deployment configuration](DEPLOYMENT.md#deployment-configuration). Save the following as `fleet.json` with your own host, dashboard domain and address.

```json
{
  "host": "personal-mb",
  "provider": "vz",
  "domain": "one.personal",
  "public_ip": "10.8.0.3"
}
```

Build a release and create the first VM from the workstation.

```sh
make release
one up playground --config fleet.json
```

You can supply the same settings as flags.

```sh
one up playground --host personal-mb --provider vz --domain one.personal --public-ip 10.8.0.3
```

One sends `dist/one-darwin-arm64` over SSH, installs into `~/.one-vz` and saves a workstation profile. It asks before registering a workstation SSH key and offers hostname SSH setup. Use `--bundle DIR` for an extracted release elsewhere. No DNS credential or sudo is needed. One installation is supported per logged-in account.

The installer serializes release changes in `~/.one-vz/install.lock`. For an interrupted incremental update follow [recovery instructions](UPDATES.md#activation-and-recovery). A full install can leave an empty lock directory behind. Confirm no installer is running before removing an empty lock directory with `rmdir ~/.one-vz/install.lock`. A normal failure attempts to restore all previous launch agents. Check `~/.one-vz/org.one.vz.*.log` and the installer output if any agent fails to recover. New spare creation waits for the HTTPS listener, the SSH gateway and broker, and bootstrap to succeed.

Port 443 uses a user launchd socket on the chosen IPv4 address, forwarding to Caddy on `127.0.0.1:19443`. Connections on this path share a loopback source for rate limiting and logs. A high port such as `--https-port 8443` lets Caddy bind directly to the chosen IP and retain client addresses. The controller listens on `127.0.0.1:17081`. Caddy uses the gateway’s private Unix socket for the SSH tunnel. Do not expose the internal listeners.

## Faster VM creation

Add `"warm_pool": {"size": 1}` to `fleet.json` for one ready guest. See [warm pool configuration](DEPLOYMENT.md#faster-vm-creation) for sizing, host capacity and verification.

## Verify the CA and sign in

The installing CLI verifies the fleet using the public CA retrieved over SSH. This trust is scoped to the profile. Browser trust is separate. The installer reports the dashboard URL, a SHA-256 fingerprint and a private owner claim link. On each client retrieve the **public certificate only** over trusted SSH.

```sh
scp personal-mb:.one-vz/tls/caddy/pki/authorities/local/root.crt ./one-personal.crt
openssl x509 -in one-personal.crt -noout -fingerprint -sha256 | tr -d ':'
curl --cacert one-personal.crt -I https://one.personal/
```

Match the fingerprint to the installer output before adding trust. On macOS, import the certificate into the login keychain in Keychain Access and enable trust for SSL. A trusted root can authenticate other sites too. Only trust a Mac and account you control. Never export the CA private key. Restart clients that cache trust settings.

Open the claim link and set up owner authentication. On the installing workstation you can already run the following commands.

```sh
one host status
one ssh playground -- hostname
one open playground
```

Other workstations can run `one login --endpoint https://one.personal` after configuring CA trust. Include the external port in HTTPS URLs if using a high port. Accept the hostname setup prompt or run `one ssh-config install` to enable `ssh playground.one.personal`. The first boot downloads the image and packages. Guest apps should listen on `0.0.0.0`. A guest’s `10.231.0.x` address is local to its VM. One reaches it through authenticated SSH forwarding. The runtime uses [plain mode](https://lima-vm.io/docs/config/plain/) with no host mounts, workstation SSH key import or automatic app forwards. SSH uses the HTTPS tunnel exclusively. Credential egress and direct SSH publication are unavailable on this provider.

## Operations

- Use [incremental updates and rollback](UPDATES.md) for routine software releases. Rerun `one up playground --config fleet.json` with the same endpoint for installer changes. Back up `~/.one-vz` privately with guests stopped and the controller offline before upgrading. The directory includes private keys and sparse disks.
- After login, One reconciles guests whose desired state is running. If the VPN came up late, check the listeners and rerun deployment once the IP is present.
- Inspect `~/.one-vz/org.one.vz.*.log`, `~/.one-vz/data/lima/last-error.log` and `LIMA_HOME="$HOME/.one-vz/data/lima" limactl list`. Keep Lima configuration and diagnostics private. They may contain provisioning secrets.
- If the initial owner link expires, run `~/.one-vz/current/one claim --config ~/.one-vz/current/config.json` on the Mac. This retires any earlier unused link.
- To take the server offline, stop guests through One, then unload the agents with the commands below. The plist files remain installed for the next login. Rerunning deployment also starts them.

```sh
for name in https caddy gateway controller; do
  launchctl bootout "gui/$(id -u)/org.one.vz.$name" 2>/dev/null || true
done
```

For a real provider lifecycle check on a development Mac, run `ONE_TEST_VZ=1 go test -count=1 -timeout 15m -run '^TestVZLifecycle$' ./internal/one`. This uses a disposable Lima home under `/private/tmp`. It creates a VM, checks its app and SSH host certificate, grows the disk, restarts the VM and deletes it.
