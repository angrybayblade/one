# Architecture and API

```text
Browser / one CLI
        │ HTTPS
      Caddy ── ACME / persistent certificate storage
        │ loopback HTTP, original Host
   Go controller + app gateway
        ├─ Next.js static export (dashboard hostname only)
        ├─ SQLite: VMs, desired state, operations, credentials, SSH keys
        ├─ VM provider → Incus, Firecracker, QEMU/KVM, executable plugin, or demo
        ├─ Cloudflare API → dashboard + wildcard A records
        └─ per-VM HTTP port (authenticated unless explicitly public)

OpenSSH client → server IPv4:2201–2299 → Incus NAT proxy → guest:22
VM outbound → mfbr0 DNS + NAT → public Internet
```

The [VM provider contract](VM_PROVIDERS.md) covers capacity, complete inventory, lifecycle, and SSH access. App policy and TLS terminate in the controller and gateway. The diagram shows the Incus network. Firecracker and QEMU use per-VM TAP interfaces, IPv4 masquerading and SSH destination NAT.

The server owns lifecycle reconciliation. The workstation uses SSH only for installation; subsequent commands use the HTTPS API. Each runtime stores the One machine ID and its SSH endpoint. SQLite records desired state before issuing runtime changes and commits operation completion with its VM update atomically. A single worker serializes runtime changes. Each VM may have only one active mutation. Incomplete operations resume after restart; failures remain visible and retryable rather than looping indefinitely.

Controller code and the guest runtime adapter are independent behind a lifecycle interface. This POC intentionally colocates them. The controller runs as root to reach the local Incus socket, capacity information, and installed DNS credential. Incus access is effectively privileged; do not give untrusted users access to One's administrator API.

The Next.js app is statically exported and served by Go. Fonts are bundled locally. Browser code never receives Cloudflare credentials, Incus access, or the installation CLI token. App gateways and dashboard share the controller process but dispatch by exact hostname before API routing. Caddy's on-demand TLS permission endpoint listens separately on 127.0.0.1:7081 and authorizes only registered hostnames. Unknown names cannot trigger certificate issuance.

Production cookies use the `__Host-` prefix, Secure, HttpOnly, SameSite=Lax, and no Domain attribute. Guest apps cannot receive or set the dashboard's management cookie. Private-app tickets expire after one minute. Each ticket and app session is bound to the exact hostname and immutable VM ID. Reusing a machine name requires a fresh app login. Logout invalidates the browser session and all app sessions. CLI tokens are revocable and expire after one year. Passwords are bcrypt-hashed; tokens and sessions are stored as SHA-256 hashes. Browser mutations require an exact Origin match; bearer-token clients use explicit authorization instead.

One owns a separate nftables table. Guests can reach host-provided DNS but cannot access host management listeners, including Caddy's administrative API. The bridge provides IPv4 NAT. Incus permits VM-to-VM private traffic for this single-owner POC; egress destination policies are not implemented. Existing provider firewalls and arbitrary host deny rules are not replaced.

## API

All endpoints are under `/api/v1`. Responses are JSON. Failures return `{"error":"actionable message"}` with a non-2xx status. Authenticated routes accept `Authorization: Bearer TOKEN` or a dashboard browser session. Browser cookies are not a CLI credential. The single owner password authorizes dashboard sessions and browser approval of CLI devices; CLI credentials are derived sessions, not a separate identity provider.

| Method | Path | Purpose |
|---|---|---|
| GET | `/session` | Session status, demo mode, setup requirement |
| POST | `/setup` | `{token,password}`; one-time administrator setup |
| POST | `/login` | `{password}`; issue browser session |
| POST | `/logout` | Revoke current browser and app sessions |
| POST | `/device/start` | Unauthenticated CLI enrollment; return polling secret and owner approval link |
| GET | `/device/request?code=...` | Owner-session-only review of device name and fingerprint |
| POST | `/device/approve` | Owner-session-only approve/deny decision |
| POST | `/device/poll` | Poll using secret; exchange an approved request for one CLI credential |
| GET | `/authorize?host=VM_HOST` | Owner login handoff to a registered private app |
| GET | `/host` | Capacity, allocated/reserved resources, host and DNS health |
| GET / POST | `/vms` | Inventory / create |
| GET | `/vms/NAME` | VM details and endpoints |
| POST | `/vms/NAME/ACTION` | start, stop, restart, resize, delete, share |
| GET | `/operations` | Persistent operation history |
| GET | `/operations/ID` | Status and failure detail |
| GET / POST | `/keys` | List / save SSH public keys |
| DELETE | `/keys/ID` | Revoke account key; synchronize existing guests |
| GET / POST | `/tokens` | List metadata / mint token, plaintext shown once |
| DELETE | `/tokens/ID` | Revoke API token |

Create body:

```json
{
  "name": "dev",
  "resources": {"cpu": 2, "memory_mib": 2048, "disk_gib": 20}
}
```

Creation does not require a public key. Account keys authorize all managed VMs. The legacy optional `public_key` field registers an account key for compatibility with older CLIs; it is no longer VM-specific. Resize accepts `{"resources":{...}}` with all resource values. Share accepts `{"http_port":8000,"visibility":"private"}`; visibility is private, public, or disabled. Start/stop/restart/delete accept `{}`.

Mutations return HTTP 202 and an operation:

```json
{"id":"op_...","vm":"dev","action":"create","status":"pending","created_at":"..."}
```

Poll `/operations/ID` until status is `succeeded` or `failed`. Failed operations include an error; an unsuccessful create may still have a recoverable Incus instance. Inspect and use start/delete rather than submitting another create under the same name.

VM records include desired and observed states, allocated resources, private IP, stable SSH port/command, HTTP port, visibility, HTTPS URL, creation time, and last runtime error. Metrics in this POC report allocations and available host capacity, not guest CPU utilization or application health.

No database service, cloud control plane, managed identity service, or DNS-provider module in Caddy is required. Cloudflare DNS uses the API; Caddy certificates use HTTP/TLS ACME validation. Domain delegation remains an external prerequisite.


## Local development

`make dev` builds the Go CLI once and runs the demo backend at `127.0.0.1:7080` with `--dev-ui http://127.0.0.1:3001`. Next.js runs in development mode on the internal loopback port. Go handles `/api/v1/*` itself and proxies UI assets, page requests, and HMR websocket upgrades to Next.js. This keeps browser cookies, requests, and origin checks on the same public origin; no CORS relaxation or API-origin rewriting is needed.

The dev frontend flag is deliberately excluded from saved configuration and accepted only for the loopback demo backend. Only its frontend responses get the development CSP needed by Next.js tooling. Production and API responses retain their existing policy. Static asset validation is skipped for this explicit dev mode, so a previous Next.js build is not required. The default installed-server behavior remains static export hosting.


## Managed SSH access

`one login` defaults to an owner-approved browser device flow; it detects a local key and displays its SHA256 fingerprint and a matching confirmation code. The owner signs in with the existing password and explicitly approves the device. `one up` reuses the saved profile and approved identity; the installation/explicit-token path asks for registration permission in the terminal. If none is present, the CLI offers to generate `~/.ssh/one_ed25519` locally. Private keys never leave the workstation. `--yes` explicitly approves registration in the existing-token automation path and cannot approve an unauthenticated device request; `--skip-ssh-key` leaves access unconfigured. The CLI profile retains only the local identity path alongside its API token; `one ssh NAME` uses that identity when available.

Key registration is idempotent. All account keys, not just the first one, authorize the `fleet` account on every VM. The durable key list defines a revision; the worker synchronizes changed revisions after lifecycle operations and on its periodic reconciliation pass. Failures are retained as `access_error` and retried, with `access_status` exposed to the dashboard. Key mutations wake the worker. Stopped VMs remain pending until started through One. Sync is asynchronous and can wait behind an active lifecycle operation; do not treat key deletion as an instantaneous network cutoff. Existing SSH sessions are not terminated.

Incus withdraws the public SSH proxy before a managed boot or allowlist update and publishes it after synchronization succeeds. Incus guest exec atomically replaces a root-owned `/etc/ssh/one_authorized_keys` file, validates sshd configuration, and reloads SSH. A managed `Match User fleet` drop-in makes this file authoritative instead of stale cloud-init or home-directory keys. Empty lists deny key login; password and keyboard-interactive login remain disabled. Other guest users are outside this managed allowlist. Existing per-VM keys are migrated to account keys once and cleared from VM records so revocation survives restart. This expands those legacy keys to fleet scope; review the account key list when upgrading.

Machines can be created before any device is registered, but SSH is unavailable until access is configured. This implements automatic account-key management over direct SSH, not an SSH gateway or a browser terminal. Real-host guest-agent and sshd integration still require the acceptance checks; automated tests use simulated Incus plus isolated script tests.


## Single-owner device authentication

The owner password is the only interactive login identity. Browser sessions, CLI device credentials, and advanced automation tokens all authorize that same owner. There are no team roles, external OAuth providers, or invitations in this model. Private guest applications reuse the owner's login through the existing host-bound ticket flow.

Token-free CLI login follows a device-approval pattern. The CLI sends its public key and device name to `/device/start`; One returns a 256-bit polling secret and a separate human confirmation code, expiring after ten minutes. The database stores only the hashes of those codes. The browser approval link carries the confirmation code, never the polling secret. The owner must confirm the code and approve through a valid browser session. An API bearer token alone cannot approve another device.

Only `/device/start` and `/device/poll` allow non-browser POST requests with no Origin or Fetch Metadata header; cross-origin browser requests remain rejected. Enrollment is rate limited and expired requests are pruned. Approval metadata is owner-only and includes the public-key fingerprint. Denial grants neither an account key nor a CLI credential. The CLI persists a newly generated private key only after approval.

Polling exchanges an approved request for a credential in one SQLite transaction that consumes the request. Replays and expired requests fail. CLI profiles are written with an atomic replacement and mode 0600. Device credentials are bound to their approved key ID; removing a key removes its associated credentials and immediately rejects future API requests even while guest SSH key synchronization is still pending. Revoking an advanced automation token remains supported separately. Browser logout ends its browser/app sessions; it does not sign other approved devices out.

This is a small first-party approval protocol, not a claim of general OAuth/OIDC provider compliance. Local tests cover the real CLI subprocess and browser approval together. The broader core parity backlog (browser terminal, seamless SSH hostname routing, file-transfer ergonomics) remains open; passing auth contracts does not assert complete exe.dev parity.
