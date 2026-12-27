# Hostname SSH

A new Incus, Firecracker or QEMU installation defaults to `tunnel`. The workstation reaches the dashboard over HTTPS and WSS on 443. The controller connects to the guest's private IPv4 address on port 22. Keep the host's own administration port reachable separately.

## Manage machines with OpenSSH

The optional management listener gives you a restricted One prompt. It never opens a shell on the physical host. Guest SSH keys, management approvals and CLI credentials are separate. A management key can create, start, stop, resize and **permanently delete** any VM.

### Enable the listener

Native management SSH is opt-in. For a dedicated deployment, use **port 22** on the dashboard IP so clients can run `ssh one.example.com` with stock OpenSSH. Keep a separate working path to the host administrator account. The installer never moves or stops the host SSH service.

Set `management_ssh` in your deployment JSON, or override it with `one up NAME --config fleet.json --management-ssh auto`. The examples below assume the dashboard name resolves to `10.8.0.3`.

| Deployment | `management_ssh` | Client command |
| --- | --- | --- |
| Dedicated host with port 22 free | `"auto"` | `ssh one.example.com` |
| Shared host with guest tunnels | `"10.8.0.3:2222"` | `ssh -p 2222 one.example.com` |
| Dedicated IP assigned to the host | `"10.8.0.4"` | `ssh 10.8.0.4` or use a DNS name for that IP |
| Disabled | `"off"` or omit the field | Use the dashboard or CLI |

`auto` selects the deployment IPv4 on port 22. An explicit IPv4 without a port also selects 22. For any other port use 1024–65535. Direct and migration guest SSH reserve 2201–2299, so use 2022 for a shared listener in those modes. Management SSH is independent of the guest `ssh_mode`.

Use a private network when possible. To bind a public IPv4, also set `"allow_public_management_ssh": true` or pass `--allow-public-management-ssh`. This grants no keys. Each approved management key has **owner-level access to the entire fleet**. Restrict inbound traffic to trusted clients at the host firewall and cloud security group. One creates no management-specific firewall allowance. Never expose this endpoint as a shared shell for independent tenants.

The installer checks the requested bind before changing services. If the address is occupied, it stops and suggests an alternative when available. Choose a free endpoint and retry. If the host SSH service listens on every address, a second IP alone may still conflict. After installation, check the printed SSH command and host key in **Settings → SSH access → Add device**.

Incremental updates retain the installed configuration. Deployment shorthand is resolved during installation. For manual edits to the installed controller config, use a concrete `IP:PORT` and restart the controller. If the address becomes unavailable, the dashboard stays online and displays a warning in Network and Add device.

For a local preview, run `ONE_DEV_MANAGEMENT_PORT=17022 make dev` and connect with `ssh -p 17022 127.0.0.1`. This works with both demo and local Firecracker. Development listeners are restricted to loopback.

### Connect and approve

1. Open **Settings → SSH access → Add device** on the trusted dashboard. Compare the management host fingerprint with the first OpenSSH prompt. The server keeps this key in `management-ssh.seed` in its data directory.
2. Run the displayed command, for example `ssh one.personal` or `ssh -p 2222 one.personal` on a shared host. OpenSSH tries your approved keys first. If none match, One offers enrollment for the first key that proved ownership. Leave keyboard-interactive authentication enabled for enrollment. One never asks for a password. Use `-o IdentitiesOnly=yes -i ~/.ssh/id_ed25519` to choose a key when multiple keys are available. If you have no key, generate one with `ssh-keygen -t ed25519` and choose an unused path.
3. Leave the terminal open and enter the two-minute code at the printed dashboard URL. Confirm the fingerprint against the key you used, for example with `ssh-keygen -lf ~/.ssh/id_ed25519.pub`. Retries with the same key and source address share the pending code and its original expiry. Close all waiting terminals to cancel or reconnect after expiry for a new code.
4. Type `help`. Use Tab to complete a unique command or VM name and the arrow keys for history. Type `exit` to disconnect.

```text
one> ls
one> up playground
one> info playground
one> stop playground
one> resize playground --cpu 2 --memory 2GiB
one> start playground
one> status
```

At the prompt, use **⌘ Backspace** or **Ctrl-U** to erase back to the start of the line. **Option-Backspace** or **Ctrl-W** erases the previous word. Use **Option-Left/Right** to move by word and **⌘ Left/Right** or **Ctrl-A/E** to jump to either end. If your terminal handles a shortcut locally, use its Ctrl equivalent.

Once approved, run a command directly with `ssh one.personal ls` (include `-p 2222` before the hostname for the shared example). Commands return a nonzero exit status on failure. Interactive deletion asks for the machine name. A one-shot deletion requires `delete NAME --yes`. Check Activity before retrying an interrupted operation.

Approvals last one year. Sessions last up to one hour. Disconnect individual sessions under **Network → SSH gateway**. Revoke the management key under **Settings → SSH access** to close its sessions. Changing the password or signing out everywhere also revokes management approvals. Removing a guest key leaves management approvals intact. The listener rejects port forwarding, agent forwarding and file-transfer subsystems. Use the separate guest connection below for SSH, SCP or SFTP.

## Connect a workstation

Use a patched OpenSSH client (minimum 9.6) on macOS or Linux. Install the One CLI in a stable location. Use a local private key or load a passphrase-protected key into your SSH agent. For agent use, keep its public key on disk and pass its path with `--key`.

```sh
one login --endpoint https://one.example.com
one ssh-config status
one up playground
ssh playground.example.com
ssh playground.example.com 'uname -a'
one ssh playground -- whoami
scp ./app.tar.gz playground.example.com:~/
sftp playground.example.com
rsync -av ./project/ playground.example.com:~/project/
ssh -N -L 3000:localhost:3000 playground.example.com
```

Approve the displayed device code and public key in the owner dashboard. Compare the fleet fingerprint with **Settings → SSH access**. Return to the terminal and type `y` to enable hostname SSH. One adds an Include at the start of `~/.ssh/config` and saves the fleet profile in `~/.ssh/one/`. Pressing Enter skips setup. The host installer offers the same choice after key registration. For VS Code Remote SSH, select the same OpenSSH executable and connect to `playground.example.com`. Install rsync on both ends for file synchronization.

If you declined or enrolled noninteractively, use `one ssh-config install` to opt in. `one ssh NAME` uses an isolated configuration and works without adding an Include. `one ssh-config remove` removes the Include, managed config, revocations and proxy credential for the selected fleet. It retains the trust pin and your regular CLI profile. Use separate `ONE_PROFILE` files to manage multiple fleets. Each hostname uses its own saved fleet credentials under `~/.ssh/one/` independently of the current CLI profile.

With an enrolled profile, `one ssh NAME` goes directly to the same signed challenge used for hostname SSH. Each login still checks the current device, guest identity, host certificate and revocations. One overlaps the gateway TLS handshake with authorization. It does not share an authenticated SSH session between logins.

Existing password and second-factor approval still apply. Automation tokens and keyless profiles cannot open tunnels. Use `one start NAME` for stopped guests. A revoked or expired workstation needs a new browser login. After device loss, revoke the key in Settings to invalidate **all** credentials for that key. Revoking one token affects only that credential. Changing the owner password, signing out everywhere or completing recovery revokes all tunnels. Signing out of a browser leaves approved devices alone. End a connection under **Network → SSH gateway**. Detached processes may continue in the VM.

## Install and migrate

Build matching CLI and Linux bundles with `make release`. Follow [host and DNS setup](DEPLOYMENT.md). For a new host, use the desired built-in provider.

```sh
one up playground --host root@HOST --domain example.com --provider firecracker --ssh-mode tunnel
```

Existing installations retain their mode when the flag is omitted. Older configurations without a mode use direct access. Generic v1 drivers continue to use direct endpoints.

1. Keep a host administration session available. Back up the controller data, provider state, configuration and guest disks. Record the current endpoints with `one list --json`.
2. Repeat the installation command with the same host, provider and domain and **`--ssh-mode migration`**. Use an existing machine name. This deploys the separate gateway, provisions the authority and preserves direct forwarding. Running guests enroll through their provider. Stopped guests enroll on their next start. Start any legacy Incus guest that still lacks an immutable One ID.
3. Use `one login` or `one ssh-config install` on each device. Test a real SSH command, file transfer and port forwarding. Verify the active connection in Network. Finish pending VM operations before proceeding.
4. Repeat the install with **`--ssh-mode tunnel`**. The installer tests a real SSH session through the migration profile and checks fleet identities, running guest readiness and pending enrollment paths. It removes managed Incus proxies or replaces One's TAP NAT rules, checks host administration and probes prior endpoints. Also test from each network that used to reach the guest ports. Remove obsolete upstream firewall exceptions.
5. If interrupted, inspect `/etc/one/config.json` and re-run the installer in the recorded mode. To roll back deliberately, repeat the installation with **`--ssh-mode direct`** and use `one ssh-config remove` on workstations. Existing disks and VM identities remain in place. The driver restores publication after key synchronization. Guest certificates can remain installed. A failed connection never switches modes.

## Trust and rotation

The controller stores its Ed25519 signing seed in `ssh-host-ca.seed` in the data directory, separate from egress secrets. Back it up securely together with the database and its serial counter. The Incus agent or the pinned TAP provisioning channel supplies the public host key. One signs only the exact guest hostname, renews 24-hour certificates within six hours of expiry and reissues them on managed boots. The proxy refreshes the OpenSSH revocation file before each connection. A deleted machine's old credentials cannot address a replacement with the same name.

For planned CA rotation, back up the data directory, then use the host administration channel. This interrupts tunnels.

```sh
sudo systemctl stop one.service
sudo /opt/one/current/one ssh-ca rotate --config /etc/one/config.json
sudo systemctl start one.service
```

Record the printed fingerprint over this trusted channel. Compare it with the dashboard after restart. If rotation was interrupted with a mismatched seed, keep the service stopped and repeat the rotation to produce a fresh matched pair. On each workstation, after verifying the new fingerprint, remove the managed integration, move the old `~/.ssh/one/example.com.known_hosts` aside and repeat browser login. Investigate any unexpected pin or guest key change before reconnecting.

## Reverse proxy and isolation

The installer configures Caddy. A separately managed HTTPS proxy must route the exact dashboard host and path to the gateway's Unix socket. Give its worker group access to the gateway HTTP socket only. Keep the broker socket restricted to the controller and gateway. Preserve Authorization and X-One-Proof, disable logging of headers and leave browser origin and cookie headers intact for rejection.

On both controller and gateway requests, overwrite `X-One-Client-IP` with the direct peer address. When upgrading an existing Caddy configuration, add `header_up X-One-Client-IP {http.request.remote.host}` inside the gateway proxy block too. Otherwise clients can supply their own source address. For Nginx, use the following location inside the dashboard's TLS server block.

```nginx
location = /api/v1/ssh/connect {
    proxy_pass http://unix:/run/one-ssh-gateway/http.sock:;
    proxy_http_version 1.1;
    proxy_set_header Host $host;
    proxy_set_header X-One-Client-IP $remote_addr;
    proxy_set_header Upgrade $http_upgrade;
    proxy_set_header Connection "upgrade";
    proxy_read_timeout 90s;
    proxy_buffering off;
    access_log off;
}
```

Route dashboard API requests to the controller as usual. The stock installer still requires its own ingress and an assigned public IPv4. NAT and existing Nginx provisioning are separate deployment work.

The gateway sees metadata and ciphertext volume. OpenSSH handles user authentication, commands and data. The controller, hypervisor and host administrator are trusted. Neither SSH nor this gateway protects guest memory or storage from a malicious host.

## Diagnostics and limits

- Check `one ssh-config status`, `ssh -G playground.example.com` and `ssh-add -l`. Narrow conflicting wildcard proxy or hostname rules. Reinstall the configuration after relocating the CLI or key.
- Check `systemctl status one one-ssh-gateway caddy` and guest SSH readiness. A broker outage closes established tunnels after at most four seconds without a heartbeat. Restarting the gateway requires reconnecting.
- **Activity** shows recent metadata only. Retention defaults to 30 days and at most 2,000 records. Do not collect SSH traffic, authorization headers or connection tickets in diagnostics.
- The controller counts failed device authentication and rejected ticket redemptions in memory. Owners can read `unauthenticated_rejections` from `GET /api/v1/ssh/sessions` since the last controller restart. Only these failures use the source budget. Approved devices sharing that address retain their own per-key limits. Rejected destinations requested with a valid device credential still appear in Activity.
- Configure `ssh_limits` in the host JSON and restart the controller. Defaults are `device` 32, `host` 256, `timeout_seconds` 10, `source_per_minute` 600, `device_per_minute` 180 and `retention_days` 30. A login uses multiple requests. Tickets expire after 30 seconds and are consumed once. Established sessions have their own continuous authorization checks.

See [OpenSSH host certificates](https://man.openbsd.org/ssh-keygen#CERTIFICATES), [client configuration](https://man.openbsd.org/ssh_config) and [OWASP WebSocket guidance](https://cheatsheetseries.owasp.org/cheatsheets/WebSocket_Security_Cheat_Sheet.html).
