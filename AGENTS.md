# Local development workflow

The user wants the locally installed One CLI kept current with changes.

- After completing changes in this repository, run `make install` to rebuild and install the native CLI in `~/.local/bin/one` (or `ONE_BIN_DIR` when set). Do this after the appropriate checks pass.
- Keep the live development instance current too: restart `make dev` when Go backend behavior changes. UI changes use Next.js Fast Refresh.
- Use development mode for the user's preview; do not replace it with a production build.
- Do not modify unrelated apps or processes on other ports. One's default development ports are 7080 (Go API/proxy) and 3001 (Next.js).

# Console design

- Follow the [global design rules](docs/DESIGN_SYSTEM.md#compact-layouts). Keep layouts compact and symmetrical. Align related controls, match their sizes, and check for unused space and orphaned components at desktop and mobile widths.
