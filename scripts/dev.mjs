import { spawn } from "node:child_process";
import { once } from "node:events";
import { createServer } from "node:net";
import { mkdir, readFile, writeFile } from "node:fs/promises";
import { dirname, resolve } from "node:path";
import { fileURLToPath } from "node:url";

const root = resolve(dirname(fileURLToPath(import.meta.url)), "..");
const port = Number(process.env.ONE_PORT || 7080);
const uiPort = Number(process.env.ONE_DEV_PORT || 3001);
const managementPort = Number(process.env.ONE_DEV_MANAGEMENT_PORT || 0);
const providerFile = resolve(root, ".one/dev-provider");
let provider = process.env.ONE_DEV_PROVIDER;
if (!provider) {
  try {
    provider = (await readFile(providerFile, "utf8")).trim();
  } catch (error) {
    if (error.code !== "ENOENT") throw error;
    provider = "demo";
  }
}
if (!["demo", "firecracker"].includes(provider))
  throw Error("ONE_DEV_PROVIDER must be demo or firecracker.");
const firecracker = resolve(root, "scripts/dev-firecracker.sh");
const children = new Set();
let stopping = false;
if (
  !Number.isInteger(port) ||
  port < 1024 ||
  port > 65535 ||
  !Number.isInteger(uiPort) ||
  uiPort < 1024 ||
  uiPort > 65535 ||
  port === uiPort
)
  throw Error(
    "Set distinct ONE_PORT and ONE_DEV_PORT values between 1024 and 65535.",
  );
async function available(value) {
  const server = createServer();
  await new Promise((ok, fail) => {
    server.once("error", () =>
      fail(
        Error(
          `Port ${value} is in use. Stop the existing One process or choose another port.`,
        ),
      ),
    );
    server.listen(value, "127.0.0.1", ok);
  });
  await new Promise((ok) => server.close(ok));
}
function start(command, args, cwd = root, persistent = false) {
  const child = spawn(command, args, {
    cwd,
    stdio: "inherit",
    env: process.env,
  });
  children.add(child);
  child.once("exit", (code) => {
    children.delete(child);
    if (!stopping && (persistent || (code !== null && code !== 0))) {
      if (code) console.error(`${command} exited with ${code}`);
      void stop(code || 0);
    }
  });
  child.once("error", (error) => {
    console.error(error.message);
    void stop(1);
  });
  return child;
}
async function run(command, args) {
  const [code] = await once(start(command, args), "exit");
  if (code !== 0 || stopping) throw Error(`${command} did not finish successfully`);
}
async function stop(code = 0) {
  if (stopping) return;
  stopping = true;
  const active = [...children];
  const exited = active.map((child) => once(child, "exit").catch(() => {}));
  active.forEach((child) => child.kill("SIGTERM"));
  const timer = setTimeout(
    () => active.forEach((child) => child.kill("SIGKILL")),
    5000,
  );
  timer.unref();
  await Promise.all(exited);
  clearTimeout(timer);
  process.exitCode = code;
}
process.on("SIGINT", () => void stop());
process.on("SIGTERM", () => void stop());
async function ready(url, child) {
  const deadline = Date.now() + 120000;
  while (Date.now() < deadline) {
    if (stopping || child.exitCode !== null)
      throw Error("Development server exited during startup");
    try {
      const response = await fetch(url, { signal: AbortSignal.timeout(2000) });
      const ok = response.ok;
      await response.body?.cancel();
      if (ok) return;
    } catch {}
    await new Promise((ok) => setTimeout(ok, 250));
  }
  throw Error(`Timed out waiting for ${url}`);
}
try {
  if (process.env.ONE_DEV_MANAGEMENT_PORT) {
    if (String(managementPort) !== process.env.ONE_DEV_MANAGEMENT_PORT ||
        !Number.isInteger(managementPort) || managementPort < 1024 ||
        managementPort > 65535 || [port, uiPort].includes(managementPort))
      throw Error("Choose a distinct ONE_DEV_MANAGEMENT_PORT between 1024 and 65535.");
    await available(managementPort);
  }
  await available(port);
  await available(uiPort);
  await mkdir(resolve(root, "dist"), { recursive: true });
  await run("go", ["build", "-o", "dist/one-dev", "./cmd/one"]);
  await run(process.execPath, [resolve(root, "scripts/install-local.mjs"), "dist/one-dev"]);
  if (provider === "firecracker") {
    await run("sh", [
      firecracker, "prepare", String(port), String(uiPort),
      process.env.ONE_DEV_LOGIN === "0" ? "0" : "1",
    ]);
  }
  const next = start(
    process.execPath,
    [
      resolve(root, "web/node_modules/next/dist/bin/next"),
      "dev",
      "--hostname",
      "127.0.0.1",
      "--port",
      String(uiPort),
    ],
    resolve(root, "web"),
    true,
  );
  await ready(`http://127.0.0.1:${uiPort}/`, next);
  const backend = provider === "firecracker"
    ? start("sh", [firecracker, "tunnel", String(port), String(uiPort)], root, true)
    : start(resolve(root, "dist/one-dev"), [
        "serve", "--demo",
        "--listen", `127.0.0.1:${port}`,
        "--data", process.env.ONE_DATA_DIR || ".one",
        "--dev-ui", `http://127.0.0.1:${uiPort}`,
        ...(managementPort ? ["--management-ssh", `127.0.0.1:${managementPort}`] : []),
        ...(process.env.ONE_DEV_LOGIN === "0" ? [] : ["--dev-login"]),
      ], root, true);
  await ready(`http://127.0.0.1:${port}/api/v1/session`, backend);
  if (provider === "firecracker") {
    await run("sh", [firecracker, "login", String(port)]);
    await writeFile(providerFile, "firecracker\n", { mode: 0o600 });
    if (process.env.ONE_DEV_LOGIN === "0") {
      const session = await fetch(`http://127.0.0.1:${port}/api/v1/session`).then(response => response.json());
      if (session.needs_setup) {
        console.log("Open this private URL to claim the local dashboard:");
        await run("sh", [firecracker, "claim"]);
      }
    }
    console.log("Firecracker is ready. CLI profile: .one/firecracker/profile.json");
  }
  if (managementPort) console.log(`Management SSH: ssh -p ${managementPort} 127.0.0.1`);
  console.log(
    `\nOne developer view: http://127.0.0.1:${port}\nNext.js Fast Refresh is connected to the Go API. Ctrl+C closes the preview.\n`,
  );
} catch (error) {
  console.error(error.message);
  await stop(1);
}
