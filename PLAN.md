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

## Deferred

Multi-host scheduling, server ordering, OS provisioning, domain registration/delegation, custom egress policies, arbitrary TCP/UDP publishing, portless SSH gateways, backups/replication, custom app domains, teams/billing, and agent integrations.
