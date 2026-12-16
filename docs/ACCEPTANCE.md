# Real-host acceptance

Use a disposable bare-metal Debian 13 or Ubuntu 24.04 host and a dedicated Cloudflare DNS suffix. This procedure changes that host and creates actual VMs; the automated demo suite does not substitute for it.

1. Verify its SSH host key, KVM availability, assigned IPv4, passwordless privileges, sufficient capacity, and upstream firewall permissions for host SSH and TCP 80 and 443. Only direct and migration tests need the assigned guest ports in 2201–2299.
2. Build with `make release`. Supply a zone-scoped Cloudflare token and run `one up alpha --host ... --domain ...`. Approve the local public key when prompted. Confirm stage output, administrator setup, trusted dashboard HTTPS, and an interactive shell with `one ssh alpha`. Open `one open alpha` in a fresh browser, sign in, and confirm the guest serves its welcome page under the VM hostname before installing an app.
3. Verify exactly two owned DNS records: dashboard and wildcard A records. Repeat installation; confirm no duplicates and no changes to unrelated DNS records or existing SSH access.
4. Create `beta` with 2 vCPU, 2 GiB RAM, and 20 GiB disk. Compare each guest's hostname, CPU count, memory, and filesystem. Confirm distinct private IPs and hostname destinations. In tunnel mode both VMs should report `ssh_ready: true` and `ssh_port: 0` in `one list --json`.
5. Run an app on alpha at 8000. Switch the guest port to 8000 and keep its route private. Confirm an unauthenticated browser must log in, an authenticated browser reaches it, beta's app stays private, and WebSockets work. Set alpha public and verify anonymous access. With a stream open, set it private and verify the stream closes. Reopen a private WebSocket as owner and sign out. Verify it disconnects and opening the app again requires sign-in. Disable the route and verify access disappears. Unknown hostnames must not route or authorize certificate issuance.
6. Run the [network and service checks](#network-and-service-checks) from the guest, host and workstation. Verify host ports 2019, 7080, and 7081 are inaccessible from the guest and public Internet.
7. Write a file in alpha, run `one restart alpha`, then stop it, resize it to 2 vCPU/4 GiB/30 GiB, and start it. Confirm resources, expanded filesystem, file contents, and its original SSH endpoint. Disk shrink and live resize must fail clearly for the built-in providers.
8. Stop the controller during an in-progress operation and restart it. Confirm the operation resumes without duplicate VMs or reused ports. Simulate a failed boot and verify retry through start and visible operation errors.
9. Reboot the host. Confirm One, firewall, Caddy, and Incus services return; previously running VMs return; stopped VMs stay stopped; files, SSH endpoints, private login, and public routes persist.
10. Verify Caddy's persistent certificate storage and renewal configuration. Use an ACME staging environment for repeated issuance testing; do not claim renewal was observed merely because issuance succeeded.
11. Delete alpha and beta through UI/CLI. Verify disks and routes are removed and IP/SSH allocations can be reused. The installation's wildcard DNS remains intentionally installed.

Also exercise a DNS conflict, invalid API token, interrupted install, untrusted SSH host, occupied HTTP ports, and delayed DNS propagation. Each must fail at a named stage without overwriting unrelated resources. Re-run after correcting the cause to verify recovery.


## Network and service checks

Run these checks while the two disposable VMs exist. Record the provider, host OS and results with the install. A timeout by itself can also mean the destination was down.

| Where | Check | Expected result |
| --- | --- | --- |
| Guest shell opened with `one ssh alpha` | Run `curl -4fsS --noproxy '*' --max-time 5 -o /dev/null https://example.com/`. | Success verifies DNS, outbound IPv4 and TLS. |
| Same guest | Run `curl -4sSI --noproxy '*' --max-time 5 -o /dev/null http://169.254.169.254/`. Repeat against a known listening HTTP endpoint on your own host LAN. Verify the LAN endpoint works from the host first. | Neither guest connection reaches the destination. With the default drop rules curl times out. Any HTTP response, including 401, indicates reachability. |
| Incus guests only | Obtain beta’s private IPv4 from `one show beta`. Confirm its welcome page on guest port 18080 is up, then run `curl -4fsS --noproxy '*' --max-time 5 -o /dev/null http://BETA_PRIVATE_IP:18080/` inside alpha. Record `sysctl net.bridge.bridge-nf-call-iptables` on the host if available. | Alpha can reach beta on the managed bridge, including on hosts with bridge packet filtering enabled. |
| Host | Run `sudo nft list table inet one` and inspect `non_internet_v4` and `vm_forward`. | The reserved IPv4 ranges and guest-interface forwarding rules are present for this runtime. |
| Host | Run `curl -sS --noproxy '*' --max-time 3 -o /dev/null http://127.0.0.1:2019/config/`. | Connection refused while Caddy is active and serving the dashboard. |
| Incus host only | After the first guest boots, run `sudo incus --force-local --project default profile get metal-fleet user.one.image`. | A 64-character lowercase hexadecimal image fingerprint. |
| Workstation | Replace YOURDOMAIN with the installation suffix and run `curl -fsSI https://one.YOURDOMAIN/`. Then run `one ssh alpha -- whoami`. | The trusted HTTPS response includes `Strict-Transport-Security: max-age=31536000`. The SSH command prints `fleet` through the configured transport. |

After the create, restart, stop, resize, start and delete checks, review `sudo journalctl -b -u one.service` for permission or device errors during those operations. For Firecracker and QEMU, also inspect the corresponding per-VM service journal. Verify the operations succeeded with the installed systemd restrictions in effect.

## Account SSH access

- On a workstation with a disposable HOME, run `one login` against the installed host. Decline registration and verify no private key was written and no account key was added. Repeat and approve; verify the displayed SHA256 fingerprint, private-key permissions (0600), and that only the public key reaches the host.
- Create a VM in the browser without any key field. Verify `one ssh NAME` works after registration, and that a second approved workstation key can connect to both new and existing machines. Repeat login/up and verify no duplicate key or repeated approval prompt.
- Revoke one key while the VM is running. Wait for Settings to report successful synchronization; verify a fresh SSH connection with that key fails while the remaining approved key succeeds. Check that active tunnels for the revoked key close within five seconds and that the other device stays connected. Direct sessions can remain open. Revoke the final key and confirm fresh SSH logins fail while the dashboard remains usable.
- Stop a VM, change keys, and confirm the pending status. Start through One; verify the new list is installed, stale home-directory/cloud-init keys no longer authorize the managed fleet user, and `sshd -t` passes. Review the brief boot/sync interval separately if strict revocation latency is required.
- Make the guest agent unavailable, change keys, and verify Settings reports the sync failure without claiming revocation completed. Restore the agent and verify automatic retry, including after restarting One. Migration of legacy per-VM keys must happen once, and a revoked migrated key must never return after restart.


## SSH migration

Use the [migration sequence](SSH.md#install-and-migrate) on a disposable direct-mode fleet. Record both VM IDs and private IPs. Keep one VM stopped. In migration mode, test direct access and hostname SSH to the running guest, then verify the stopped VM reports `one start NAME`. After cutover, check the original guest ports from the workstation and confirm host SSH remains reachable. Start the second VM, verify both hostname connections and compare their IDs and IPs. Test explicit rollback and confirm the original endpoints return.

## Single-owner CLI sign-in

- Run `one login --endpoint ...` with `ONE_TOKEN` unset. Verify the browser opens a blank code field and requires the owner password and second factor when signed out. Enter the terminal code, check the source IP and request age, and compare the displayed fingerprint with the terminal before approving. Repeat with `--no-browser` from a headless workstation.
- Deny a request and verify neither a local private key nor a usable CLI profile is created. Test an expired request, double polling, cross-origin approval, and a second API token attempting approval without a browser session.
- Approve, verify the CLI can list/create machines, remove that device's key in Settings, and verify fresh CLI API calls are immediately unauthorized. Verify guest SSH revocation separately after its access sync finishes.

## Firecracker and QEMU/KVM

### Testing locally on Apple silicon

On an M4 Max, Lima's `vz` driver can expose KVM to a Linux VM. Use one disposable Linux host per provider. For example, with Lima installed:

```sh
lab_network='.networks = [{"vzNAT": true, "interface": "labwan", "metric": 50}]'
limactl start --name=one-qemu --vm-type=vz --nested-virt --cpus=4 --memory=6 --disk=36 --plain --mount-none --set="$lab_network" template:ubuntu-24.04
limactl start --name=one-firecracker --vm-type=vz --nested-virt --cpus=4 --memory=4 --disk=36 --plain --mount-none --set="$lab_network" template:debian-13
limactl shell one-firecracker -- ls -l /dev/kvm /dev/net/tun
```

For workstation SSH tests, use the Linux host's Mac-reachable NAT address as One's host IP and verify `ip -4 route get 1.1.1.1` selects that interface. For local HTTPS tests, resolve the dashboard and guest names to the gateway and trust a test CA in the test client. Public DNS, ACME issuance, and provider-side firewalls need separate testing on a publicly reachable host.

### Public host

Use a fresh supported Linux host with accessible KVM and TAP for each provider. With the domain and DNS token from the installation section, run `one up first --host root@HOST --domain DOMAIN --provider firecracker`. Repeat separately with `--provider qemu`.

1. Confirm Settings reports the selected runtime. Open the private HTTPS welcome page and use `one ssh first`. Write a file under the fleet user's home.
2. Create a second VM with `one up second`. Check distinct SSH destinations, working DNS and outbound HTTPS from both guests, isolation from host management ports, and published HTTP from each guest.
3. Stop the first VM. Grow its CPU, memory and disk, start it, and verify guest CPU count, memory, filesystem size, and the original file. Repeat after a host reboot.
4. Revoke a workstation key and verify fresh guest logins with that key fail. Confirm the controller can still stop and start the guest with the fleet allowlist empty.
5. Delete a guest. Confirm its service is inactive, TAP and SSH forwarding are gone, its disk is removed, and the second VM still works.
