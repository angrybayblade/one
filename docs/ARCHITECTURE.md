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
        ├─ DNS provider → dashboard + wildcard A records
        └─ per-VM HTTP port (authenticated unless explicitly public)

OpenSSH → one ssh-proxy → Caddy (WSS 443) → isolated SSH gateway → guest:22
VM outbound → mfbr0 DNS + NAT → public Internet
```

The [VM provider contract](VM_PROVIDERS.md) covers capacity, complete inventory, lifecycle, and SSH access. App policy and TLS terminate in the controller and gateway. The diagram shows the Incus network. Firecracker and QEMU use per-VM TAP interfaces and IPv4 masquerading. Only direct and migration modes publish guest ports via Incus proxies or TAP destination NAT.

The server owns lifecycle reconciliation. The workstation uses host SSH for installation and the HTTPS API for fleet operations. Each runtime stores the One machine ID and its SSH endpoint. SQLite records desired state before issuing runtime changes and commits operation completion with its VM update atomically. A single worker serializes runtime changes. Each VM may have only one active mutation. Incomplete operations resume after restart; failures remain visible and retryable rather than looping indefinitely.

Controller code and the guest runtime adapter are independent behind a lifecycle interface. This POC intentionally colocates them. The controller runs as root to reach the local Incus socket, capacity information, and installed DNS credential. Incus access is effectively privileged; do not give untrusted users access to One's administrator API.

The Next.js app is statically exported and served by Go. Fonts are bundled locally. Browser code never receives Cloudflare credentials, Incus access, or the installation CLI token. App gateways and dashboard share the controller process but dispatch by exact hostname before API routing. Caddy's on-demand TLS permission endpoint listens separately on 127.0.0.1:7081 and authorizes only registered hostnames. Unknown names cannot trigger certificate issuance.

Production gateway cookies use the `__Host-` prefix, Secure, HttpOnly and SameSite=Lax. The app gateway removes reserved cookies on requests to guests and filters reserved Set-Cookie headers on their responses. The dashboard sends a one-year HSTS policy over HTTPS. Use the HTTPS dashboard URL for the first visit as well.

Opening a private app sets a random cookie scoped to that app host. The dashboard confirms the owner session and sends a one-minute, single-use ticket directly to the gateway callback in a POST. Redemption requires the original browser cookie, the dashboard Origin, the exact hostname and the current VM ID. The ticket stays out of guest URLs. The resulting app session lasts up to 24 hours. Local HTTP previews use Secure, SameSite=None app cookies for the exchange between the loopback dashboard and the guest’s localhost name.

Private apps accept cross-origin GET and HEAD navigations to a browser tab. Other browser requests must originate from the app, and WebSocket upgrades require its exact Origin. Changing a route’s visibility or port closes its active proxy connections. Owner logout invalidates all private-app tickets and sessions, closes active private streams and signs the current browser out of the dashboard. This does not terminate direct guest SSH connections. Device tokens expire after one year. One hashes passwords with bcrypt and stores digests of browser sessions and API tokens.

One owns a separate nftables table. Guests can reach host-provided DNS but cannot access host management listeners, including Caddy's administrative API. The bridge provides IPv4 NAT. Incus permits VM-to-VM private traffic for this single-owner POC; outbound credential grants apply to all API paths on each granted HTTPS hostname. General Internet egress remains available. See [outbound credentials](EGRESS.md). Existing provider firewalls and arbitrary host deny rules are not replaced.

## Multi-tenant egress gaps

One currently trusts a single fleet owner. Shared credential names are fleet-wide, and the TLS gateway runs inside the controller with access to its SQLite database. Incus guests share a bridge. Firecracker and QEMU have per-VM TAP interfaces, but their gateway still runs in the controller. The following work is open for a deployment that serves unrelated tenants.

- [ ] **Enforce ownership in the API, database, and gateway.** Derive the tenant from the authenticated session. Scope credential names to that tenant and use tenant-scoped foreign keys so a grant can link only a VM and credential with the same owner. At request time, identify the tenant and VM through the host-managed network attachment and verify the destination and active grant. Test two tenants that both name their VM `playground` and their credential `github`, including overlapping private IPs where supported. Each must be able to list, attach, use, rotate, and revoke only its own credentials.
- [ ] **Restrict which guests can reach the proxy.** Give each tenant a private gateway network namespace. Route only enrolled VM interfaces to its TLS listener and remove that route when the VM loses its last grant. Check on each supported runtime that an enrolled guest can connect, an unenrolled sibling and another tenant cannot establish a connection, and a reused VM address does not inherit access.
- [ ] **Separate the gateway from the privileged controller.** Run an unprivileged gateway process per tenant with access only to that tenant’s active grants. Verify under its service identity that it cannot read `one.db`, access another tenant’s credentials, call the controller admin API, or open hypervisor management sockets.
- [ ] **Make TLS visibility explicit.** Offer an integration hostname for clients that should send ordinary API traffic directly to the upstream. Require explicit per-VM opt-in for transparent routing of an upstream hostname. Document that the gateway can then read even a tool’s separate personal token, plus request and response bodies. Verify ordinary GitHub traffic stays direct until the VM opts in.
- [ ] **Guard the entire credential path against diagnostic leaks.** Confine raw backend credential handling to one package. Add a CI rule against direct logging and request dumps there. Permit only predefined diagnostic fields such as tenant ID, VM ID, grant ID, status, latency, and byte counts. Disable header and body capture in surrounding middleware, TLS key logging, and gateway core dumps. Exercise enrollment, rotation, injection, passthrough if enabled, and failure responses with distinct fake tokens. Verify that none appear in logs, traces, or management errors.

## API

All endpoints are under `/api/v1`. Responses are JSON except for the WebSocket upgrade. Failures return `{"error":"actionable message"}` with a non-2xx status. Fleet operations accept `Authorization: Bearer TOKEN` or a dashboard browser session. Browser cookies are not a CLI credential. A verified owner password and second factor authorize dashboard sessions and browser approval of CLI devices.

| Method | Path | Purpose |
|---|---|---|
| GET | `/session` | Session status, demo mode, setup requirement |
| POST | `/setup` | Begin first enrollment or host-authorized recovery with the appropriate single-use link and password |
| POST | `/login` | Verify the password and start a five-minute second-factor challenge |
| POST | `/mfa/{method}/{step}` | Begin or finish TOTP or WebAuthn verification, or finish a recovery-code check. Only a verified claim or login issues a browser session |
| POST | `/factors` | Start an owner change with the browser session, current password, action and optional passkey target. Requires an existing factor before applying the change |
| POST | `/logout` | Revoke current browser and app sessions |
| POST | `/password` | Owner session and `{current_password,new_password}`. Change password and revoke all issued sessions, tokens and pending device approvals |
| POST | `/logout-all` | Owner session and `{current_password}`. Revoke the same credentials while keeping the current password |
| POST | `/device/start` | Unauthenticated CLI enrollment; return polling secret and owner approval link |
| POST | `/device/request` | Owner enters `user_code` to review request IP, age, device name and optional key fingerprint |
| POST | `/device/approve` | Owner-session-only approve/deny decision |
| POST | `/device/poll` | Poll using secret; exchange an approved request for one CLI credential |
| GET | `/authorize?host=VM_HOST` | Owner login handoff to a registered private app |
| GET | `/host` | Capacity, allocated/reserved resources, host and DNS health |
| GET / POST | `/vms` | Inventory / create |
| GET | `/vms/NAME` | VM details and endpoints |
| POST | `/vms/NAME/ACTION` | start, stop, restart, resize, delete, share |
| GET / POST | `/credentials` | List shared outbound credential metadata and linked machines, or create a named credential |
| GET / PUT / DELETE | `/credentials/NAME` | Read metadata, rotate the secret, or remove an unused credential. PUT and DELETE require the credential ID in `If-Match` |
| PATCH | `/credentials/NAME` | Set `guest_env` for new SSH sessions on linked VMs. An empty string clears the binding. Requires the credential ID in `If-Match` |
| GET | `/vms/NAME/egress` | Credential grant metadata and guest synchronization state |
| PUT / DELETE | `/vms/NAME/egress/HOST` | Replace or revoke one outbound grant. Send the machine ID in `If-Match`. The console and CLI also send `credential_id` when attaching a shared credential to bind the selection to that credential’s identity. |
| POST | `/vms/NAME/egress/sync` | Reapply the current public enrollment to the guest |
| GET | `/operations` | Persistent operation history |
| GET | `/operations/ID` | Status and failure detail |
| GET | `/ssh/authority` | Return the pinned authority and the approved device key fingerprint |
| POST | `/ssh/challenge` | Request a challenge for an enrolled hostname |
| POST | `/ssh/tickets` | Exchange a signed challenge for a single-use ticket and current revocations |
| GET | `/ssh/connect` | Upgrade to WebSocket with a ticket and fresh device signature |
| GET | `/ssh/sessions` | List active tunnels and recent events in the owner session |
| DELETE | `/ssh/sessions/ID` | Disconnect an active tunnel as the owner |
| GET / POST | `/keys` | List approved SSH keys. Saving a key requires an owner browser session |
| DELETE | `/keys/ID` | Owner browser session. Revoke the account key and its bound credentials, then synchronize guests |
| GET / POST | `/tokens` | List metadata. Minting requires an owner browser session and shows the plaintext once |
| DELETE | `/tokens/ID` | Owner browser session. Revoke API token |

Create body:

```json
{
  "name": "dev",
  "resources": {"cpu": 2, "memory_mib": 2048, "disk_gib": 20}
}
```

Creation does not require a public key. Account keys authorize all managed VMs. Older CLIs can supply an already approved account key through the optional `public_key` field. Enrolling a new key requires owner approval. Resize accepts `{"resources":{...}}` with all resource values. Share accepts `{"http_port":8000,"visibility":"private"}`; visibility is private, public, or disabled. Start/stop/restart/delete accept `{}`.

Mutations return HTTP 202 and an operation:

```json
{"id":"op_...","vm":"dev","action":"create","status":"pending","created_at":"..."}
```

Poll `/operations/ID` until status is `succeeded` or `failed`. Failed operations include an error; an unsuccessful create may still have a recoverable Incus instance. Inspect and use start/delete rather than submitting another create under the same name.

VM records include desired and observed states, allocated resources, private IP, SSH mode, readiness, destination, command and optional published port, HTTP port, visibility, HTTPS URL, creation time, and last runtime error. Metrics in this POC report allocations and available host capacity, not guest CPU utilization or application health.

After domain delegation, the controller publishes the dashboard and wildcard A records through the configured DNS adapter. Cloudflare is the default. Caddy issues certificates using HTTP/TLS ACME validation. [DNS provider contract](DNS_PROVIDERS.md)


## Local development

`make dev` builds the Go CLI once and runs the selected local backend at `127.0.0.1:7080` with `--dev-ui http://127.0.0.1:3001`. Next.js runs in development mode on the internal loopback port. Go handles `/api/v1/*` itself and proxies UI assets, page requests, and HMR websocket upgrades to Next.js. This keeps browser cookies, requests, and origin checks on the same public origin; no CORS relaxation or API-origin rewriting is needed.

The dev frontend flag is deliberately excluded from saved configuration and accepted only on loopback for the demo or local Firecracker backend. Only its frontend responses get the development CSP needed by Next.js tooling. Production pages allow inline scripts by SHA-256 hash of the scripts in the installed page. API routes use a script policy restricted to the same origin. Static asset validation is skipped for this explicit dev mode, so a previous Next.js build is not required. The default installed-server behavior remains static export hosting.


## Managed SSH access

During `one up --host`, the installer displays the workstation key’s SHA256 fingerprint and asks permission to register it over privileged host SSH. If needed, the CLI generates `~/.ssh/one_ed25519` locally. The install token is bound to the approved key. Use `--yes` to approve the installation prompt in automation or `--skip-ssh-key` for API-only access. On subsequent workstations, `one login` opens the owner’s browser to enter the code printed by the CLI and review the key. Tunnels require a device credential and proof of possession of the approved key. The CLI saves the local identity path for `one ssh NAME`. Private keys stay on the workstation.

Key registration is idempotent. All account keys, not just the first one, authorize the `fleet` account on every VM. The durable key list defines a revision; the worker synchronizes changed revisions after lifecycle operations and on its periodic reconciliation pass. Failures are retained as `access_error` and retried, with `access_status` exposed to the dashboard. Key mutations wake the worker. Stopped VMs remain pending until started through One. The controller revalidates tunnel authorization every second, independently of guest allowlist synchronization. Revocation closes affected tunnels. Existing direct sessions may stay open.

In direct and migration modes, Incus withdraws the public SSH proxy before a managed boot or allowlist update and publishes it after synchronization succeeds. Incus guest exec atomically replaces a root-owned `/etc/ssh/one_authorized_keys` file, validates sshd configuration, and reloads SSH. A managed `Match User fleet` drop-in makes this file authoritative instead of stale cloud-init or home-directory keys. Empty lists deny key login; password and keyboard-interactive login remain disabled. Other guest users are outside this managed allowlist. Existing per-VM keys are migrated to account keys once and cleared from VM records so revocation survives restart. This expands those legacy keys to fleet scope; review the account key list when upgrading.

Machines can be created before any device is registered, but SSH is unavailable until access is configured. In [tunnel mode](SSH.md), the controller verifies the device signature, checks the guest identity against live inventory and passes a connected guest socket to the gateway over a restricted Unix socket. OpenSSH verifies the guest certificate and encrypts the session end to end.


## Single-owner device authentication

The single owner signs in with a password and a second factor. Passkey assertions require user verification and the configured dashboard origin. The fleet keyring encrypts TOTP seeds. One persists the last accepted time step and stores only digests of the single-use recovery codes. Browser sessions, CLI device credentials, and advanced automation tokens all authorize that same owner. There are no team roles, external OAuth providers, or invitations in this model. Private guest applications reuse the owner's login through the existing host-bound ticket flow.

Factor changes use a five-minute challenge tied to the session and action. The dashboard echoes the returned `change_id` as `X-One-Change` on each MFA request so two tabs cannot accidentally confirm each other’s changes. Proving an existing factor completes `remove-passkey`, `remove-totp` or `regenerate`. For `add`, the server consumes the proof and rotates both the challenge and change ID before allowing registration. At least one passkey or authenticator must remain.

After three incorrect authenticator codes, One delays the next check by 30 seconds. Each subsequent failure doubles the delay up to one hour. SQLite stores the failure count and deadline across requests and restarts. During the delay, authenticator checks return HTTP 429 with `Retry-After`. Passkeys and recovery codes remain usable. Success clears the delay.

The host CLI issues a [15-minute owner reset link](DEPLOYMENT.md#recover-owner-access). The database stores its digest. Only a valid link opens reset enrollment, independent of the public password-check budget. Completing enrollment consumes the link, replaces the password and all factors, revokes credentials and device approvals, and issues a browser retry marker in one transaction. The browser must sign in again.

The CLI sends a device name and optional SSH public key to `/device/start`. One returns a 256-bit polling secret, a human-readable confirmation code and the dashboard’s fixed `/device/` URL. The codes expire after ten minutes and the database stores their hashes. The owner enters the code printed in their own terminal. The review shows the self-reported device name, source IP, request age, optional key fingerprint and access being granted. This step reduces approval-link phishing. Someone who persuades the owner to enter a supplied code can still obtain approval.

The approved CLI receives fleet management access. Approving a key also authorizes SSH as `fleet` with sudo on every managed machine. Creating tokens, enrolling keys and approving devices require an owner browser session. Only the CLI start and poll routes accept anonymous POST requests without browser origin headers. One rate limits enrollment and prunes expired requests. The CLI persists a newly generated private key only after approval.

Polling exchanges an approved request for a credential in one SQLite transaction that consumes the request. Replays and expired requests fail. CLI profiles are written with an atomic replacement and mode 0600. Device credentials are bound to their approved key ID; removing a key removes its associated credentials and immediately rejects future API requests even while guest SSH key synchronization is still pending. Revoking an advanced automation token remains supported separately. Browser logout ends its browser/app sessions; it does not sign other approved devices out.

This is a small first-party approval protocol, not a claim of general OAuth/OIDC provider compliance. Local tests cover the real CLI subprocess and browser approval together. Browser terminals remain a separate project.

### Guest forwarding

Built-in runtimes drop guest-initiated IPv4 forwarding to private, link-local (including the standard metadata endpoint), carrier-grade NAT and reserved networks. The policy permits established replies to inbound connections and preserves the managed guest services. It applies to routed traffic at the host. Same-bridge layer-2 isolation and provider services using public IPv4 addresses require separate controls.

### Login throttling

The controller keeps at most 10,000 per-source, per-route buckets. Password checks share a fleet-wide budget of 30 per minute, with one extra public slot every 10 seconds for throttled traffic. HTTP 429 responses from password verification include `Retry-After`. Recognized browsers share a separate owner retry slot every 10 seconds. A host-only marker lasts 30 days and reserves a password check. Signing in still requires the correct password.

Changing the password or signing out everywhere revokes all existing markers and sessions. In the same transaction, One creates a fresh marker for the browser that just proved the current password. That browser can use the owner slot immediately. A new browser or one with cleared or expired cookies can still have to retry under sustained load.
