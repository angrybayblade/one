# Local development

Requires Go 1.26+ and Node.js 24+ with npm.

```sh
npm ci --prefix web
make dev
```

Open **http://127.0.0.1:7080**. Opening or reloading the dashboard signs your browser in automatically. The development session expires when the server stops. To exercise owner setup, sign-in, and sign-out, start with `ONE_DEV_LOGIN=0 make dev`.

The console pages are `/machines/`, `/network/`, `/activity/`, and `/settings/`. On `/machines/playground/`, use the **Access** panel to set the app’s guest port and visibility. The same settings are available in the fleet view at `/network/?machine=playground`. The design showroom has dedicated pages under `/design/foundation/`, `/design/components/`, and `/design/composition/`.

The Go backend serves the API and proxies the UI and Fast Refresh websocket to Next.js on loopback port 3001. Editing UI files updates the browser live. Restart `make dev` after backend edits. Ctrl+C stops both processes. Stop any existing `one serve --demo` instance on 7080 before starting. `ONE_PORT`, `ONE_DEV_PORT`, and `ONE_DATA_DIR` override the ports and state directory.

For a compiled preview, use `make demo`; installed servers continue serving the static export. Both modes use `.one/` by default.

`make install` builds and installs the current native CLI to `~/.local/bin/one` without building the dashboard. `make dev`, `make build`, and `make release` also refresh the local CLI. Set `ONE_BIN_DIR` to use another install directory; ensure it is on PATH. The local install replaces the executable atomically and preserves your profile and state.

With the regular login flow, open the printed claim URL, create a password, enroll a passkey or authenticator app, and save the recovery codes. The local browser uses `one.localhost` for passkeys. Existing IP-based CLI profiles still work. For the local Firecracker host, run `sh scripts/dev-firecracker.sh claim` to print a fresh URL before enrollment. Demo state persists in `.one/`. The demo simulates VM runtime, networking, and DNS and uses the same API, SQLite store, admission checks, and operation queue as the installed version.

To try the CLI, sign in to the dashboard and approve your computer when the browser opens.

```sh
one login --endpoint http://127.0.0.1:7080
one up dev
one open dev
```

In the demo, the browser opens `http://dev.localhost:7080` and follows the same owner sign-in flow as a private app. This page shows the simulated route and guest port. On bare metal the VM serves the page itself.

## Run real Firecracker guests on a Mac

On a Mac with nested virtualization (M3 or newer, macOS 15+), install Lima and start the Firecracker development host from the repository root.

```sh
brew install lima
make dev-firecracker
```

The local Firecracker preview prepares one default-sized VM in the background. Run `ONE_PROFILE="$PWD/.one/firecracker/profile.json" one host status --json` to check `capacity.warm_pool.ready`. The spare reserves one vCPU, 1 GiB of RAM and 10 GiB of disk. Set `ONE_DEV_WARM_POOL_SIZE=0 make dev` to reclaim that capacity, or set another size that fits the host.

The first run downloads Debian, Firecracker, and the Ubuntu guest image. The dedicated Linux host has 4 vCPUs, 8 GiB of memory, and a 64 GiB sparse disk. The dashboard runs at **http://127.0.0.1:7080** with Next.js Fast Refresh. Create a machine there, or use the project’s CLI profile from another terminal.

```sh
export ONE_PROFILE="$PWD/.one/firecracker/profile.json"
one up playground
one ssh playground
one open playground
```

One generates a dedicated development SSH key on this Mac and registers its public key with the local fleet. Guest apps use local HTTP at `http://<name>.localhost:7080`. The private-app login still applies. Public DNS and certificate issuance require testing on a deployed host.

### Connect after a local SSH migration

The launcher preserves the Firecracker host's SSH mode across restarts. In tunnel mode, keep `make dev` running. One sends SSH traffic through the existing Lima SSH forward on loopback to the isolated gateway. The guest has no published SSH port. Deployed fleets still use HTTPS and WSS.

From the repository root, use the enrolled development profile. The first command below selects it for this shell. The OpenSSH command uses One's managed file directly.

```sh
export ONE_PROFILE="$PWD/.one/firecracker/profile.json"
one ssh playground
ssh -F ~/.ssh/one/localhost.conf playground.localhost
```

To use `ssh playground.localhost` without `-F`, run `one ssh-config install` with that profile. This adds an Include for One's local fleet to your SSH config. If the device needs enrollment, run `one login --endpoint http://127.0.0.1:7080 --key "$PWD/.one/firecracker/id_ed25519.pub"` and approve the request in the dashboard.

After the first successful start, `make dev` resumes this provider. Ctrl+C closes the preview. `make dev-firecracker-stop` shuts down the Linux host and retains its disks under `${XDG_DATA_HOME:-$HOME/.local/share}/one/dev-lima`. Run `ONE_DEV_PROVIDER=demo make dev` for a simulated session.

## User-facing documentation

The public guides at `/docs/` are built from `web/app/docs/`. Keep each onboarding step focused on one outcome. Define unfamiliar terms on first use, explain where example values come from, and label commands with the computer and shell that run them. Give a visible success check and a specific recovery action.

Link to a reference topic at the point where the reader needs a decision or prerequisite. Document how to configure, verify and troubleshoot each supported option there, then link back to the relevant onboarding step. Keep install examples in the README and deployment guide usable before the console is available. Verify changes against the installer and provider drivers, and verify vendor dashboard instructions against their documentation.

## Design showroom

One's approved design system is **v1.0.3**, shared by the main app and **http://127.0.0.1:7080/design/**. Silver is the default, with Mixed and Graphite selectable under **Settings → Appearance**. Appearance is saved in the browser. The approved system uses themed chrome, evenly lit brushed steel, 32 px controls, stronger typography, subtle row highlights, and component-attached textures with no cursor spotlight. The logo is shared with the SVG/ICO favicon and Apple touch icon.

Shared tokens, buttons, theme handling, and the WebGL renderer live in `web/design-system/`. The showroom's material adjustments stay local and do not change the approved console baseline. See the [locked design-system reference](DESIGN_SYSTEM.md) before changing visual conventions.

## Build and test

```sh
make build
make test
npm run test:e2e --prefix web
```

The browser suite uses an isolated temporary demo server. It uses local Google Chrome on macOS when present; elsewhere run `cd web && npx playwright install chromium`, or set `PLAYWRIGHT_CHROMIUM_EXECUTABLE`. Desktop and mobile screenshots are written to `dist/`.

The Go suite covers the legacy installer, lifecycle and admission, crash recovery, Incus command construction and cloud-init readiness, DNS API idempotence/conflicts, private-app authentication, route isolation, token revocation, and the CLI. The browser suite covers setup through deletion, resizing, route visibility, tokens, history, and mobile overflow. Caddy configuration can be validated with its official container image.

The browser suite uses simulated guests. Use the [real-host acceptance procedure](ACCEPTANCE.md) to verify guest boot, public DNS, certificate issuance and renewal, and recovery after reboot on your host.

See [architecture and API](ARCHITECTURE.md). The original loopback installer remains available through `go run .`; it is retained for compatibility and its regression fixtures. One's supported entry point is `cmd/one`.
