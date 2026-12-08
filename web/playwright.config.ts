import { defineConfig } from "@playwright/test";
import { existsSync } from "node:fs";
const chrome = "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome";
export default defineConfig({
  testDir: "./tests",
  workers: 1,
  timeout: 90000,
  use: {
    baseURL: "http://127.0.0.1:17080",
    headless: true,
    viewport: { width: 1440, height: 1000 },
    launchOptions: {
      args: ["--enable-unsafe-swiftshader"],
      executablePath:
        process.env.PLAYWRIGHT_CHROMIUM_EXECUTABLE ||
        (existsSync(chrome) ? chrome : undefined),
    },
  },
  reporter: "list",
  outputDir: "test-results",
});
