import { chmod, copyFile, mkdir, mkdtemp, rename, rm } from "node:fs/promises";
import { homedir } from "node:os";
import { dirname, join, resolve } from "node:path";
import { fileURLToPath } from "node:url";

const root = resolve(dirname(fileURLToPath(import.meta.url)), "..");
const source = resolve(root, process.argv[2] || "dist/one");
const binDir = resolve(
  process.env.ONE_BIN_DIR || join(homedir(), ".local", "bin"),
);
await mkdir(binDir, { recursive: true });
const temporary = await mkdtemp(join(binDir, ".one-install-"));
try {
  const binary = join(temporary, "one");
  await copyFile(source, binary);
  await chmod(binary, 0o755);
  await rename(binary, join(binDir, "one"));
  console.log(`Installed One CLI: ${join(binDir, "one")}`);
} finally {
  await rm(temporary, { recursive: true, force: true });
}
