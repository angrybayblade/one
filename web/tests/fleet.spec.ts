import { test, expect } from "@playwright/test";
import { execFileSync, spawn, type ChildProcess } from "node:child_process";
import { createHmac, generateKeyPairSync } from "node:crypto";
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";

// Compute the same six-digit code as an independent authenticator app.
function authenticatorCode(secret: string, offset = 0) {
  const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZ234567";
  const bits = Array.from(secret, c => alphabet.indexOf(c).toString(2).padStart(5, "0")).join("");
  const key = Buffer.from((bits.match(/.{8}/g) ?? []).map(b => parseInt(b, 2)));
  const counter = Buffer.alloc(8);
  counter.writeBigUInt64BE(BigInt(Math.floor(Date.now() / 30_000) + offset));
  const mac = createHmac("sha1", key).update(counter).digest();
  return String((mac.readUInt32BE(mac[mac.length - 1] & 15) & 0x7fffffff) % 1_000_000).padStart(6, "0");
}

let server: ChildProcess;
let output = "";
let dir = "";
test.beforeAll(async () => {
  dir = mkdtempSync(join(tmpdir(), "one-browser-"));
  server = spawn(
    resolve("../dist/one"),
    [
      "serve",
      "--demo",
      "--listen",
      "127.0.0.1:17080",
      "--data",
      join(dir, "fleet"),
      "--assets",
      resolve("out"),
      ...(process.env.ONE_E2E_DEV_UI
        ? ["--dev-ui", process.env.ONE_E2E_DEV_UI]
        : []),
    ],
    { stdio: ["ignore", "pipe", "pipe"] },
  );
  server.stdout?.on("data", (b) => (output += b.toString()));
  server.stderr?.on("data", (b) => (output += b.toString()));
  for (let i = 0; i < 100; i++) {
    try {
      if ((await fetch("http://127.0.0.1:17080/api/v1/session")).ok) return;
    } catch {}
    await new Promise((r) => setTimeout(r, 100));
  }
  throw Error("Demo server failed to start");
});
test.afterAll(async () => {
  if (server && server.exitCode === null) {
    const exited = new Promise((r) => server.once("exit", r));
    server.kill("SIGTERM");
    await exited;
  }
  if (dir) rmSync(dir, { recursive: true, force: true });
});
test("owner can create, resize, publish, manage credentials and delete machines", async ({
  page,
}) => {
  const errors: string[] = [];
  page.on("pageerror", (e) => errors.push(e.message));
  const client = await page.context().newCDPSession(page);
  await client.send("WebAuthn.enable");
  await client.send("WebAuthn.addVirtualAuthenticator", { options: {
    protocol: "ctap2", transport: "internal", hasResidentKey: true, hasUserVerification: true,
    isUserVerified: true, automaticPresenceSimulation: true,
  } });
  const claimURL = output.match(/Owner claim URL: (http:\/\/[^\s]+)/)?.[1];
  if (!claimURL) throw Error("Missing owner claim URL");
  await page.goto(claimURL);
  await page.getByLabel("Create password").fill("one-browser-test-password");
  await expect(page).toHaveURL(/\/claim\/$/);
  await page.getByLabel("Confirm password").fill("one-browser-test-password");
  await page.getByRole("button", { name: "Continue", exact: true }).click();
  await expect(page.getByRole("heading", { name: "Set up a second factor" })).toBeVisible();
  await page.getByRole("button", { name: "Use a passkey" }).click();
  await expect(page.getByRole("heading", { name: "Save your recovery codes" })).toBeVisible();
  const recoveryCode = await page.getByRole("list", { name: "Recovery codes" }).locator("code").first().innerText();
  await page.getByRole("button", { name: "I’ve saved my codes" }).click();
  await expect(page.getByRole("heading", { name: "Machines." })).toBeVisible();
  await expect(page).toHaveURL(/\/machines\/$/);
  // Navigation remains addressable, including reload and browser history.
  await page.getByRole("link", { name: "Settings", exact: true }).click();
  await expect(page).toHaveURL(/\/settings\/$/);
  await page.getByRole("button", { name: "Set up a factor" }).click();
  await page.getByLabel("Confirm owner password").fill("one-browser-test-password");
  await page.getByRole("button", { name: "Continue", exact: true }).click();
  await expect(page.getByRole("button", { name: "Authenticator app", exact: true })).toHaveCount(0);
  await page.getByRole("button", { name: "Use a passkey" }).click();
  await page.getByRole("button", { name: "Authenticator app", exact: true }).click();
  const setupKey = await page.getByLabel("Authenticator setup key").innerText();
  await page.getByLabel("6-digit code").fill(authenticatorCode(setupKey, -1));
  await page.getByRole("button", { name: "Verify", exact: true }).click();
  await expect(page.getByRole("button", { name: "Remove authenticator app" })).toBeEnabled();
  await expect(page.getByRole("button", { name: /^Remove passkey/ })).toBeEnabled();
  await page.reload();
  await expect(page.getByRole("heading", { name: "Settings." })).toBeVisible();
  await page.goBack();
  await expect(page.getByRole("heading", { name: "Machines." })).toBeVisible();
  await page.goForward();
  await expect(page.getByRole("link", { name: "Settings", exact: true })).toHaveAttribute("aria-current", "page");
  await page.keyboard.press("/");
  await expect(page).toHaveURL(/\/machines\/$/);
  await expect(page.getByLabel("Search machines")).toBeFocused();
  await page.getByLabel("Search machines").fill("missing");
  await page.keyboard.press("Escape");
  await expect(page.getByLabel("Search machines")).toHaveValue("");
  // A failed refresh offers recovery instead of leaving an endless spinner.
  await expect(
    page.getByRole("button", { name: "Refresh fleet" }),
  ).toBeEnabled();
  await page.route("**/api/v1/host", (route) =>
    route.fulfill({
      status: 503,
      json: { error: "Host temporarily unavailable" },
    }),
  );
  await page.getByRole("button", { name: "Refresh fleet" }).click();
  await expect(page.locator(".one-app [role=alert]")).toContainText(
    "Unable to refresh your fleet",
  );
  await page.unroute("**/api/v1/host");
  await page.getByRole("button", { name: "Try again", exact: true }).click();
  await expect(
    page.getByText("Unable to refresh your fleet", { exact: false }),
  ).toHaveCount(0);
  const createTrigger = page.getByRole("button", {
    name: "Create machine",
    exact: true,
  });
  await createTrigger.click();
  const keyboardDialog = page.getByRole("dialog");
  await expect(keyboardDialog.getByLabel("Machine name")).toBeFocused();
  await keyboardDialog.getByRole("button", { name: "Close dialog" }).focus();
  await page.keyboard.press("Shift+Tab");
  await expect(
    keyboardDialog.getByRole("button", { name: "Create machine", exact: true }),
  ).toBeFocused();
  await page.keyboard.press("Tab");
  await expect(
    keyboardDialog.getByRole("button", { name: "Close dialog" }),
  ).toBeFocused();
  await expect(page.locator(".workspace-main")).toHaveAttribute("inert", "");
  await page.keyboard.press("Escape");
  await expect(keyboardDialog).toHaveCount(0);
  await expect(createTrigger).toBeFocused();
  await page
    .getByRole("button", { name: "Create machine", exact: true })
    .click();
  const dialog = page.getByRole("dialog");
  await expect(dialog.getByLabel("SSH public key")).toHaveCount(0);
  await page.screenshot({ path: resolve("../dist/one-create.png") });
  await dialog.getByLabel("Machine name").fill("dev-box");
  await dialog
    .getByRole("button", { name: "Create machine", exact: true })
    .click();
  await expect(page.getByRole("link", { name: /dev-box 10/ })).toBeVisible();
  await expect(page.getByText("running", { exact: true })).toBeVisible();
  const machineLink = page.getByRole("link", { name: /dev-box 10/ });
  await expect(machineLink).toHaveAttribute("href", "/machines/dev-box/");
  await machineLink.click();
  await expect(page).toHaveURL(/\/machines\/dev-box\/$/);
  await expect(page.getByRole("region", { name: "Machine configuration" })).toBeVisible();
  await expect(page.getByRole("region", { name: "Machine inventory" })).toHaveCount(0);
  await page.reload();
  await expect(page.getByRole("heading", { name: "dev-box.", level: 1, exact: true })).toBeVisible();
  const machineRoute = page.getByRole("form", { name: "App route for dev-box" });
  const guestPort = machineRoute.getByLabel("Guest port");
  const visibility = machineRoute.getByLabel("Visibility");
  const saveRoute = machineRoute.getByRole("button", { name: "Save route" });
  await expect(saveRoute).toBeDisabled();
  await guestPort.fill("65536");
  await expect(saveRoute).toBeDisabled();
  await guestPort.fill("3000");
  await visibility.selectOption("disabled");
  await saveRoute.click();
  await expect(page.getByText("App access is disabled", { exact: true })).toBeVisible();
  await page.reload();
  await expect(guestPort).toHaveValue("3000");
  await expect(visibility).toHaveValue("disabled");
  await visibility.selectOption("private");
  await saveRoute.click();
  await page.getByRole("link", { name: /^private app access$/i }).click();
  await expect(page).toHaveURL(/\/network\/\?machine=dev-box$/);
  await expect(page.locator(".route-row.highlight")).toContainText("dev-box");
  await expect(page.locator(".route-row.highlight").getByLabel("Guest port")).toHaveValue("3000");
  await page.goBack();
  await expect(page.getByRole("heading", { name: "dev-box.", level: 1, exact: true })).toBeVisible();
  // Follow the same cross-origin owner handoff as an installed private app.
  const callback = page.context().waitForEvent("request", req => new URL(req.url()).pathname === "/_one/callback");
  const previewOpened = page.waitForEvent("popup");
  await page.getByRole("link", { name: "Open app for dev-box" }).click();
  const preview = await previewOpened;
  await expect(preview).toHaveURL("http://dev-box.localhost:17080/");
  await expect(preview.getByRole("heading", { name: "dev-box" })).toBeVisible();
  await expect(preview.getByText(/private app access on guest port 3000/)).toBeVisible();
  const exchange = await callback;
  expect(exchange.method()).toBe("POST");
  expect(new URL(exchange.url()).search).toBe("");
  expect(await exchange.headerValue("origin")).toBe("http://one.localhost:17080");
  const appURL = preview.url();
  await preview.close();
  const freshBrowser = await page.context().browser()!.newContext();
  try {
    const freshPage = await freshBrowser.newPage();
    await freshPage.goto(appURL);
    await freshPage.getByLabel("Password", { exact: true }).fill("one-browser-test-password");
    await freshPage.getByRole("button", { name: "Sign in", exact: true }).click();
    await freshPage.getByRole("button", { name: "Recovery code", exact: true }).click();
    await freshPage.getByLabel("Single-use recovery code").fill(recoveryCode);
    await freshPage.getByRole("button", { name: "Verify", exact: true }).click();
    await expect(freshPage).toHaveURL(appURL);
    await expect(freshPage.getByRole("heading", { name: "dev-box" })).toBeVisible();
  } finally {
    await freshBrowser.close();
  }
  await page.getByRole("button", { name: "Stop machine", exact: true }).click();
  await expect(page.getByText("stopped", { exact: true })).toBeVisible();
  await expect(page.getByRole("link", { name: "Open app for dev-box" })).toHaveCount(0);
  await page.getByRole("button", { name: "Resize", exact: true }).click();
  await page.getByRole("dialog").getByLabel("vCPU").fill("2");
  await page.getByRole("dialog").getByLabel("Memory · MiB").fill("2048");
  await page.getByRole("dialog").getByLabel("Disk · GiB").fill("20");
  await page.getByRole("button", { name: "Save resources" }).click();
  await expect(page.getByRole("region", { name: "Machine configuration" }).getByText("20 GiB", { exact: true })).toBeVisible();
  await page
    .getByRole("button", { name: "Start machine", exact: true })
    .click();
  await expect(page.getByText("running", { exact: true })).toBeVisible();
  await page.getByRole("link", { name: "All machines", exact: true }).click();
  await expect(page.getByRole("region", { name: "Machine inventory" })).toBeVisible();
  await page.screenshot({
    path: resolve("../dist/one-dashboard.png"),
    fullPage: true,
  });
  await expect(page.locator(".one-app")).toHaveAttribute(
    "data-design-version",
    "1.0.4",
  );
  const app = page.locator(".one-app");
  await expect(app).toHaveAttribute("data-finish", "mixed");
  await expect(app).toHaveCSS("background-color", "rgb(15, 15, 15)");
  const settingsLink = page.getByRole("link", { name: "Settings", exact: true });
  const machinesLink = page.getByRole("link", { name: "Machines", exact: true });
  await settingsLink.click();
  const installation = page.getByRole("region", { name: "Installation and appearance" });
  const appearance = installation.getByRole("complementary", { name: "Appearance" });
  await expect(appearance.getByRole("slider")).toHaveCount(2);
  await expect(appearance.getByRole("button")).toHaveCount(1);
  await expect(installation.locator('[data-steel="silver"] > canvas[data-steel-canvas]')).toHaveCount(2);
  // A legacy theme must never override the shared finish or discard slider values.
  await page.evaluate(() => localStorage.setItem("one.appearance", "dark"));
  await installation.getByLabel("Roughness").fill("0.62");
  await installation.getByLabel("Brush depth").fill("1.1");
  await page.reload();
  await expect(app).toHaveAttribute("data-finish", "mixed");
  await expect(installation.getByLabel("Roughness")).toHaveValue("0.62");
  await expect(installation.getByLabel("Brush depth")).toHaveValue("1.1");
  await installation.getByRole("button", { name: "Reset material controls" }).click();
  await expect(installation.getByLabel("Roughness")).toHaveValue("0.48");
  await expect(installation.getByLabel("Brush depth")).toHaveValue("0.8");
  await expect(app).toHaveAttribute("data-finish", "mixed");
  await page.evaluate(() => localStorage.setItem("one.appearance", "silver"));
  await machinesLink.click();
  await expect(page).toHaveURL(/\/machines\/$/);
  await page.reload();
  await expect(page.getByRole("heading", { name: "Machines." })).toBeVisible();
  await expect(app).toHaveAttribute("data-finish", "mixed");

  const showroom = await page.context().newPage();
  try {
    await showroom.goto("/design/");
    const headingStyle = (element: HTMLElement | SVGElement) => {
      const style = getComputedStyle(element);
      return [style.fontFamily, style.fontSize, style.fontWeight, style.lineHeight, style.marginBlock];
    };
    expect(await page.getByRole("heading", { level: 1 }).evaluate(headingStyle)).toEqual(
      await showroom.getByRole("heading", { level: 1 }).evaluate(headingStyle),
    );
  } finally {
    await showroom.close();
  }

  await expect(page.locator(".topbar")).toHaveCSS("background-color", "rgb(15, 15, 15)");
  for (const region of [page.getByRole("region", { name: "Host capacity" }), page.getByRole("region", { name: "Machine inventory" })]) {
    await expect(region).toHaveAttribute("data-steel", "silver");
    const face = region.locator(":scope > canvas[data-steel-canvas]");
    await expect(face).toBeVisible();
    // Sample across the grain at mid-height to catch a regression to dim steel.
    await expect.poll(() => face.evaluate((canvas: HTMLCanvasElement) => {
      const pixels = canvas.getContext("2d")!
        .getImageData(10, Math.floor(canvas.height / 2), canvas.width - 20, 1).data;
      let sum = 0;
      for (let i = 1; i < pixels.length; i += 4) sum += pixels[i];
      return Math.round(sum / (pixels.length / 4));
    })).toBeCloseTo(178, -1);
  }

  await page.getByRole("link", { name: "Network", exact: true }).click();
  await page.getByLabel("Guest port").fill("8000");
  await page.getByLabel("Visibility").selectOption("public");
  await page.getByRole("button", { name: "Save route" }).click();
  await expect(page.getByText("dev-box: share queued")).toBeVisible();
  await page.screenshot({ path: resolve("../dist/one-network.png") });
  await page.getByRole("link", { name: "Settings", exact: true }).click();
  await page.screenshot({ path: resolve("../dist/one-settings.png") });
  await expect(
    page.getByRole("heading", { name: "SSH access", exact: true }),
  ).toBeVisible();
  await expect(page.getByRole("button", { name: "Add device" })).toBeVisible();
  const shared = page.getByRole("region", { name: "Shared outbound credentials" });
  await shared.getByRole("button", { name: "Add credential" }).click();
  await expect(dialog).toHaveAccessibleName("Add credential");
  await dialog.getByLabel("Credential name").fill("github-reader");
  await dialog.getByLabel("API hostname").fill("api.github.com");
  await dialog.getByLabel("SSH variable").fill("GH_TOKEN");
  const headerField = await dialog.getByLabel("Credential header").boundingBox();
  const variableField = await dialog.getByLabel("SSH variable").boundingBox();
  expect(variableField?.y).toBe(headerField?.y);
  expect(variableField?.height).toBe(headerField?.height);
  await dialog.getByLabel("Credential value").fill("fixture-create-value");
  await dialog.getByRole("button", { name: "Create credential" }).click();
  await shared.getByRole("button", { name: "Edit environment for github-reader" }).click();
  await expect(dialog.getByLabel("SSH variable")).toHaveValue("GH_TOKEN");
  await dialog.getByLabel("SSH variable").fill("GITHUB_TOKEN");
  await dialog.getByRole("button", { name: "Save environment" }).click();
  await expect(shared.getByText("GITHUB_TOKEN", { exact: true })).toBeVisible();
  await shared.getByRole("button", { name: "Rotate github-reader" }).click();
  await expect(dialog.getByLabel("New credential value")).toHaveValue("");
  await dialog.getByLabel("New credential value").fill("fixture-rotate-value");
  await dialog.getByRole("button", { name: "Save rotation" }).click();
  await expect(page.getByRole("status").filter({ hasText: "Rotated github-reader" })).toContainText("Rotated github-reader");
  await shared.getByRole("button", { name: "Delete github-reader" }).click();
  await dialog.getByRole("button", { name: "Confirm deletion" }).click();
  await expect(shared.getByText("No shared credentials yet.")).toBeVisible();
  const { publicKey } = generateKeyPairSync("ed25519");
  const rawKey = publicKey
    .export({ type: "spki", format: "der" })
    .subarray(-32);
  const sshKey =
    "ssh-ed25519 " +
    Buffer.concat([
      Buffer.from("0000000b7373682d6564323535313900000020", "hex"),
      rawKey,
    ]).toString("base64");
  await page.getByRole("button", { name: "Add device" }).click();
  await dialog.getByText("Add a public key manually", { exact: true }).click();
  await page.getByLabel("Key name", { exact: true }).fill("test-laptop");
  await page.getByLabel("Public key", { exact: true }).fill(sshKey);
  await page.getByRole("button", { name: "Add SSH key", exact: true }).click();
  await expect(
    page.getByRole("button", { name: "Remove key test-laptop" }),
  ).toBeVisible();
  await page.locator(".fleet-access summary").click();
  await expect(page.getByLabel("SSH access for dev-box", { exact: true })).toContainText("Up to date");
  await page.getByRole("button", { name: "Remove key test-laptop" }).click();
  await dialog.getByRole("button", { name: "Remove SSH key" }).click();
  await expect(dialog).toBeHidden();
  await expect(
    page.getByLabel("SSH access for dev-box", { exact: true }),
  ).toContainText("No approved devices");

  // Authenticate a real local CLI through the same owner browser session.
  const cliHome = mkdtempSync(join(tmpdir(), "one-device-cli-"));
  const cli = spawn(
    resolve("../dist/one"),
    ["login", "--endpoint", "http://127.0.0.1:17080", "--no-browser"],
    {
      stdio: ["ignore", "pipe", "pipe"],
      env: {
        ...process.env,
        HOME: cliHome,
        ONE_PROFILE: join(cliHome, "profile.json"),
        ONE_TOKEN: "",
        ONE_ENDPOINT: "",
      },
    },
  );
  let cliLog = "";
  cli.stdout?.on("data", (chunk) => {
    cliLog += chunk.toString();
  });
  cli.stderr?.on("data", (chunk) => {
    cliLog += chunk.toString();
  });
  try {
    await expect.poll(() => cliLog).toMatch(/Confirmation code: [A-F0-9]{4}-[A-F0-9]{4}/);
    const approvalURL = cliLog.match(/http:\/\/127\.0\.0\.1:17080\/device\/\n/)![0].trim();
    const terminalCode = cliLog.match(/Confirmation code: ([A-F0-9]{4}-[A-F0-9]{4})/)![1];
    await page.context().clearCookies();
    await page.goto(approvalURL);
    await expect(
      page.getByRole("heading", { name: "Sign in to One" }),
    ).toBeVisible();
    await page
      .getByLabel("Password", { exact: true })
      .fill("one-browser-test-password");
    await page.getByRole("button", { name: "Sign in", exact: true }).click();
    await page.getByRole("button", { name: "Use a passkey" }).click();
    await expect(
      page.getByRole("heading", { name: "Connect your computer." }),
    ).toBeVisible();
    await page.goto(approvalURL + "?code=" + terminalCode);
    const codeField = page.getByLabel("Code from your terminal");
    await expect(codeField).toHaveValue("");
    await expect(page.getByRole("button", { name: "Approve computer" })).toHaveCount(0);
    await codeField.fill(terminalCode);
    await page.getByRole("button", { name: "Review request" }).click();
    await expect(page.getByText("127.0.0.1", { exact: true })).toBeVisible();
    await page.screenshot({ path: resolve("../dist/one-device-approval.png") });
    await page
      .getByRole("button", { name: "Approve computer", exact: true })
      .click();
    await expect(
      page.getByRole("heading", { name: "Computer connected." }),
    ).toBeVisible();
    await expect.poll(() => cli.exitCode).toBe(0);
    const profile = JSON.parse(
      readFileSync(join(cliHome, "profile.json"), "utf8"),
    );
    expect(Boolean(profile.token && profile.ssh_identity)).toBe(true);
    expect(cliLog.includes(profile.token)).toBe(false);
    await page
      .getByRole("button", { name: "Back to machines", exact: true })
      .click();
    await page.getByRole("link", { name: "Settings", exact: true }).click();
    await expect(
      page.getByRole("button", { name: /^Remove key / }),
    ).toHaveCount(1);
    await page.getByRole("button", { name: /^Remove key / }).click();
    await dialog.getByRole("button", { name: "Remove SSH key" }).click();
    await expect(dialog).toBeHidden();
    const revoked = await fetch("http://127.0.0.1:17080/api/v1/vms", {
      headers: { Authorization: `Bearer ${profile.token}` },
    });
    expect(revoked.status).toBe(401);
  } finally {
    if (cli.exitCode === null) {
      const exited = new Promise((resolve) => cli.once("exit", resolve));
      cli.kill("SIGTERM");
      await exited;
    }
    rmSync(cliHome, { recursive: true, force: true });
  }

  await page.getByRole("button", { name: "Create token", exact: true }).click();
  await dialog.getByLabel("Token name").fill("browser-test");
  await dialog.getByRole("button", { name: "Create token", exact: true }).click();
  await expect(dialog).toHaveAccessibleName("Copy your token now");
  await page.keyboard.press("Escape");
  await dialog.getByRole("button", { name: "I’ve saved it" }).click();
  await expect(
    page.getByRole("button", { name: "Revoke token browser-test" }),
  ).toBeVisible();
  await page.getByRole("button", { name: "Revoke token browser-test" }).click();
  await dialog.getByRole("button", { name: "Revoke token" }).click();
  await expect(dialog).toBeHidden();
  await expect(
    page.getByRole("button", { name: "Revoke token browser-test" }),
  ).toHaveCount(0);
  await page.getByRole("link", { name: "Activity", exact: true }).click();
  await expect(
    page.getByRole("heading", { name: "Event history" }),
  ).toBeVisible();
  await expect(
    page.getByText("succeeded", { exact: true }).first(),
  ).toBeVisible();
  await page.setViewportSize({ width: 390, height: 844 });
  await page.getByRole("link", { name: "Machines", exact: true }).click();
  await page.evaluate(() => window.scrollTo(0, 0));
  const mobileTrigger = page.getByRole("link", { name: "Manage dev-box" });
  await mobileTrigger.click();
  await expect(page.getByRole("heading", { name: "dev-box.", level: 1 })).toBeVisible();
  expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(true);
  await expect(page.getByRole("link", { name: /^public app access$/i })).toBeVisible();
  await expect(guestPort).toHaveValue("8000");
  await expect(visibility).toHaveValue("public");
  await page.goBack();
  await expect(mobileTrigger).toBeVisible();
  await page.screenshot({
    path: resolve("../dist/one-mobile.png"),
    fullPage: true,
  });
  expect(
    await page.evaluate(
      () => document.documentElement.scrollWidth <= window.innerWidth,
    ),
  ).toBe(true);
  await page.setViewportSize({ width: 1440, height: 1000 });
  await page.goto("/machines/?machine=dev-box");
  await expect(page).toHaveURL(/\/machines\/dev-box\/$/);
  await page.getByRole("button", { name: "Delete", exact: true }).click();
  await page
    .getByRole("button", { name: "Delete machine", exact: true })
    .click();
  await expect(page).toHaveURL(/\/machines\/$/);
  await expect(page.getByRole("link", { name: "Manage dev-box" })).toHaveCount(0);
  await page.goto("/machines/dev-box");
  await expect(page.getByRole("heading", { name: "Machine not found" })).toBeVisible();
  await page.getByRole("button", { name: "Sign out", exact: true }).click();
  await expect(
    page.getByRole("heading", { name: "Sign in to One" }),
  ).toBeVisible();
  await page.getByLabel("Password", { exact: true }).fill("one-browser-test-password");
  await page.getByRole("button", { name: "Sign in", exact: true }).click();
  await page.getByRole("button", { name: "Authenticator app", exact: true }).click();
  await page.getByLabel("6-digit code").fill(authenticatorCode(setupKey));
  await page.getByRole("button", { name: "Verify", exact: true }).click();
  await page.getByRole("link", { name: "Settings", exact: true }).click();
  await page.getByRole("button", { name: "Change password", exact: true }).click();
  await page.getByLabel("Current password", { exact: true }).fill("one-browser-test-password");
  await page.getByLabel("New password", { exact: true }).fill("one-browser-new-password");
  await dialog.getByRole("button", { name: "Change password", exact: true }).click();
  await expect(page.getByRole("heading", { name: "Sign in to One" })).toBeVisible();
  await page.getByLabel("Password", { exact: true }).fill("one-browser-new-password");
  await page.getByRole("button", { name: "Sign in", exact: true }).click();
  await page.getByRole("button", { name: "Use a passkey" }).click();
  await page.getByRole("link", { name: "Settings", exact: true }).click();
  await page.setViewportSize({ width: 375, height: 812 });
  for (const name of ["Regenerate recovery codes", "Remove authenticator app"]) {
    await page.getByRole("button", { name }).click();
    await page.getByLabel("Confirm owner password").fill("one-browser-new-password");
    await page.getByRole("button", { name: "Continue", exact: true }).click();
    await page.getByRole("button", { name: "Use a passkey" }).click();
    if (name === "Regenerate recovery codes") {
      const list = page.getByRole("list", { name: "Recovery codes" });
      await expect(list.locator("code")).toHaveCount(8);
      await expect(list).not.toContainText(recoveryCode);
      await page.getByRole("button", { name: "I’ve saved my codes" }).click();
    }
  }
  await expect(page.getByRole("button", { name: /^Remove passkey/ })).toBeDisabled();
  await expect(page.getByRole("button", { name: "Remove authenticator app" })).toHaveCount(0);
  expect(await page.getByRole("region", { name: "Sign-in methods" }).evaluate(el => el.scrollWidth <= el.clientWidth)).toBeTruthy();
  await page.getByRole("button", { name: "Sign out everywhere", exact: true }).click();
  await page.getByLabel("Current password", { exact: true }).fill("one-browser-new-password");
  await dialog.getByRole("button", { name: "Sign out everywhere", exact: true }).click();
  await expect(page.getByRole("heading", { name: "Sign in to One" })).toBeVisible();
  // Only the disposable demo database is accessible to this reset command.
  const config = join(dir, "config.json");
  writeFileSync(config, JSON.stringify({ demo: true, listen: "127.0.0.1:17080", data_dir: join(dir, "fleet") }));
  const reset = execFileSync(resolve("../dist/one"), ["reset-owner", "--config", config], { encoding: "utf8" }).trim();
  await page.goto(reset);
  await expect(page.getByRole("heading", { name: "Reset owner access" })).toBeVisible();
  await expect(page).toHaveURL(/\/claim\/$/);
  await page.getByLabel("Create password").fill("one-browser-recovered");
  await page.getByLabel("Confirm password").fill("one-browser-recovered");
  await page.getByRole("button", { name: "Continue", exact: true }).click();
  await page.getByRole("button", { name: "Authenticator app", exact: true }).click();
  const replacement = await page.getByLabel("Authenticator setup key").innerText();
  await page.getByLabel("6-digit code").fill(authenticatorCode(replacement, -1));
  await page.getByRole("button", { name: "Verify", exact: true }).click();
  await page.getByRole("button", { name: "I’ve saved my codes" }).click();
  await expect(page.getByRole("heading", { name: "Sign in to One" })).toBeVisible();
  await page.getByLabel("Password", { exact: true }).fill("one-browser-recovered");
  await page.getByRole("button", { name: "Sign in", exact: true }).click();
  await page.getByRole("button", { name: "Authenticator app", exact: true }).click();
  await expect(page.getByRole("button", { name: "Use a passkey" })).toHaveCount(0);
  await page.getByLabel("6-digit code").fill(authenticatorCode(replacement));
  await page.getByRole("button", { name: "Verify", exact: true }).click();
  await expect(page.getByRole("heading", { name: "Machines." })).toBeVisible();
  expect(errors).toEqual([]);
});

test("machine grants keep a compact row and a keyboard-accessible editor on phones", async ({ page }) => {
  const credential = { id: "test-key", name: "reader", host: "api.example.org", header: "Authorization", guest_env: "EXAMPLE_TOKEN", machines: [] };
  const vm = {
    id: "test-vm", name: "grant-test", state: "running", private_ip: "10.0.0.2",
    resources: { cpu: 1, memory_mib: 1024, disk_gib: 10 }, http_port: 8000,
    visibility: "private", url: "https://grant-test.example.org", created_at: "2026-01-01T00:00:00Z",
  };
  const rule = { ...credential, credential: credential.name };
  let granted = false;
  await page.route("**/api/v1/**", async route => {
    const path = new URL(route.request().url()).pathname.slice("/api/v1".length);
    if (path === "/vms/grant-test/egress/" + credential.host) {
      const method = route.request().method();
      expect(route.request().headers()["if-match"]).toBe(vm.id);
      if (method === "PUT") expect(route.request().postDataJSON()).toEqual({ credential: "reader", credential_id: credential.id });
      else expect(method).toBe("DELETE");
      granted = method === "PUT";
    }
    if (path.startsWith("/vms/grant-test/egress")) {
      await route.fulfill({ json: { state: "synced", rules: granted ? [rule] : [] } });
      return;
    }
    const fixtures: Record<string, unknown> = {
      "/session": { authenticated: true }, "/host": { credential_egress: true, provider_label: "Test runtime" },
      "/ssh/sessions": { mode: "direct", sessions: [], events: [] }, "/vms": [vm], "/credentials": [credential], "/keys": [], "/tokens": [], "/operations": [],
    };
    await route.fulfill({ json: fixtures[path] });
  });
  await page.setViewportSize({ width: 390, height: 844 });
  await page.goto("/machines/grant-test/");
  const panel = page.getByRole("region", { name: "Outbound credentials", exact: true });
  const trigger = panel.getByRole("button", { name: "Configure grant" });
  const dialog = page.getByRole("dialog", { name: "Configure grant" });
  await trigger.click();
  const source = dialog.getByLabel("Credential source");
  await expect(source).toBeFocused();
  await expect(dialog.getByRole("button", { name: "Save grant" })).toBeDisabled();
  await source.selectOption("machine-only:");
  await expect(dialog.getByLabel("Upstream credential")).toBeVisible();
  await page.keyboard.press("Escape");
  await expect(trigger).toBeFocused();
  await trigger.click();
  await source.selectOption("reader");
  await expect(dialog.getByText("EXAMPLE_TOKEN")).toBeVisible();
  await dialog.getByRole("button", { name: "Save grant" }).click();
  const row = panel.getByRole("row").filter({ hasText: "reader" });
  await expect(row.getByText(credential.host, { exact: true })).toBeVisible();
  expect((await row.boundingBox())?.height).toBe(40);
  expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(true);
  await row.getByRole("button", { name: "Revoke grant for api.example.org" }).click();
  await expect(panel.getByText("No credentials attached.")).toBeVisible();
});

test("steel showroom renders WebGL, responds to controls and keeps actions isolated", async ({
  page,
}) => {
  const errors: string[] = [];
  const mutations: string[] = [];
  page.on("pageerror", (error) => errors.push(error.message));
  page.on("request", (request) => {
    if (request.url().includes("/api/") && request.method() !== "GET")
      mutations.push(request.url());
  });
  await page.goto("/design");
  await expect(page).toHaveURL(/\/design\/$/);
  await expect(
    page.getByRole("heading", { name: "Graphite & steel." }),
  ).toBeVisible();
  await expect(
    page.getByText("WebGL material renderer", { exact: true }),
  ).toBeVisible();
  const materialPixels = () =>
    page
      .locator('[data-steel="silver"] > canvas[data-steel-canvas]')
      .first()
      .evaluate((element) => {
        const canvas = element as HTMLCanvasElement;
        return Array.from(
          canvas
            .getContext("2d")!
            .getImageData(
              Math.floor(canvas.width / 2),
              Math.floor(canvas.height / 2),
              4,
              4,
            ).data,
        );
      });
  const beforePointer = await materialPixels();
  await page.mouse.move(850, 230);
  await page.evaluate(
    () =>
      new Promise<void>((resolve) =>
        requestAnimationFrame(() => requestAnimationFrame(() => resolve())),
      ),
  );
  expect(await materialPixels()).toEqual(beforePointer);
  await page.mouse.move(100, 700);
  await page.evaluate(
    () =>
      new Promise<void>((resolve) =>
        requestAnimationFrame(() => requestAnimationFrame(() => resolve())),
      ),
  );
  expect(await materialPixels()).toEqual(beforePointer);
  await expect(
    page.getByRole("switch", { name: "Cursor lighting" }),
  ).toHaveCount(0);
  await page.screenshot({ path: resolve("../dist/one-design.png") });
  await expect(page.getByRole("button", { name: /^(Mixed|Graphite|Silver)$/ })).toHaveCount(0);
  await page.getByLabel("Roughness").fill("0.75");
  await expect(page.getByLabel("Roughness")).toHaveValue("0.75");
  await page.getByRole("button", { name: "Reset material controls" }).click();
  await expect(page.getByLabel("Roughness")).toHaveValue("0.48");
  await page.getByRole("button", { name: "Increase CPU" }).click();
  await expect(page.locator("output[aria-live]")).toHaveText("3vCPU");
  await page.getByRole("switch", { name: "Private app access" }).click();
  await expect(
    page.getByRole("switch", { name: "Private app access" }),
  ).toHaveAttribute("aria-checked", "false");
  await page.getByRole("tab", { name: "Network" }).click();
  await expect(page.getByRole("tabpanel")).toContainText("Public HTTPS");
  await page.getByRole("button", { name: "Open dialog" }).click();
  await expect(page.getByRole("dialog")).toBeVisible();
  await page.screenshot({ path: resolve("../dist/one-design-dialog.png") });
  await page.getByLabel("New preview machine name").fill("test-machine");
  await page
    .getByRole("dialog")
    .getByRole("button", { name: "Provision VM" })
    .click();
  await expect(
    page.getByRole("status").filter({ hasText: "test-machine provisioned" }),
  ).toBeVisible();
  await expect(page.getByRole("dialog")).not.toBeVisible();
  await page.getByRole("button", { name: "Machine actions" }).click();
  await expect(page.getByRole("menu")).toBeVisible();
  await expect(page.getByRole("menuitem", { name: /Restart/ })).toBeFocused();
  await page.keyboard.press("ArrowDown");
  await expect(page.getByRole("menuitem", { name: /Connect/ })).toBeFocused();
  await page.keyboard.press("Escape");
  await expect(page.getByRole("menu")).not.toBeVisible();
  await page.getByLabel("Search specimen machines").fill("forge");
  await expect(
    page.getByRole("button", { name: "Start forge preview" }),
  ).toBeVisible();
  await page.getByRole("button", { name: "Start forge preview" }).click();
  await expect(
    page.getByRole("button", { name: "Stop forge preview" }),
  ).toBeVisible();
  await page.getByLabel("Search specimen machines").fill("");
  await page.getByLabel("Select atlas", { exact: true }).check();
  await expect(page.getByText("1 selected", { exact: true })).toBeVisible();
  await page.setViewportSize({ width: 390, height: 844 });
  await page.evaluate(() => window.scrollTo(0, 0));
  await expect
    .poll(() =>
      page.evaluate(
        () => document.documentElement.scrollWidth <= window.innerWidth,
      ),
    )
    .toBe(true);
  await page.screenshot({ path: resolve("../dist/one-design-mobile.png") });
  expect(errors).toEqual([]);
  expect(mutations).toEqual([]);
});

test("steel showroom keeps a static finish without WebGL and respects reduced motion", async ({
  page,
}) => {
  await page.emulateMedia({ reducedMotion: "reduce" });
  await page.addInitScript(() => {
    const original = HTMLCanvasElement.prototype.getContext;
    Object.defineProperty(HTMLCanvasElement.prototype, "getContext", {
      value: function (this: HTMLCanvasElement, ...args: unknown[]) {
        if (args[0] === "webgl") return null;
        return Reflect.apply(original, this, args);
      },
    });
  });
  await page.goto("/design/");
  await expect(
    page.getByText("Static material fallback", { exact: true }),
  ).toBeVisible();
  await expect(
    page.getByRole("switch", { name: "Cursor lighting" }),
  ).toHaveCount(0);
  await expect(page.getByLabel("Roughness")).toBeDisabled();
  await expect(page.getByLabel("Brush depth")).toBeDisabled();
  await page.getByRole("button", { name: "Open dialog" }).click();
  await expect(page.getByRole("dialog")).toBeVisible();
  await page.keyboard.press("Escape");
  await expect(page.getByRole("dialog")).not.toBeVisible();
});

test("steel backgrounds stay attached during scroll before a shader redraw", async ({
  page,
}) => {
  await page.goto("/design/");
  await expect(
    page.getByText("WebGL material renderer", { exact: true }),
  ).toBeVisible();
  await expect
    .poll(() =>
      page.locator("[data-steel-painted] > canvas[data-steel-canvas]").count(),
    )
    .toBeGreaterThan(10);
  for (const viewport of [
    { width: 1440, height: 1000 },
    { width: 390, height: 844 },
  ]) {
    await page.setViewportSize(viewport);
    for (const y of [25, 120, 480, 1000, 450, 0]) {
      // Measurements run in the same JS task as the scroll: no animation frame
      // can reposition or repaint a fixed overlay between these two operations.
      const result = await page.evaluate((top) => {
        window.scrollTo(0, top);
        const canvases = Array.from(
          document.querySelectorAll<HTMLCanvasElement>(
            "canvas[data-steel-canvas]",
          ),
        );
        return {
          count: canvases.length,
          errors: canvases.flatMap((canvas) => {
            const owner = canvas.parentElement!;
            const material = canvas.getBoundingClientRect();
            const host = owner.getBoundingClientRect();
            const expected = {
              left: host.left + owner.clientLeft,
              top: host.top + owner.clientTop,
              width: owner.clientWidth,
              height: owner.clientHeight,
            };
            return Object.entries(expected)
              .filter(
                ([key, value]) =>
                  Math.abs(material[key as keyof typeof expected] - value) > 1,
              )
              .map(([key, value]) => ({
                key,
                expected: value,
                actual: material[key as keyof typeof expected],
              }));
          }),
        };
      }, y);
      expect(result.count).toBeGreaterThan(10);
      expect(result.errors).toEqual([]);
    }
  }
  await page.setViewportSize({ width: 1440, height: 1000 });
  await page.mouse.wheel(0, 80);
  await expect.poll(() => page.evaluate(() => window.scrollY)).toBe(80);
  await page.evaluate(
    () =>
      new Promise<void>((resolve) =>
        requestAnimationFrame(() => requestAnimationFrame(() => resolve())),
      ),
  );
  await page.screenshot({ path: resolve("../dist/one-design-scroll.png") });
  const painted = await page.evaluate(() => {
    const canvas = document.querySelector<HTMLCanvasElement>(
      '[data-steel="silver"] > canvas[data-steel-canvas]',
    )!;
    const pixel = canvas
      .getContext("2d")!
      .getImageData(
        Math.floor(canvas.width / 2),
        Math.floor(canvas.height / 2),
        1,
        1,
      ).data;
    return { alpha: pixel[3], brightness: pixel[0] + pixel[1] + pixel[2] };
  });
  expect(painted.alpha).toBe(255);
  expect(painted.brightness).toBeGreaterThan(150);
});

test("silver table hover stays translucent instead of turning the row white", async ({
  page,
}) => {
  await page.goto("/design/");
  await expect(
    page.getByText("WebGL material renderer", { exact: true }),
  ).toBeVisible();
  const row = page
    .getByRole("row")
    .filter({ has: page.getByLabel("Select forge", { exact: true }) });
  await row.hover();
  const inspect = () =>
    row.getByRole("cell").evaluateAll((cells) =>
      cells.map((cell) => {
        const value = getComputedStyle(cell).backgroundColor;
        const rgba = value.match(/[\d.]+/g)?.map(Number) || [];
        return { alpha: rgba.length === 4 ? rgba[3] : 1 };
      }),
    );
  for (const cell of await inspect()) {
    expect(cell.alpha).toBeGreaterThan(0);
    expect(cell.alpha).toBeLessThan(0.12);
  }
  await page.screenshot({
    path: resolve("../dist/one-design-silver-hover.png"),
  });
  await page.getByLabel("Select forge", { exact: true }).check();
  for (const cell of await inspect()) expect(cell.alpha).toBeLessThan(0.12);
});

test("approved logo is available as SVG, favicon and Apple touch icon", async ({
  page,
  request,
}) => {
  await page.goto("/");
  await expect(page.locator(".one-logo").first()).toBeVisible();
  const svg = await request.get("/icon.svg");
  expect(svg.status()).toBe(200);
  expect(await svg.text()).toContain("<svg");
  const ico = await request.get("/favicon.ico");
  expect(ico.status()).toBe(200);
  expect(Array.from((await ico.body()).subarray(0, 6))).toEqual([
    0, 0, 1, 0, 3, 0,
  ]);
  const apple = await request.get("/apple-touch-icon.png");
  expect(apple.status()).toBe(200);
  expect(Array.from((await apple.body()).subarray(0, 8))).toEqual([
    137, 80, 78, 71, 13, 10, 26, 10,
  ]);
  expect(await page.locator('link[rel="icon"]').count()).toBeGreaterThan(0);
});

test("showroom sections support mobile navigation, deep links and legacy bookmarks", async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 });
  await page.goto("/design/#foundation");
  await expect(page).toHaveURL(/\/design\/foundation\/$/);
  const sections = page.getByRole("navigation", { name: "Design sections" });
  await expect(sections.getByRole("link", { name: "Foundation" })).toHaveAttribute("aria-current", "page");
  await sections.getByRole("link", { name: "Components" }).click();
  await expect(page).toHaveURL(/\/design\/components\/$/);
  await expect(page.locator("[data-design-version]")).toHaveAttribute("data-finish", "mixed");
  await expect(page.getByRole("button", { name: "Open dialog" })).toBeVisible();
  await expect(page.getByLabel("Roughness")).toHaveCount(0);
  await sections.getByRole("link", { name: "Composition" }).click();
  await expect(page).toHaveURL(/\/design\/composition\/$/);
  await page.reload();
  await expect(page.getByLabel("Search specimen machines")).toBeVisible();
  await page.goBack();
  await expect(sections.getByRole("link", { name: "Components" })).toHaveAttribute("aria-current", "page");
  await page.goto("/#settings");
  await expect(page).toHaveURL(/\/settings\/$/);
  await page.goto("/#device=ABCD-1234");
  await expect(page).toHaveURL(/\/device\/$/);
  expect((await page.goto("/unknown-console-route/"))?.status()).toBe(404);
});

test("signed-out readers can follow an onboarding guide and resume a step on mobile", async ({ page, request }) => {
  const direct = await request.get("/docs/firecracker/profile/");
  expect(direct.ok()).toBe(true);
  expect(await direct.text()).toContain("Select your local fleet");

  await page.goto("/machines/");
  await page.getByRole("link", { name: "Setup and sign-in guides" }).click();
  await expect(page.getByRole("heading", { name: "Get started." })).toBeVisible();
  await page.getByRole("link", { name: /Run Firecracker on a Mac/ }).click();
  await page.getByRole("link", { name: "Go straight to selecting your fleet." }).click();
  await expect(page).toHaveURL(/\/docs\/firecracker\/profile\/$/);
  await page.reload();
  const index = page.getByRole("navigation", { name: "In this guide" });
  const currentStep = index.getByRole("link").and(index.locator('[aria-current="step"]'));
  await expect(currentStep).toContainText("Select your local fleet");
  await expect(page.locator("pre")).toContainText('export ONE_PROFILE="$PWD/.one/firecracker/profile.json"');
  await page.getByText("Troubleshooting", { exact: true }).click();
  await expect(page.getByText("If the CLI asks you to log in", { exact: false })).toBeVisible();

  await page.setViewportSize({ width: 375, height: 780 });
  const toggle = index.locator("summary");
  await expect(toggle).toHaveText(/Step 2 of 4/);
  await expect(currentStep).toHaveCount(0);
  await toggle.focus();
  await page.keyboard.press("Enter");
  await expect(currentStep).toContainText("Select your local fleet");
  await index.getByRole("link", { name: /Create a guest and connect/ }).click();
  await expect(page.getByRole("heading", { name: "Create a guest and connect" })).toBeVisible();
  await expect(toggle).toHaveText(/Step 3 of 4/);
  await expect(currentStep).toHaveCount(0);
  expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(true);
  await page.goBack();
  await expect(page).toHaveURL(/\/docs\/firecracker\/profile\/$/);
});

test("deployment examples link to the DNS, runtime and network instructions they depend on", async ({ page }) => {
  await page.goto("/docs/self-host/install/");
  const article = page.getByRole("region", { name: "Install and create the first VM" });
  await expect(article.locator("pre")).toHaveCount(1);
  await article.getByRole("link", { name: "loaded the DNS token" }).click();
  await page.getByRole("link", { name: "Create the scoped token" }).click();
  await expect(page).toHaveURL(/\/docs\/cloudflare\/token\/$/);
  await expect(page.locator("main pre")).toContainText("read -rs CLOUDFLARE_API_TOKEN");
  await page.getByRole("link", { name: "Return to DNS setup", exact: true }).click();
  await expect(page).toHaveURL(/\/docs\/self-host\/dns\/$/);
  await page.getByRole("navigation", { name: "Guide steps" }).getByRole("link", { name: "Install and create the first VM" }).click();
  await article.getByRole("link", { name: "VM runtime choices" }).click();
  await page.getByRole("navigation", { name: "In this guide" }).getByRole("link", { name: /QEMU with KVM/ }).click();
  await expect(page.getByRole("heading", { name: "QEMU with KVM" })).toBeVisible();
  await page.getByRole("navigation", { name: "In this guide" }).getByRole("link", { name: "Return to the install command" }).click();
  await article.getByRole("link", { name: "How an app gets HTTPS" }).click();
  await expect(page).toHaveURL(/\/docs\/networking\/https\/$/);
  await page.reload();
  await expect(page.getByRole("heading", { name: "Trace a private HTTPS app" })).toBeVisible();
});

test("activity combines both histories by time and filters expandable rows", async ({ page }) => {
  const fixtures: Record<string, unknown> = {
    "/session": { authenticated: true },
    "/host": { provider_label: "Firecracker", domain: "example.org" },
    "/operations": [
      { id: "op_1", vm: "alpha", action: "create", status: "succeeded", created_at: "2026-01-01T00:00:01Z" },
      { id: "op_2", vm: "beta", action: "start", status: "failed", error: "Insufficient memory", created_at: "2026-01-01T00:00:03Z" },
    ],
    "/tokens": [{ id: "cli", name: "My laptop" }],
    "/ssh/sessions": { sessions: [], events: [
      { machine: "alpha", device: "cli", event: "connected", time: "2026-01-01T00:00:02Z" },
      { machine: "", device: "old", event: "rejected", time: "2026-01-01T00:00:04Z" },
    ] },
  };
  await page.route("**/api/v1/**", route => {
    const path = new URL(route.request().url()).pathname.slice("/api/v1".length);
    return route.fulfill({ json: fixtures[path] ?? [] });
  });
  for (const width of [1440, 320]) {
    await page.setViewportSize({ width, height: 840 });
    await page.goto("/activity/");
    const history = page.getByRole("region", { name: "Event history" });
    const rows = history.locator("summary");
    await expect(rows).toHaveText([/rejected/i, /failed/i, /connected/i, /succeeded/i]);
    if (width === 1440) {
      expect(await rows.evaluateAll(items => items.map(row => row.getBoundingClientRect().height))).toEqual([40, 40, 40, 40]);
    }
    await history.getByRole("button", { name: "SSH" }).click();
    await expect(rows).toHaveText([/rejected/i, /connected/i]);
    await rows.first().click();
    await expect(history.getByText("Former device")).toBeVisible();
    await rows.last().press("Enter");
    await expect(history.getByText("My laptop")).toBeVisible();
    await history.getByRole("button", { name: "Machines" }).click();
    await expect(rows).toHaveText([/failed/i, /succeeded/i]);
    await expect(history.getByText("Insufficient memory")).toBeHidden();
    await rows.first().click();
    await expect(history.getByText("op_2")).toBeVisible();
    await expect(history.getByText("Insufficient memory")).toBeVisible();
    await history.getByRole("button", { name: "All" }).click();
    await expect(rows).toHaveCount(4);
    expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(true);
  }
});

test("hostname SSH stays compact and owners can disconnect a session", async ({ page }) => {
  const vm = {
    id: "test-vm", name: "playground", state: "running", private_ip: "10.0.0.2",
    resources: { cpu: 1, memory_mib: 1024, disk_gib: 10 }, http_port: 8000,
    visibility: "private", url: "https://playground.example.org", created_at: "2026-01-01T00:00:00Z",
    ssh_destination: "playground.example.org", ssh_command: "ssh playground.example.org", ssh_ready: true, access_status: "ready",
  };
  const started = new Date(Date.now() - 60000).toISOString();
  let active = true;
  await page.route("**/api/v1/**", async route => {
    const path = new URL(route.request().url()).pathname.slice("/api/v1".length);
    if (path === "/ssh/sessions/test" && route.request().method() === "DELETE") active = false;
    const fixtures: Record<string, unknown> = {
      "/session": { authenticated: true }, "/host": { provider_label: "Firecracker", domain: "example.org" },
      "/device/request": {
        name: "My laptop", status: "pending", fingerprint: "SHA256:" + "a".repeat(43),
        created: started, expires: new Date(Date.now() + 60000).toISOString(),
      },
      "/device/approve": { status: "approved" },
      "/vms": [vm], "/operations": [], "/credentials": [],
      "/keys": [{ id: "key", name: "My laptop", fingerprint: "SHA256:" + "a".repeat(43) }],
      "/tokens": [{ id: "cli", name: "CLI laptop", key_id: "key", expires: started }],
      "/ssh/sessions": {
        mode: "tunnel", available: true, authority: "SHA256:" + "b".repeat(43), last: {cli: started},
        sessions: active ? [{ machine: vm.name, device: "key", credential: "cli", id: "test", started }] : [],
        events: [{machine: vm.name, event: "connected", device: "cli", time: started}],
      },
    };
    await route.fulfill({ json: fixtures[path] || {} });
  });
  for (const width of [1440, 390]) {
    await page.setViewportSize({width, height: 900});
    await page.goto("/device/");
    await page.getByLabel("Code from your terminal").fill("ABCD-1234");
    await page.getByRole("button", { name: "Review request" }).click();
    await page.getByRole("button", { name: "Approve computer", exact: true }).click();
    await expect(page.getByRole("status")).toContainText("one ssh-config install");
    expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(true);
    for (const [path, label] of [
      ["machines/playground", vm.ssh_command], ["settings", "Add device"],
      ["activity", "connected"], ["network", "Disconnect"],
    ]) {
      await page.goto("/" + path + "/");
      await expect(page.getByText(label, { exact: true }).first()).toBeVisible();
      if (path === "machines/playground") {
        await expect(page.getByText("one ssh-config install", { exact: true })).toBeVisible();
      }
      if (path === "activity") {
        const history = page.getByRole("region", { name: "Event history" });
        await expect(history.locator("summary")).toContainText("playground");
        await history.getByRole("button", { name: "Machines" }).click();
        await expect(history.getByRole("status")).toHaveText("No machine operations yet.");
        await history.getByRole("button", { name: "All" }).click();
      }
      if (path === "settings") {
        const ssh = page.getByRole("region", { name: "SSH access", exact: true });
        const add = ssh.getByRole("button", { name: "Add device" });
        await expect(ssh.getByText("My laptop")).toBeVisible();
        await ssh.locator("summary").click();
        await expect(ssh.getByText("Fleet host authority")).toBeVisible();
        await expect(ssh.getByLabel("SSH access for playground")).toContainText("Up to date");
        await add.click();
        const connect = page.getByRole("dialog", { name: "Connect this computer" });
        await expect(connect.getByText("one login --endpoint http://127.0.0.1:17080", { exact: true })).toBeVisible();
        await expect(connect.getByText("one ssh-config install", { exact: true })).toBeVisible();
        await page.keyboard.press("Escape");
        await expect(add).toBeFocused();
        if (width === 1440) {
          const heights = await page.locator(".settings-table tbody tr").evaluateAll(items => items.map(row => row.getBoundingClientRect().height));
          expect(heights).toEqual([40, 40]);
        }
      }
      expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(true);
      await page.screenshot({path: resolve("../dist/ssh-" + path.split("/")[0] + "-" + width + ".png")});
    }
  }
  await page.getByRole("button", {name: "Disconnect"}).click();
  await expect(page.getByText(/0 active/)).toBeVisible();
});

test("SSH management requires separate approval and can be revoked", async ({ page }) => {
  const fingerprint = "SHA256:" + "a".repeat(43);
  let approved = false;
  let connected = false;
  let unavailable = false;
  const expires = new Date(Date.now() + 120000).toISOString();
  await page.route("**/api/v1/**", async route => {
    const path = new URL(route.request().url()).pathname.slice("/api/v1".length);
    if (path === "/device/request")
      expect(route.request().postDataJSON()).toEqual({user_code: "ABCD-1234-ABCD"});
    if (path === "/device/approve") {
      expect(route.request().postDataJSON()).toEqual({user_code: "ABCD-1234-ABCD", management: true, approve: true});
      approved = true;
      connected = true;
    }
    if (path === "/ssh/sessions/session_1" && route.request().method() === "DELETE") connected = false;
    if (path === "/tokens/mgmt_1" && route.request().method() === "DELETE") approved = false;
    const fixtures: Record<string, unknown> = {
      "/session": { authenticated: true },
      "/host": { provider_label: "Apple VZ", domain: "one.personal", management_ssh: "10.8.0.3:2222", management_fingerprint: unavailable ? "" : fingerprint,
        management_error: unavailable ? "SSH management unavailable." : "" },
      "/ssh/sessions": {mode: "direct", last: {}, events: [], sessions: connected ? [
        {id: "session_1", management: true, machine: "management", credential: "mgmt_1", started: new Date().toISOString()}
      ] : []},
      "/device/request": { name: "SSH management", status: "pending", management: true,
        fingerprint, created: new Date().toISOString(), expires },
      "/device/approve": {status: "approved"},
      "/vms": [], "/keys": [], "/operations": [], "/credentials": [],
      "/tokens": approved ? [{id: "mgmt_1", kind: "management-ssh", name: fingerprint, expires}] : [],
    };
    await route.fulfill({ json: fixtures[path] ?? {} });
  });
  for (const width of [1440, 390]) {
    await page.setViewportSize({width, height: 900});
    await page.goto("/device/");
    await page.getByLabel("Code from your terminal").fill("abcd1234abcd");
    await page.getByRole("button", { name: "Review request" }).click();
    await expect(page.getByText(/permanently delete machines/)).toBeVisible();
    await expect(page.getByText(fingerprint)).toBeVisible();
    await page.getByRole("button", {name: "Approve computer"}).click();
    await expect(page.getByRole("status")).toContainText("manage machines");
    await page.goto("/settings/");
    await expect(page.getByLabel("SSH management", {exact:true}).getByText("1", {exact:true})).toBeVisible();
    await page.goto("/network/");
    await expect(page.getByText("SSH management", {exact:true})).toBeVisible();
    expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(true);
    await page.getByRole("button", {name:"Disconnect",exact:true}).click();
    await expect(page.getByText("SSH management", {exact:true})).toHaveCount(0);
    await page.goto("/settings/");
    const revoke = page.getByRole("button", {name: "Revoke management key " + fingerprint});
    await expect(revoke).toBeVisible();
    await page.getByRole("button", {name: "Add device"}).click();
    await expect(page.getByText("ssh -p 2222 10.8.0.3")).toBeVisible();
    expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(true);
    await page.keyboard.press("Escape");
    await revoke.click();
    await page.getByRole("button", {name: "Revoke management key", exact: true}).click();
    await expect(revoke).toHaveCount(0);
  }
  unavailable = true;
  await page.reload();
  await page.getByRole("button", {name:"Add device"}).click();
  await expect(page.getByRole("dialog").getByRole("alert")).toContainText("SSH management unavailable");
  await expect(page.getByRole("button", {name:"Copy management SSH command"})).toHaveCount(0);
});
