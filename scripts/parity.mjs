import { spawnSync } from "node:child_process";
import { mkdir, writeFile } from "node:fs/promises";
// Freeze this list before the first implementation round. Each contract counts
// once, irrespective of its internal assertions. Missing/skipped tests fail.
const contracts = [
  "TestSetupAndPrivateAppHandoff",
  "TestFleetAccessRegistrationRevocationAndRetry",
  "TestCLIIntegration",
  "TestDeviceBrowserApproval",
  "TestDeviceApprovalRequiresOwner",
  "TestDeviceSingleUseAndExpiry",
  "TestDeviceDenialGrantsNothing",
  "TestDeviceKeyRevocationRevokesCLI",
];
const result = spawnSync(
  "go",
  [
    "test",
    "-count=1",
    "-json",
    "./internal/one",
    "-run",
    `^(${contracts.join("|")})$`,
  ],
  { encoding: "utf8" },
);
const outcomes = new Map();
for (const line of (result.stdout || "").split("\n")) {
  if (!line) continue;
  try {
    const item = JSON.parse(line);
    if (
      contracts.includes(item.Test) &&
      ["pass", "fail", "skip"].includes(item.Action)
    )
      outcomes.set(item.Test, item.Action);
  } catch {}
}
const passed = contracts.filter((name) => outcomes.get(name) === "pass").length;
const report = {
  scope: "Single-owner authentication contracts; not full VM/platform parity",
  passed,
  total: contracts.length,
  contracts: contracts.map((name) => ({
    name,
    result: outcomes.get(name) || "missing",
  })),
};
await mkdir("dist", { recursive: true });
await writeFile(
  "dist/parity-results.json",
  JSON.stringify(report, null, 2) + "\n",
);
console.log(
  `${passed}/${contracts.length} single-owner authentication contracts passed`,
);
for (const row of report.contracts)
  console.log(`${row.result.padEnd(7)} ${row.name}`);
if (result.error) console.error(result.error.message);
if (result.status !== 0) console.error((result.stderr || "").trim());
process.exitCode = passed === contracts.length && result.status === 0 ? 0 : 1;
