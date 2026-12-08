// Packs dist/plugin into the zips a release carries, each with its SHA-256,
// in dist/release: mygo-music-apple-music-v<version>-<os>-<arch>.zip with the
// pure-Go amhelper binary in bin/ for all 6 desktop platforms, plus
// mygo-music-apple-music-v<version>.zip without bin/.

import { zipSync, type Zippable } from "fflate";
import { createHash } from "node:crypto";
import { mkdir, readdir, readFile, rm, writeFile } from "node:fs/promises";
import { join, relative } from "node:path";
import { buildPlugin, out, root } from "./build.ts";
import { buildHelpers, programName, targets } from "./helper.ts";

async function walk(dir: string): Promise<string[]> {
  const found: string[] = [];
  for (const entry of await readdir(dir, { withFileTypes: true })) {
    const path = join(dir, entry.name);
    if (entry.isDirectory()) found.push(...(await walk(path)));
    else found.push(path);
  }
  return found;
}

const mtime = new Date("2000-01-01T00:00:00Z");

await buildPlugin();
const { version } = JSON.parse(await readFile(join(root, "plugin.json"), "utf8")) as { version: string };
if (!/^\d+\.\d+\.\d+$/.test(version)) throw new Error(`plugin.json's version isn't x.y.z: ${version}`);

// Fixed timestamp so identical inputs produce reproducible archives.
const plugin: Zippable = {};
for (const path of (await walk(out)).sort()) {
  const rel = relative(out, path).split("\\").join("/");
  if (rel.startsWith("bin/")) continue;
  plugin[rel] = [await readFile(path), { mtime }];
}

const releaseDir = join(root, "dist/release");
await rm(releaseDir, { recursive: true, force: true });
await mkdir(releaseDir, { recursive: true });

async function pack(name: string, files: Zippable): Promise<void> {
  const zip = zipSync(files, { level: 9 });
  await writeFile(join(releaseDir, name), zip);
  const sum = createHash("sha256").update(zip).digest("hex");
  await writeFile(join(releaseDir, `${name}.sha256`), `${sum}  ${name}\n`);
  console.log(`packed dist/release/${name} (${zip.length} bytes)`);
}

await pack(`mygo-music-apple-music-v${version}.zip`, plugin);

const helperPaths = await buildHelpers(targets);
for (let i = 0; i < targets.length; i++) {
  const [os, arch] = targets[i];
  const program = await readFile(helperPaths[i]);
  // Unix rwxr-xr-x in external attributes, preserved by MyGo Music on extraction.
  const attrs = (0o100755 << 16) >>> 0;
  await pack(`mygo-music-apple-music-v${version}-${os}-${arch}.zip`, {
    ...plugin,
    [`bin/${programName(os)}`]: [program, { mtime, os: 3, attrs }],
  });
}
