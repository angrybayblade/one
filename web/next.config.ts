import type { NextConfig } from "next";
const config: NextConfig = {
  output: process.env.NODE_ENV === "production" ? "export" : undefined,
  generateBuildId: () => process.env.ONE_UI_BUILD_ID || null,
  allowedDevOrigins: ["127.0.0.1", "localhost", "one.localhost"],
  trailingSlash: true,
  images: { unoptimized: true },
  poweredByHeader: false,
};
export default config;
