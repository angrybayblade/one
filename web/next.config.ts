import type { NextConfig } from "next";
const config: NextConfig = {
  output: process.env.NODE_ENV === "production" ? "export" : undefined,
  allowedDevOrigins: ["127.0.0.1", "localhost", "one.localhost"],
  trailingSlash: true,
  images: { unoptimized: true },
  poweredByHeader: false,
};
export default config;
