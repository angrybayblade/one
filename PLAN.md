# One POC implementation

The agreed POC is implemented in `cmd/one`, `internal/one`, `installer`, and `web`.

- Next.js static dashboard, served by Go; fleet, capacity, lifecycle, resource editing, app routes, history, keys, and tokens.
- SQLite desired state and operation queue with Incus, Firecracker, QEMU/KVM, executable runtime drivers, and a durable demo backend.
- Configurable CPU, RAM, and disk; stopped resizing and disk growth; capacity reserves and no overcommit.
- Private IPv4 guest network, outbound NAT/DNS, stable SSH mappings, and host management isolation.
- Cloudflare DNS API setup/reconciliation, Caddy automatic per-host TLS, private/public app gateway.
- CLI with one-command host setup and VM creation, saved profile, lifecycle, sharing, and SSH.
- Cross-built Linux bundles, Apache-2.0 license, automated Go/browser checks, and real-host acceptance instructions.

The original loopback installer and its regression tests remain available for compatibility.

## Verification remaining outside the local environment

The local Firecracker setup exercises KVM guests. Bare-metal installations still need verification of guest boot and disk growth on the chosen runtime, public DNS and TLS, provider firewall rules, service recovery, and host reboot. Follow the [real-host acceptance procedure](docs/ACCEPTANCE.md).

## Next release cycle

Keep the single-owner experience and `one up NAME`. A controller on an ordinary VPS should be able to place a VM on any enrolled host with sufficient CPU, memory, and disk.

- Enroll each host with its own authenticated agent identity. Run the existing VM provider on the host and report its capacity, capabilities, inventory, and last contact.
- Reserve resources on one host and persist its identity with the VM and create operation in the same transaction. Existing fleets adopt their current host and keep their VM IDs, disks, and URLs.
- Keep public DNS, TLS, and upstream credential keys on the controller. Route app traffic and credentialed egress through the owning host. Identify guests by host and VM so private IP ranges can overlap.
- Reconcile each host independently. A disconnected host retains ownership of its VMs and disks. Retry operations there after reconnect.

The first acceptance test uses one controller and two agents. Disconnect one agent during a create, provision a VM on the healthy host, then reconnect the first. Verify that each VM exists once, with its original disk, SSH access, and app URL.

## Deferred

**Owner password recovery.** Plan a host-local command for an administrator with root SSH access to issue a short-lived, single-use password reset credential. Redemption should work from a new browser when the public password-check budget is full and revoke existing sessions after the owner sets a replacement password.

Server ordering, OS provisioning, domain registration/delegation, custom egress policies, arbitrary TCP/UDP publishing, portless SSH gateways, backups/replication, custom app domains, teams/billing, and agent integrations.
