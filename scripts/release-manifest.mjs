import { createHash } from "node:crypto";
import { readFileSync, readdirSync, writeFileSync } from "node:fs";

const [stage, version, platform, build, runtime] = process.argv.slice(2);
const sha = data => createHash("sha256").update(data).digest("hex");
if (platform) {
  const root = stage + "/one-" + platform;
  const files = {};
  function add(name) {
    const data = readFileSync(root + "/" + name);
    files[name] = {sha256: sha(data), size: data.length};
  }
  function walk(dir) {
    for (const item of readdirSync(root + "/" + dir, {withFileTypes:true})) {
      const name = dir + "/" + item.name;
      if (item.isDirectory()) walk(name);
      else if (item.isFile()) add(name);
      else throw Error("Unsupported release member " + name);
    }
  }
  add("one");
  walk("web");
  if (platform.startsWith("linux-")) walk("linuxvm");
  writeFileSync(root + "/one-manifest.json", JSON.stringify({version, platform, build, runtime, files}) + "\n");
} else {
  const releases = {};
  for (const target of ["darwin-arm64", "linux-amd64", "linux-arm64"]) {
    const root = stage + "/one-" + target;
    const manifest = JSON.parse(readFileSync(root + "/one-manifest.json"));
    releases[target] = {...manifest, archive:sha(readFileSync(root + ".tar.gz"))};
  }
  writeFileSync(stage + "/one-release.json", JSON.stringify({version, releases}) + "\n");
}
