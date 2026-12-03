// Packs dist/plugin into the zips a release carries, each with its SHA-256,
// in dist/release: mygo-music-apple-music-v<version>-<os>-<arch>.zip with
// amhelper for that platform in bin/, and mygo-music-apple-music-v<version>.zip
// without, for the others, which play AAC only. When NATIVE_DARWIN_BUNDLE_DIR,
// NATIVE_LINUX_BUNDLE_DIR or NATIVE_WINDOWS_BUNDLE_DIR is set, the matching
// platform zip also carries native-runtime/ (built and fetched at release time,
// never stored in git).

import { zipSync, type Zippable } from "fflate";
import { createHash } from "node:crypto";
import { mkdir, readdir, readFile, rm, stat, writeFile } from "node:fs/promises";
import { join, relative, resolve } from "node:path";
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

// Read native bundle inputs before buildPlugin() clears dist/plugin (in case
// either env var points at dist/plugin from scripts/bundle-native.ts).
const mtime = new Date("2000-01-01T00:00:00Z");

async function readNativeBundle(dir: string, preserveUnixMode: boolean): Promise<Zippable> {
  const files: Zippable = {};
  if (!dir) return files;
  const resolved = resolve(dir);
  const target = join(resolved, "native-runtime");
  const st = await stat(target);
  const paths = st.isDirectory() ? (await walk(target)).sort() : [target];
  for (const p of paths) {
    const rel = relative(resolved, p).split("\\").join("/");
    if (preserveUnixMode) {
      const mode = (await stat(p)).mode;
      const isExec = (mode & 0o111) !== 0 || rel === "native-runtime/native-lite-server";
      const attrs = ((isExec ? 0o100755 : 0o100644) << 16) >>> 0;
      files[rel] = [await readFile(p), { mtime, os: 3, attrs }];
    } else {
      files[rel] = [await readFile(p), { mtime }];
    }
  }
  return files;
}

const nativeDarwinFiles = await readNativeBundle(process.env.NATIVE_DARWIN_BUNDLE_DIR || "", true);
const nativeLinuxFiles = await readNativeBundle(process.env.NATIVE_LINUX_BUNDLE_DIR || "", true);
const nativeWindowsFiles = await readNativeBundle(process.env.NATIVE_WINDOWS_BUNDLE_DIR || "", false);

await buildPlugin();
const { version } = JSON.parse(await readFile(join(root, "plugin.json"), "utf8")) as { version: string };
if (!/^\d+\.\d+\.\d+$/.test(version)) throw new Error(`plugin.json's version isn't x.y.z: ${version}`);

// A fixed time, so that the same files make the same zip.
const plugin: Zippable = {};
for (const path of (await walk(out)).sort()) {
  const rel = relative(out, path).split("\\").join("/");
  if (rel.startsWith("bin/") || rel.startsWith("native-runtime/") || rel.startsWith("vz-runtime/")) continue;
  plugin[rel] = [await readFile(path), { mtime }];
}

const releaseDir = join(root, "dist/release");
const onlyLinuxAmd64 = process.argv.includes("--only-linux-amd64");
if (!onlyLinuxAmd64) {
  await rm(releaseDir, { recursive: true, force: true });
}
await mkdir(releaseDir, { recursive: true });

async function pack(name: string, files: Zippable): Promise<void> {
  const zip = zipSync(files, { level: 9 });
  await writeFile(join(releaseDir, name), zip);
  const sum = createHash("sha256").update(zip).digest("hex");
  await writeFile(join(releaseDir, `${name}.sha256`), `${sum}  ${name}\n`);
  console.log(`packed dist/release/${name} (${zip.length} bytes)`);
}

if (!onlyLinuxAmd64) {
  await pack(`mygo-music-apple-music-v${version}.zip`, plugin);
  if (Object.keys(nativeDarwinFiles).length) await pack("native-runtime-darwin-arm64.zip", nativeDarwinFiles);
  if (Object.keys(nativeWindowsFiles).length) await pack("native-runtime-windows-amd64.zip", nativeWindowsFiles);
}
if (Object.keys(nativeLinuxFiles).length) await pack("native-runtime-linux-amd64.zip", nativeLinuxFiles);

if (!onlyLinuxAmd64) {
  const helperPaths = await buildHelpers(targets);
  for (let i = 0; i < targets.length; i++) {
    const [os, arch] = targets[i];
    const program = await readFile(helperPaths[i]);
    // Unix's rwxr-xr-x in the entry's external attributes, which the app keeps.
    const attrs = (0o100755 << 16) >>> 0;
    await pack(`mygo-music-apple-music-v${version}-${os}-${arch}.zip`, {
      ...plugin,
      [`bin/${programName(os)}`]: [program, { mtime, os: 3, attrs }],
    });
  }
}
