// Lays out the complete darwin-arm64 plugin in dist/plugin: the JavaScript
// bundle, amhelper, the local amdl-vz wrapper and guest runtime, and the
// loopback sign-in window. The coordinator can copy that directory as it is.

import { execFileSync } from "node:child_process";
import { access, cp, mkdir } from "node:fs/promises";
import { join, resolve } from "node:path";
import { pathToFileURL } from "node:url";
import { buildPlugin, out, root } from "./build.ts";
import { buildHelper } from "./helper.ts";

const vzDir = resolve(process.env.WRAPPER_VZ_DIR || join(root, "../wrapper/vz"));
const signinDir = resolve(process.env.SIGNIN_WINDOW_DIR || join(root, "../amcore-go/wrapperhost/signinwindow"));
const vzDist = join(vzDir, "dist");
const signinApp = join(signinDir, "dist/Apple Music Sign-In.app");
const signIdentity = process.env.SIGN_IDENTITY || "-";

function run(command: string, args: string[]): void {
  execFileSync(command, args, { stdio: "inherit" });
}

async function exists(path: string): Promise<boolean> {
  try {
    await access(path);
    return true;
  } catch {
    return false;
  }
}

async function ensureWrapperArtifacts(): Promise<void> {
  if (!(await exists(join(vzDist, "amdl-vz")))) run("make", ["-C", vzDir, "host"]);
  if (!(await exists(join(vzDist, "Image"))) || !(await exists(join(vzDist, "amdl-vz-initramfs.cpio.gz")))) {
    run("make", ["-C", vzDir, "guest"]);
  }
}

export async function bundleVz(): Promise<void> {
  if (process.platform !== "darwin" || process.arch !== "arm64") {
    throw new Error("bundle:vz builds the darwin-arm64 plugin on macOS arm64");
  }
  await ensureWrapperArtifacts();
  run(join(signinDir, "build.sh"), []);
  await buildPlugin();

  await mkdir(join(out, "bin"), { recursive: true });
  await mkdir(join(out, "vz-runtime"), { recursive: true });
  await cp(await buildHelper("darwin", "arm64"), join(out, "bin/amhelper"));
  await cp(join(vzDist, "amdl-vz"), join(out, "bin/amdl-vz"));
  await cp(join(vzDist, "Image"), join(out, "vz-runtime/Image"));
  await cp(join(vzDist, "amdl-vz-initramfs.cpio.gz"), join(out, "vz-runtime/amdl-vz-initramfs.cpio.gz"));
  await cp(signinApp, join(out, "bin/Apple Music Sign-In.app"), { recursive: true });

  run("codesign", [
    "--force",
    "--sign",
    signIdentity,
    "--entitlements",
    join(vzDir, "entitlements.plist"),
    join(out, "bin/amdl-vz"),
  ]);
  run("codesign", ["--force", "--sign", signIdentity, join(out, "bin/Apple Music Sign-In.app")]);
  run("codesign", ["--verify", "--deep", "--strict", join(out, "bin/Apple Music Sign-In.app")]);

  for (const path of [
    "bin/amhelper",
    "bin/amdl-vz",
    "bin/Apple Music Sign-In.app/Contents/MacOS/wrapper-signin",
    "vz-runtime/Image",
    "vz-runtime/amdl-vz-initramfs.cpio.gz",
  ]) {
    if (!(await exists(join(out, path)))) throw new Error(`missing from ${out}: ${path}`);
  }
  console.log(`laid out the darwin-arm64 plugin in ${out}`);
}

if (import.meta.url === pathToFileURL(process.argv[1]).href) {
  await bundleVz();
}
