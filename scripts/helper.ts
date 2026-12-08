// Builds amhelper, the pure-Go (CGO_ENABLED=0) native Apple Music playback
// engine, for all 6 desktop platforms: dist/helper/<os>-<arch>/amhelper[.exe].
// With --here, builds only for this machine into dist/plugin/bin/.

import { spawn } from "node:child_process";
import { cp, mkdir, rm } from "node:fs/promises";
import { availableParallelism } from "node:os";
import { join } from "node:path";
import { pathToFileURL } from "node:url";
import { out, root } from "./build.ts";

/** The platforms the releases carry amhelper for, as Go and MyGo Music name them. */
export const targets = [
  ["darwin", "arm64"],
  ["darwin", "amd64"],
  ["linux", "amd64"],
  ["linux", "arm64"],
  ["windows", "amd64"],
  ["windows", "arm64"],
] as const;

export const helperDir = join(root, "dist/helper");

export const programName = (os: string) => (os === "windows" ? "amhelper.exe" : "amhelper");

function go(args: string[], env: Record<string, string> = {}): Promise<void> {
  return new Promise((resolve, reject) => {
    const child = spawn("go", args, {
      cwd: join(root, "helper"),
      stdio: "inherit",
      env: { ...process.env, CGO_ENABLED: "0", ...env },
    });
    child.on("error", reject);
    child.on("close", (code, signal) => {
      if (code === 0) resolve();
      else reject(new Error(`go ${args.join(" ")} failed (${signal ? `signal ${signal}` : `exit ${code}`})`));
    });
  });
}

/** Builds amhelper for os/arch and returns its path. */
export async function buildHelper(os: string, arch: string): Promise<string> {
  const dir = join(helperDir, `${os}-${arch}`);
  await mkdir(dir, { recursive: true });
  const path = join(dir, programName(os));
  // -trimpath and empty build ID for reproducible binaries across builds.
  await go(["build", "-trimpath", "-ldflags=-s -w -buildid=", "-o", path, "."], { GOOS: os, GOARCH: arch });
  return path;
}

/** Builds amhelper for every target in parallel with bounded concurrency. */
export async function buildHelpers(
  list: ReadonlyArray<readonly [string, string]> = targets,
  concurrency = Math.min(4, Math.max(1, availableParallelism())),
): Promise<string[]> {
  const results = new Array<string>(list.length);
  let next = 0;
  async function worker(): Promise<void> {
    while (next < list.length) {
      const idx = next++;
      const [os, arch] = list[idx];
      results[idx] = await buildHelper(os, arch);
    }
  }
  await Promise.all(Array.from({ length: Math.min(concurrency, list.length) }, () => worker()));
  return results;
}

const goNames: Record<string, string> = { x64: "amd64", arm64: "arm64", win32: "windows" };

if (import.meta.url === pathToFileURL(process.argv[1]).href) {
  if (process.argv.includes("--here")) {
    const os = goNames[process.platform] ?? process.platform;
    const arch = goNames[process.arch] ?? process.arch;
    const path = await buildHelper(os, arch);
    await mkdir(join(out, "bin"), { recursive: true });
    await cp(path, join(out, "bin", programName(os)));
    console.log(`built ${join(out, "bin", programName(os))}`);
  } else {
    await rm(helperDir, { recursive: true, force: true });
    await buildHelpers(targets);
    console.log(`built amhelper for ${targets.length} platforms in ${helperDir}`);
  }
}
