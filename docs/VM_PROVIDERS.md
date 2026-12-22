# Adding a VM provider

One selects one provider per host. Run `one providers` for the drivers available on your workstation. The first `one up NAME --config fleet.json` or `one up NAME --host ... --domain ... --provider NAME` enrolls the host and creates its first VM. The fleet database records the provider and checks it at startup.

| Provider | Guest runtime | Host setup |
| --- | --- | --- |
| `incus` (default) | Incus-managed KVM VM | Incus profile, storage pool, bridge |
| `firecracker` | Firecracker microVM with jailer | KVM, TAP, systemd, pinned Firecracker release |
| `qemu` | Native QEMU system emulator with KVM | KVM, TAP, systemd, distribution QEMU |
| `vz` | Debian arm64 via Apple Virtualization and Lima | [macOS deployment](MACOS.md) using `one up` with `--provider vz` |
| `demo` | Local simulation | `one serve --demo` or `make dev` |

Firecracker and QEMU share the [Linux executable driver](../installer/linuxvm/driver.py). The installer checks SHA-256 digests for a matching Ubuntu 24.04 kernel, initrd, and cloud image. Each VM gets a persistent sparse raw disk, NoCloud seed, dedicated runtime UID, and point-to-point TAP. The host chooses a free /23 at installation and gives each VM a /30 using a persistent network slot. Only direct and migration modes publish an SSH port. Both drivers keep new inbound SSH connections closed during boot and key synchronization. In those two modes they forward SSH when the fleet has approved keys. A private management key and pinned guest host key let the controller wait for cloud-init, update the fleet allowlist, and shut down the guest. Restart and stopped resize preserve the disk. The public gateway, DNS, TLS and login policy are shared across providers.

Host runtime records, disk images and management keys live under `/var/lib/one-vmm`. Back these up together with One's database. On boot the controller starts the guests whose desired state is running. To inspect a guest startup error use `journalctl -u one-firecracker@NAME` or `journalctl -u one-qemu@NAME`. The host runs the kernel pinned at image preparation. Updating a kernel package inside the guest alone does not change the host's direct-boot selection. [Ubuntu image release](https://cloud-images.ubuntu.com/releases/noble/release-20261017/) · [Firecracker jailer](https://github.com/firecracker-microvm/firecracker/blob/v1.18.0/docs/jailer.md) · [QEMU direct Linux boot](https://www.qemu.org/docs/master/system/linuxboot.html)

## Hostname SSH

The VM runtimes implement `provider.HostEnrollment`. VZ verifies a per-machine proof from the seed disk against the Ed25519 SSH handshake before signing the host key. A guest-local IPv4 alias lets One reach the app through a private management connection. Incus checks `user.one.id` before reading the public host key or installing the signed certificate through its guest agent. Bundled TAP drivers advertise `host_enrollment` through `capabilities`, read the pinned provisioning key through `host_key` and install the public certificate through `host_certificate` over their private management connection. A private network has an IPv4 address, an empty SSH host and port zero. TAP reservations persist `slot` as a one-based index. Generic v1 packages retain direct mode. See [SSH operations](SSH.md).

## Prebooted guests

The four bundled VM runtimes support [`warm_pool`](DEPLOYMENT.md#faster-vm-creation). The controller reserves each spare’s identity, resources and private network in SQLite. Assigning a spare, recording its fleet name and queuing the create operation commit atomically. On recovery the controller starts only the assigned disk. The internal Linux runtime name stays fixed so resize, SSH enrollment and credential synchronization continue to address that disk.

The bundled TAP drivers advertise `warm_pool` in `capabilities`. For tunnel mode, `warm_ssh` returns the pinned host key and the path to the local management identity after verifying the pool marker and machine record. The controller opens a private SSH session before assignment. The `activate_warm` method handles direct port publication and recovery without a cached session. Incus uses its guest agent for activation. Third-party v1 packages and the simulator do not implement the warm pool.

## Add a provider without rebuilding One

On the workstation create `$ONE_PROVIDER_DIR/example/`. The default package root is `/etc/one/providers.d`. On an installed host, the CLI falls back to the active release’s `/opt/one/current/providers` directory. A package contains the following files.

```text
example/
  provider.json
  driver
  prepare.sh      # optional host setup
  firewall.sh     # optional guest networking rules
```

```json
{"version":1,"label":"Example VM runtime","resize":"stopped","plan_network":true}
```

`documentation` is an optional HTTPS URL. Resize can be `"stopped"`, `"online"`, or omitted for unsupported. Set `plan_network` only if the driver allocates endpoints before creation. Supply an executable script with a Linux shebang or native `driver-linux-amd64` and `driver-linux-arm64` files. The installer selects the target binary, transfers the package with its checksums, and installs it alongside One. A package-name collision with a bundled driver resolves to the bundled driver. Install trusted packages only. Hooks and the driver run with the controller's host privileges.

```sh
export ONE_PROVIDER_DIR="$HOME/.config/one/providers.d"
one providers
one up dev --host root@YOUR_SERVER_IP --domain one.xyz --provider example
```

### Executable protocol v1

An inventory entry may return `access_pending: true` when a running guest needs its allowlist reapplied. This also covers a guest restarted by its runtime between controller polls.

One starts the executable for each call. Read one JSON request from stdin, write one JSON response to stdout, then exit. Send diagnostics to stderr and exit nonzero on failure. One cancels the process group on Linux when the request context ends. One accepts up to 8 MiB of response JSON. Persist runtime state across process invocations. The common request fields are `version`, `provider`, `method`, `data_dir`, and `public_ip`. See the [wire types](../provider/executable.go) and [machine types](../provider/provider.go).

| Method | Additional input | Response `result` |
| --- | --- | --- |
| `capacity` | None | `{"total":{"cpu":8,"memory_mib":32768,"disk_gib":500},"free_disk_gib":410}` |
| `inventory` | None | Array of machines with `state`, or `[]` for a verified empty fleet |
| `plan_network` (optional) | `reserved` array, omitted when empty | `{"ip":"10.1.0.2","ssh_host":"203.0.113.5","ssh_port":2201}` |
| `apply` | `change` containing the machine fields, `action`, `operation_id` and first-boot `cloud_init` on create | Current network, or `{}` on delete |
| `sync_keys` | `machine` and `keys`, including `[]` for full revocation | `{}` |

A machine has `id`, `name`, `resources`, and `network`. Each response wraps the result with its protocol version, for example `{"version":1,"result":[]}` for empty inventory. Partial or failed inventory must exit nonzero so One can retain the previous fleet view. The lifecycle and ownership rules below apply to executable and Go implementations alike.

The bundled Linux drivers also accept `sync_egress` with `machine` and `egress` (machine ID, revision, and the complete list of hostname, public CA, and placeholder entries). An entry’s optional `guest_env` names the SSH environment variable for its placeholder. Drivers reconcile the complete manifest, including renamed and removed variables. They check the runtime ID before applying it. The controller keeps upstream credentials and TLS leaf keys on the host. See [outbound credentials](EGRESS.md).

## Go interface and lifecycle semantics

Create a Go package that implements `metalfleet/provider.Driver`. The package depends only on the Go standard library. The [contract](../provider/provider.go) defines the units, actions, and endpoint types. One owns desired state, operation scheduling, account authentication, app visibility, DNS, and TLS.

| Method | Driver responsibility |
| --- | --- |
| `Capacity` | Return total vCPUs, RAM in MiB, disk in GiB, and currently available physical disk in GiB. One subtracts reservations and tracks allocations. |
| `Inventory` | Return a complete snapshot of the instances this driver manages for this installation. Include the One machine ID, name, actual resources, state, and network. Return an error if inventory is incomplete. An empty successful snapshot means every managed instance is absent. |
| `Apply` | Carry out create, start, stop, restart, resize, or delete. Wait for guest readiness on boot. Return the current network on success. A repeated delete of an absent machine succeeds. |
| `SyncKeys` | Replace the fleet user's complete authorized key set. An empty list revokes access. One retries failures and supplies changes for stopped machines on their next managed start. |

`Change.Machine.ID` is the durable identity of the VM. Attach it to the provider's instance and disk, or keep a durable lookup to the provider's native identifier. Only operate on resources owned by this installation and identity. A name collision must fail. `Change.OperationID` stays the same when One replays an interrupted operation. A replay can arrive after an external API call succeeded and before One recorded the result. Discover and reuse the instance and disk. Make multi-step changes resumable, particularly restart and resize.

On create, One supplies cloud-init user data to set up the `fleet` login and the welcome page. A driver must deliver that configuration or provision equivalent guest behavior. Once the driver returns the guest address, One verifies the welcome page from the gateway. Honor cancellation and retain enough state for a subsequent retry.

Return a gateway-reachable guest IPv4 in `Network.IP` and a workstation-reachable IPv4 and port in `SSHHost` and `SSHPort`. One proxies HTTP to the guest on the port the owner selects. Each VM can have its own SSH address. Drivers that learn IPs at boot return them from `Apply`. Drivers that select addresses in advance can also implement `provider.NetworkPlanner`. Its input includes all persisted reservations, including queued and stopped machines. Planning must be side-effect-free because the queue transaction can still fail.

## Compile a Go driver into One

Add one entry to the compiled-in map in [providers.go](../internal/one/providers.go). A provider package can expose a constructor suited to its runtime. The registry adapts that constructor to One.

```go
"example": {
    Label:  "Example",
    Resize: provider.ResizeStopped,
    Open: func(c Config, _ *Store) (provider.Driver, error) {
        return example.New(c.PublicIP)
    },
    Prepare:  installer.ExamplePrepare,
    Firewall: installer.ExampleFirewall,
},
```

The names above stand for your provider and its embedded assets. The label, optional documentation URL, and resize mode are exposed by `GET /api/v1/host`. Set `ResizeUnsupported`, `ResizeStopped`, or `ResizeOnline`. One uses this value for admission and dashboard controls. Disk shrink is unsupported across all providers.

For a remotely installable provider, embed an idempotent `Prepare` shell script. It runs as root on the selected Linux host, in the installation staging directory containing `config.json`. Check runtime prerequisites before changing the host. Set up packages, disks, networking, and guest egress. An empty, non-nil script is sufficient when the host needs no preparation. Omitting `Prepare` marks the driver local-only.

An optional `Firewall` script runs after nftables is installed. It can configure guest-specific UFW rules, write nftables input rules to `/etc/one/provider-input.nft` and table-level chains to `/etc/one/provider-chains.nft`, and install a systemd dependency drop-in for `one.service`. The common installer owns the gateway, DNS, and management-port isolation. Incus's [firewall hook](../installer/incus-firewall.sh) is a working example. Build both the workstation CLI and the Linux release bundle with the new entry.

## Verify the implementation

Use the [shared lifecycle suite](../provider/providertest/lifecycle.go) with an isolated driver fixture. It creates, inspects, stops, resizes, starts, restarts, and deletes a disposable machine, including replaying operations. The [built-in driver tests](../internal/one/provider_test.go) show both a preallocated and a runtime-assigned network. Add driver-specific checks for key revocation, owner identity mismatches, interrupted operations, and guest readiness.

```sh
go test -race ./...
make release
```

The Incus contract tests substitute a local process fixture for the Incus daemon. Validate real boot, SSH, disk persistence, networking, and reboot on a disposable supported host using the [acceptance procedure](ACCEPTANCE.md).
