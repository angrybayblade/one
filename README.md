# One

One turns a Linux server or Apple silicon Mac into a personal VM host. Run `one up dev` to create a persistent machine, `one ssh dev` to connect, and `one open dev` to open its web app. The Next.js console manages the same fleet, including CPU, memory, disk, and who can reach each app.

This is a single-owner proof of concept inspired by exe.dev. Each installation manages one host with Incus, Firecracker, QEMU/KVM, Apple Virtualization through Lima, or a compatible executable provider. Linux installations can manage Cloudflare DNS. Mac installations use your existing DNS and a private CA. Both serve HTTPS through Caddy. Apps start private.

Release `0.1.0` includes encrypted outbound credentials and automatic migration of existing grants. Back up the fleet encryption key separately when upgrading. Run `one version` to check the installed CLI. [Credential storage and recovery](docs/EGRESS.md#credential-storage-and-recovery) · [Next release cycle](PLAN.md#next-release-cycle)

## Get started

Choose the guide that matches what you want to try.

| I want to… | Start here |
| --- | --- |
| Explore the console and CLI on my computer | [Start the local demo](#try-it-locally). A simulated machine can serve a demo page. |
| Host a private fleet on my Mac | [Deploy natively on macOS](docs/MACOS.md) with Apple Virtualization and private DNS. |
| Develop with Firecracker on my Mac | [Start the Firecracker development host](docs/DEVELOPMENT.md#run-real-firecracker-guests-on-a-mac). Requires an M3 or newer Mac with macOS 15+. |
| Run my own fleet with public DNS and private HTTPS apps | [Check my Linux server and install One](docs/DEPLOYMENT.md#host-compatibility). |

Once One is running, open **One documentation** in the console footer, or **Setup and sign-in guides** on the sign-in page. The guides are available before owner setup at `/docs/` on your dashboard. Each step has a command or console action, its expected result, and troubleshooting. [Open local guides](http://127.0.0.1:7080/docs/)

On first install, open the private owner claim link printed by `one up`. Set a password, enroll an authenticator app or passkey, and save the single-use recovery codes. [Owner setup](docs/DEPLOYMENT.md) · [Incremental updates and rollback](docs/UPDATES.md)

## Connect to an existing host

**With OpenSSH** — If your operator enabled [SSH management](docs/SSH.md#manage-machines-with-openssh), open **Settings → SSH access → Add device** to find the command and host key fingerprint. For a dedicated listener on port 22, run the following command.

```sh
ssh one.personal
```

Approve your key in the browser, then try `help`, `ls` and `up playground`. After approval, `ssh one.personal ls` works too. These commands manage VMs. For a guest shell, use the CLI below.

**With the CLI** — Once a signed GitHub release is published, run these commands against a trusted One dashboard that serves the installer. Replace `one.personal` with your dashboard hostname.

```sh
curl -qfsSL --proto '=https' --proto-redir '=https' https://one.personal/install.sh | sh
one login one.personal
one ssh playground
```

The [installer](installer/cli.sh) supports Apple silicon and Linux amd64/arm64. It needs curl, gzip, OpenSSL 3 or later (on macOS, `brew install openssl@3`), and on Linux either jq or Python 3. It verifies the signed release index and binary checksum, installs into `~/.local/bin` by default, and saves the release public key for `one update --self`. Add that directory to your PATH. Existing installations are left in place.

The script itself runs with your user permissions. Use a trusted HTTPS source. For a private CA, trust it first or download the script with `curl --cacert /path/to/verified-root.crt`. You can also [inspect the script from the source repository](https://github.com/angrybayblade/one/blob/main/installer/cli.sh) before running it. See [release verification](docs/UPDATES.md#roll-out-a-published-release).

## Try it locally

Install Go 1.26 or later, Node.js 24 or later with npm, and Make. From a terminal run the following.

```sh
git clone https://github.com/angrybayblade/one.git
cd one
npm ci --prefix web
make dev
```

Open the [local console](http://127.0.0.1:7080). A fresh checkout starts a simulated fleet and signs you into the loopback developer session. Create a machine in the browser, then open its detail page to configure resources and app access. UI edits appear through Next.js Fast Refresh.

`make dev` also installs the CLI in `~/.local/bin`. In a second terminal **at the repository root**, select a separate demo profile, approve your device in the browser and create a demo machine.

```sh
export PATH="$HOME/.local/bin:$PATH"
export ONE_PROFILE="$PWD/.one/demo-profile.json"
one login --endpoint http://127.0.0.1:7080
one up dev
one open dev
```

To run real Firecracker guests locally on a compatible Mac, follow the [development guide](docs/DEVELOPMENT.md#run-real-firecracker-guests-on-a-mac).

## Deploy on your server

Start with an existing Debian 13 or Ubuntu 24.04 LTS host, KVM, SSH access with root or passwordless sudo, and a public IPv4 assigned to the host. Use a domain you control in Cloudflare. The setup guide shows how to verify SSH and firewall access, choose the DNS suffix, create the scoped DNS token, and load it on your workstation. [Host and firewall requirements](docs/DEPLOYMENT.md#host-compatibility) · [Create and load the Cloudflare token](docs/DEPLOYMENT.md#authorize-dns-changes-in-cloudflare)

From the repository root, substitute your SSH destination and DNS suffix in this example. One installs Incus to run the VMs and manage their disks and private network on that host. [Runtime alternatives](docs/VM_PROVIDERS.md)

```sh
make release
./dist/one up dev --host root@YOUR_SERVER_IP --domain vm.example.com
```

With that suffix, the dashboard is at `https://one.vm.example.com` and the first app is at `https://dev.vm.example.com`. One creates the dashboard and wildcard DNS records, configures TLS, and saves a workstation profile. Approve your SSH public key and accept the SSH configuration prompt to run `ssh dev.vm.example.com`. See [hostname SSH, migration and recovery](docs/SSH.md).

## Work with machines

```sh
one up sandbox --cpu 2 --memory 4GiB --disk 30GiB
one list
one ssh sandbox
```

A new guest serves a welcome page on port 18080. To serve your own app, start it listening on the guest network interface, then point the route at its port from your workstation.

```sh
one share sandbox --port 8000 --visibility private
one open sandbox
```

Choose `public` to allow anonymous access or `disabled` to close the app route. In the console, the **Access** panel on the machine page offers the same settings.

Stop a machine before resizing it. Disk size can grow, and omitted resource flags keep their current values.

```sh
one stop sandbox
one resize sandbox --memory 8GiB
one start sandbox
one show sandbox
```

## Documentation

| Guide | What it covers |
| --- | --- |
| [Deployment](docs/DEPLOYMENT.md) | Bare-metal and VPC host requirements, first install, device enrollment, and recovery |
| [Development](docs/DEVELOPMENT.md) | Live dashboard, simulated and Firecracker guests, builds, and tests |
| [Outbound credentials](docs/EGRESS.md) | Share a host-stored GitHub, Doppler, or API credential across selected VMs for one API hostname, and rotate the token once |
| [Architecture and API](docs/ARCHITECTURE.md) | Controller, operation queue, access, networking, and HTTP endpoints |
| [VM provider contract](docs/VM_PROVIDERS.md) | Implementing and installing a runtime driver |
| [DNS providers](docs/DNS_PROVIDERS.md) | Selecting a DNS provider, rotating its credential, and adding an adapter |
| [Real-host acceptance](docs/ACCEPTANCE.md) | Verifying DNS, TLS, guest isolation, persistence, and reboot behavior on your infrastructure |
| [Design system](docs/DESIGN_SYSTEM.md) | Shared dashboard components, materials, and themes |

Licensed under [Apache 2.0](LICENSE).
