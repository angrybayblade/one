# Incremental updates and rollback

Update one host at a time. Start with a low-risk host, check the dashboard, VM inventory and an SSH login, then promote the same version to the next host. There is no fleet-wide scheduler or background upgrade.

## Before you start

- Use a workstation CLI with `one update` support. In a source checkout, run `make install`.
- Target an installer-managed `pool-v1` deployment. Supported hosts are Apple silicon Macs with VZ and Linux amd64 or arm64 hosts with Incus, Firecracker or QEMU. Use the same SSH account as installation. Linux needs root or noninteractive sudo. SSH host keys must already be trusted.
- Choose `--config fleet.json` to check the configured endpoint, provider and SSH mode against the host. Alternatively, pass an SSH destination with `--host personal-mb`. With neither flag the CLI uses the deployment host in your profile. Empty selectors are rejected. When `ONE_ENDPOINT` is set, use an explicit host or config to prevent a deployment to the wrong fleet. A login-only profile may lack an SSH destination.
- Keep a current backup of fleet state, keys and disks. Choose an idle window and finish machine operations, tunneled SSH sessions and SSH management sessions. The controller restarts briefly. Older controllers cannot block new requests during the first switch.

## Try a local build

Build once in a separate checkout if a Next.js dev server is running. `make release` reinstalls web dependencies and installs a native workstation CLI. Select the extracted bundle for the **server** platform. Rebuild older bundles to include `one-manifest.json`. Only use `--bundle` for trusted builds. It bypasses published release signature and version checks. A deployment file's installer bundle is ignored.

```sh
make release
one update --config fleet.json --bundle dist/one-darwin-arm64 --check
one update --config fleet.json --bundle dist/one-darwin-arm64
```

Linux bundles are `dist/one-linux-amd64` and `dist/one-linux-arm64`. No VM name, DNS token, key registration or owner setup is needed. The command leaves the workstation profile alone.

## Roll out a published release

Obtain the maintainer's PEM Ed25519 public key via a separate trusted channel. Set `ONE_RELEASE_PUBLIC_KEY` to its path or install it at `one/release.pub` under the OS user configuration directory. This defaults to `~/Library/Application Support` on macOS and `~/.config` on Linux.

```sh
export ONE_RELEASE_PUBLIC_KEY="$HOME/.config/one/release.pub"
one update --host personal-mb --check
# Pin the verified version from the preview. 0.2.0 is an example.
one update --host personal-mb --version 0.2.0
one update --host personal-mb --version 0.2.0 --check
# After checking this host, repeat on the next host.
one update --host homelab --version 0.2.0 --check
one update --host homelab --version 0.2.0
```

Without `--version` or `--bundle`, One resolves the latest GitHub release on each invocation. It verifies the signed index, rejects older published versions and checks the platform archive's SHA-256 digest. Published previews and unchanged installations fetch only the signed index and its signature. For changed servers, One streams the archive to a temporary file, verifies its digest, then verifies the file list, member hashes and referenced dashboard scripts and styles. Local previews validate the local files. Only changed files and verification metadata travel over SSH. A preview reports the uncompressed changed bytes and obsolete files without modifying the installation. It cannot guarantee the host will be idle or healthy at activation.

Update the workstation separately with `one update --self --check` and `one update --self`. Published self-updates fetch a separate compressed executable, check its size and digest, and verify the deployment protocol, version, dashboard build and runtime identity before replacing the CLI. The updater locks the installed file, checks for concurrent changes and preserves owner, group and permission bits. Use the original installer for a package-managed, shared-writable or privileged executable.

For local development only, `one update --self --bundle dist/one-darwin-arm64 --allow-unsigned` explicitly trusts a local CLI. This runs code from that bundle and permits a downgrade. Never use this option on an untrusted download.

## Activation and recovery

One takes the installer lock, rechecks the plan, stages a separate release from the current files and patch, removes obsolete dashboard files from the staged copy and verifies all hashes. An identical installation needs no restart. The patch covers the controller, dashboard and bundled Firecracker or QEMU driver files. Use [the installer](DEPLOYMENT.md) for host configuration, service definitions, proxy, firewall, DNS, dependencies and image changes. Guest disks and credentials are outside the patch.

Before switching, One checks current health and waits for active operations and tunnel connections to clear. Controllers with update support also hold a shared file lock for in-flight API writes, tunnel sessions, SSH management sessions and warm-pool work. Older hosts lack this lock during the first update. Updated controllers temporarily reject new API writes and SSH tunnel admissions and pause new spare creation. If the host stays busy, retry later. One switches the current symlink, restarts the controller and restarts the tunnel gateway when its runtime changed or the previous build has no runtime fingerprint. It verifies HTTPS, the served dashboard and the gateway-to-controller connection where applicable. A failed activation attempts to restore and recheck the previous release.

```sh
one rollback --config fleet.json --check
one rollback --config fleet.json
```

Rollback uses the previous release retained on that host and needs no download. It verifies the retained target and configuration before executing the target. A damaged active executable or stopped gateway does not need to run for rollback inspection. It restores software only. It cannot undo database migrations, key rotation or guest changes. Releases requiring incompatible state or host changes need a separate migration. After a healthy update One keeps the active and preceding incremental releases and preserves installer-created directories.

If an update is interrupted, run the two rollback commands above. The updater saves the recovery target and hashes in `update.hold` under the data directory, before switching. New writes stay paused until recovery succeeds. The OS releases process locks on exit. One reclaims its stale update marker under lock and uses the journal to restore an interrupted update or finish an interrupted rollback. Leave the journal in place. If verification fails, check the current link, retained files, configuration and service logs before retrying. An interruption before the journal was written can be retried with the original update command.

## Publishing

Maintainers must configure the GitHub `release` environment with required reviewers and tag restrictions. Store the PKCS#8 PEM Ed25519 private key in the environment secret `ONE_RELEASE_SIGNING_KEY` and distribute the corresponding public key separately. Keep the signing key out of repository and organization secrets. Protect the release tags and review the workflow before dispatch. Never commit the private key. Create a numeric `X.Y.Z` tag without a leading `v` on the reviewed commit. Dispatch **Publish One release** against that tag, for example with `gh workflow run release.yml --ref 0.2.0` for an existing example tag. The read-only build job verifies all platform bundles. The signing job requires a recorded environment approval. It retrieves only the index on a fresh runner and signs it without checking out the repository or executing build code. The publish job verifies the signed index digest, the three server archives and the three compressed CLIs before publishing them with the signature and checksums. A push to main alone does not publish or deploy anything.
