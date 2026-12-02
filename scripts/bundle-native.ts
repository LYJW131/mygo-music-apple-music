// Lays out the complete native plugin in dist/plugin using the direct native
// wrapper backend (amhelper with built-in mygo/ui sign-in window +
// native-lite-server + pinned Android runtime, no wrapper-manager):
//   - darwin-arm64 (default on macOS arm64)
//   - linux-amd64 (--platform linux-amd64, or default on Linux x64)
//   - windows-amd64 (--platform windows-amd64, or default on Windows x64)
//
// Proprietary Android .so libraries are fetched at build/release time from
// AMDL-Web/wrapper (or copied from local WRAPPER_ROOTFS_DIR / NATIVE_RUNTIME_SRC)
// and never committed to this repo.

import { execFileSync } from "node:child_process";
import { access, chmod, cp, mkdir, mkdtemp, readdir, readFile, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { pathToFileURL } from "node:url";
import { buildPlugin, out, root } from "./build.ts";
import { buildHelper } from "./helper.ts";

const NATIVE_PROTOCOL_VERSION = "2";
const REQUIRED_V2_CLI_FLAGS = ["--runtime-dir", "--base-dir", "--authenticate"] as const;

async function writeVerifiedProtocolMarker(rtDir: string, serverFile: string): Promise<void> {
  const bin = await readFile(join(rtDir, serverFile));
  for (const flag of REQUIRED_V2_CLI_FLAGS) {
    if (!bin.includes(Buffer.from(flag))) {
      throw new Error(`${join(rtDir, serverFile)} is missing protocol v2 CLI flag ${flag}; refusing to mark as v2`);
    }
  }
  const versionPath = join(rtDir, "VERSION.txt");
  if (await exists(versionPath)) {
    const versionText = await readFile(versionPath, "utf8");
    if (/\bcommit:\s*ea6afb5\b/i.test(versionText)) {
      throw new Error(`${versionPath} identifies legacy protocol v1 runtime ea6afb5; refusing to mark as v2`);
    }
  }
  await writeFile(join(rtDir, ".protocol-version"), `${NATIVE_PROTOCOL_VERSION}\n`);
}

type NativeTarget = "darwin-arm64" | "linux-amd64" | "windows-amd64";

const nativeLiteDir = resolve(process.env.NATIVE_LITE_DIR || join(root, "../native-lite"));
const nativeDistDir = process.env.NATIVE_DIST_DIR ? resolve(process.env.NATIVE_DIST_DIR) : "";
const signIdentity = process.env.SIGN_IDENTITY || "-";

function run(command: string, args: string[], cwd?: string, env?: NodeJS.ProcessEnv): void {
  execFileSync(command, args, { stdio: "inherit", cwd, env: env ? { ...process.env, ...env } : process.env });
}

async function exists(path: string): Promise<boolean> {
  try {
    await access(path);
    return true;
  } catch {
    return false;
  }
}

function resolveTargetPlatform(): NativeTarget {
  const flagIdx = process.argv.indexOf("--platform");
  const raw =
    (flagIdx >= 0 && process.argv[flagIdx + 1]) ||
    process.env.TARGET_PLATFORM ||
    (process.platform === "win32" && process.arch === "x64"
      ? "windows-amd64"
      : `${process.platform}-${process.arch === "x64" ? "amd64" : process.arch}`);
  if (raw === "darwin-arm64" || raw === "darwin/arm64") return "darwin-arm64";
  if (raw === "linux-amd64" || raw === "linux/amd64") return "linux-amd64";
  if (raw === "windows-amd64" || raw === "windows/amd64") return "windows-amd64";
  throw new Error(
    `unsupported native bundle target ${raw}; use --platform darwin-arm64, linux-amd64, or windows-amd64`,
  );
}

async function bundleDarwinArm64(): Promise<void> {
  if (process.platform !== "darwin" || process.arch !== "arm64") {
    throw new Error("bundle:native for darwin-arm64 requires macOS arm64");
  }
  const stage = await mkdtemp(join(tmpdir(), "mygo-native-bundle-"));
  try {
    let nativeBuildDir = resolve(process.env.NATIVE_BUILD_DIR || join(nativeLiteDir, "macos/inkcitrus/build"));
    if (!(await exists(join(nativeBuildDir, "core-loader")))) {
      const buildScript = join(nativeLiteDir, "macos/scripts/build-macos-arm64.sh");
      if (await exists(buildScript)) {
        nativeBuildDir = join(stage, "native-build");
        run(buildScript, [nativeBuildDir]);
      } else {
        throw new Error(`missing native-lite core-loader at ${join(nativeBuildDir, "core-loader")}`);
      }
    }
    const runtimeSrcRaw = process.env.NATIVE_RUNTIME_SRC || "";
    const defaultRuntimeDir = join(nativeLiteDir, "macos/inkcitrus/native/macos/android-arm64");
    const nativeRuntimeSrc =
      runtimeSrcRaw === "download"
        ? "download"
        : runtimeSrcRaw
          ? resolve(runtimeSrcRaw)
          : (await exists(defaultRuntimeDir))
            ? defaultRuntimeDir
            : "download";

    const pkgOut = join(stage, "pkg");
    run(join(nativeLiteDir, "macos/scripts/package-macos-arm64.sh"), [nativeBuildDir, nativeRuntimeSrc, pkgOut]);
    const pkgDir = join(pkgOut, "native-lite-macos-arm64");

    await buildPlugin();

    await rm(join(out, "vz-runtime"), { recursive: true, force: true });
    await rm(join(out, "bin"), { recursive: true, force: true });
    await rm(join(out, "native-runtime"), { recursive: true, force: true });
    await mkdir(join(out, "bin"), { recursive: true });
    await mkdir(join(out, "native-runtime"), { recursive: true });

    await cp(await buildHelper("darwin", "arm64"), join(out, "bin/amhelper"));
    await cp(pkgDir, join(out, "native-runtime"), { recursive: true });
    await writeVerifiedProtocolMarker(join(out, "native-runtime"), "native-lite-server");

    await chmod(join(out, "bin/amhelper"), 0o755);
    await chmod(join(out, "native-runtime/native-lite-server"), 0o755);

    run("codesign", ["--force", "--sign", signIdentity, join(out, "bin/amhelper")]);
    run("codesign", ["--force", "--sign", signIdentity, join(out, "native-runtime/native-lite-server")]);

    for (const rel of ["bin/amhelper", "native-runtime/native-lite-server", "native-runtime/runtime/wrapper-main"]) {
      if (!(await exists(join(out, rel)))) throw new Error(`missing from ${out}: ${rel}`);
    }
    console.log(`laid out the darwin-arm64 native plugin in ${out}`);
  } finally {
    await rm(stage, { recursive: true, force: true });
  }
}

async function bundleLinuxAmd64(): Promise<void> {
  const stage = await mkdtemp(join(tmpdir(), "mygo-linux-native-bundle-"));
  try {
    let pkgDir = nativeDistDir;
    if (!pkgDir) {
      let nativeBuildDir = resolve(process.env.NATIVE_BUILD_DIR || join(nativeLiteDir, "linux/runtime/linux-amd64"));
      if (!(await exists(join(nativeBuildDir, "native-lite-server")))) {
        if (process.platform === "linux" && process.arch === "x64") {
          const workDir = join(stage, "native-work");
          nativeBuildDir = join(stage, "native-build");
          run(join(nativeLiteDir, "linux/scripts/build-linux-amd64.sh"), [workDir, nativeBuildDir]);
        } else {
          throw new Error(`missing native-lite-server at ${join(nativeBuildDir, "native-lite-server")}`);
        }
      }
      const runtimeSrc = process.env.NATIVE_RUNTIME_SRC || "download";
      const pkgOut = join(stage, "pkg");
      run(join(nativeLiteDir, "linux/scripts/package-linux-amd64.sh"), [
        nativeBuildDir,
        runtimeSrc === "download" ? "download" : resolve(runtimeSrc),
        pkgOut,
      ]);
      pkgDir = join(pkgOut, "native-lite-linux-amd64");
    }

    await buildPlugin();
    await rm(join(out, "vz-runtime"), { recursive: true, force: true });
    await rm(join(out, "bin"), { recursive: true, force: true });
    await rm(join(out, "native-runtime"), { recursive: true, force: true });
    await mkdir(join(out, "bin"), { recursive: true });
    await mkdir(join(out, "native-runtime"), { recursive: true });

    await cp(await buildHelper("linux", "amd64"), join(out, "bin/amhelper"));
    await cp(pkgDir, join(out, "native-runtime"), { recursive: true });
    await writeVerifiedProtocolMarker(join(out, "native-runtime"), "native-lite-server");

    await chmod(join(out, "bin/amhelper"), 0o755);
    await chmod(join(out, "native-runtime/native-lite-server"), 0o755);

    for (const rel of [
      "bin/amhelper",
      "native-runtime/native-lite-server",
      "native-runtime/libdrm_client.so",
      "native-runtime/libhybris-core.so",
      "native-runtime/hybris-linker/q.so",
      "native-runtime/rootfs/system/lib64/libCoreFP.so",
    ]) {
      if (!(await exists(join(out, rel)))) throw new Error(`missing from ${out}: ${rel}`);
    }
    console.log(`laid out the linux-amd64 native plugin in ${out}`);
  } finally {
    await rm(stage, { recursive: true, force: true });
  }
}

async function resolveWindowsRuntimeSrc(): Promise<string> {
  for (const cand of [
    process.env.NATIVE_DIST_DIR,
    process.env.NATIVE_RUNTIME_DIR,
    join(nativeLiteDir, "windows/dist/windows-amd64"),
    join(nativeLiteDir, "windows/runtime/windows-amd64"),
  ]) {
    if (cand && (await exists(join(cand, "native-lite-server.exe")))) {
      return resolve(cand);
    }
  }
  throw new Error("missing Windows native-lite-server.exe; set NATIVE_DIST_DIR or NATIVE_RUNTIME_DIR");
}

function findPythonCommand(): string {
  for (const cand of [process.env.PYTHON, "python3", "python"]) {
    if (!cand) continue;
    try {
      execFileSync(cand, ["--version"], { stdio: "ignore" });
      return cand;
    } catch {
      // try next
    }
  }
  throw new Error("python3/python is required to fetch and slim Android x86_64 .so libraries");
}

const WINDOWS_REQUIRED_NOTICES: readonly (readonly [srcRel: string, dstName: string])[] = [
  ["LICENSE", "LICENSE"],
  ["third_party/THIRD_PARTY.md", "THIRD_PARTY.md"],
  ["third_party/LICENSE.Adam", "LICENSE.Adam"],
  ["third_party/LICENSE.cJSON", "LICENSE.cJSON"],
  ["third_party/LICENSE.cpp-httplib", "LICENSE.cpp-httplib"],
  ["third_party/dobby/LICENSE", "LICENSE.Dobby"],
  ["third_party/libhybris-win/LICENSE.Apache2", "LICENSE.Apache2"],
  ["third_party/libhybris-win/LICENSE.BSD-2", "LICENSE.BSD-2"],
  ["third_party/libhybris-win/LICENSE.BSD-3", "LICENSE.BSD-3"],
  ["third_party/libhybris-win/LICENSE.BSD-4", "LICENSE.BSD-4"],
  ["third_party/libhybris-win/LICENSE.GPL3", "LICENSE.GPL3"],
  ["third_party/libhybris-win/LICENSE.ISC", "LICENSE.ISC"],
  ["third_party/libhybris-win/LICENSE.LGPLv21", "LICENSE.LGPLv21"],
  ["third_party/libhybris-win/LICENSE.MIT", "LICENSE.MIT"],
];

// Mirrors native-lite/windows/scripts/package-windows-amd64.sh so raw runtime
// directories without pre-packaged notices/ still ship every required license.
export async function copyWindowsNotices(rtSrc: string, nativeLiteRoot: string, noticesOut: string): Promise<void> {
  await mkdir(noticesOut, { recursive: true });
  const noticesSrc = join(rtSrc, "notices");
  if (await exists(noticesSrc)) {
    await cp(noticesSrc, noticesOut, { recursive: true });
    return;
  }

  for (const [srcRel, dstName] of WINDOWS_REQUIRED_NOTICES) {
    const src = join(nativeLiteRoot, srcRel);
    if (!(await exists(src))) {
      throw new Error(`missing required license/notice: ${src}`);
    }
    await cp(src, join(noticesOut, dstName));
  }

  const dobbyVersion = join(nativeLiteRoot, "third_party/dobby/VERSION.native-lite");
  if (await exists(dobbyVersion)) {
    await cp(dobbyVersion, join(noticesOut, "Dobby.VERSION.native-lite"));
  }

  const copiedHybris = new Set(
    WINDOWS_REQUIRED_NOTICES.filter(([srcRel]) => srcRel.startsWith("third_party/libhybris-win/")).map(
      ([, dstName]) => dstName,
    ),
  );
  const hybrisDir = join(nativeLiteRoot, "third_party/libhybris-win");
  for (const ent of await readdir(hybrisDir)) {
    if (ent.startsWith("LICENSE.") && !copiedHybris.has(ent)) {
      await cp(join(hybrisDir, ent), join(noticesOut, ent));
    }
  }
}

async function bundleWindowsAmd64(): Promise<void> {
  const rtSrc = await resolveWindowsRuntimeSrc();
  for (const rel of ["native-lite-server.exe", "libdrm_client.dll", "libhybris-core.dll", "hybris-linker/q.so"]) {
    if (!(await exists(join(rtSrc, rel)))) {
      throw new Error(`missing Windows runtime artifact: ${join(rtSrc, rel)}`);
    }
  }

  const ucrtBin = process.env.UCRT_BIN || "/ucrt64/bin";
  await buildPlugin();

  await rm(join(out, "vz-runtime"), { recursive: true, force: true });
  await rm(join(out, "bin"), { recursive: true, force: true });
  await rm(join(out, "native-runtime"), { recursive: true, force: true });
  await mkdir(join(out, "bin"), { recursive: true });
  await mkdir(join(out, "native-runtime/hybris-linker"), { recursive: true });
  await mkdir(join(out, "native-runtime/notices"), { recursive: true });
  await mkdir(join(out, "native-runtime/rootfs/system/lib64"), { recursive: true });

  await cp(await buildHelper("windows", "amd64"), join(out, "bin/amhelper.exe"));

  await cp(join(rtSrc, "native-lite-server.exe"), join(out, "native-runtime/native-lite-server.exe"));
  await cp(join(rtSrc, "libdrm_client.dll"), join(out, "native-runtime/libdrm_client.dll"));
  await cp(join(rtSrc, "libhybris-core.dll"), join(out, "native-runtime/libhybris-core.dll"));
  await cp(join(rtSrc, "hybris-linker/q.so"), join(out, "native-runtime/hybris-linker/q.so"));

  for (const dll of ["libstdc++-6.dll", "libgcc_s_seh-1.dll", "libwinpthread-1.dll"]) {
    const fromRT = join(rtSrc, dll);
    const fromUCRT = join(ucrtBin, dll);
    const src = (await exists(fromRT)) ? fromRT : (await exists(fromUCRT)) ? fromUCRT : "";
    if (!src) throw new Error(`missing MinGW runtime DLL: ${dll}`);
    await cp(src, join(out, "native-runtime", dll));
  }

  await copyWindowsNotices(rtSrc, nativeLiteDir, join(out, "native-runtime/notices"));

  const py = findPythonCommand();
  const fetchArgs = [
    join(nativeLiteDir, "windows/scripts/fetch-wrapper-lib64.py"),
    join(out, "native-runtime/rootfs/system/lib64"),
  ];
  const localRootfs =
    process.env.WRAPPER_ROOTFS_DIR ||
    ((await exists(join(root, "../wrapper/rootfs/system/lib64"))) ? join(root, "../wrapper/rootfs/system/lib64") : "");
  if (localRootfs) fetchArgs.push("--from-dir", localRootfs);
  run(py, fetchArgs);
  await writeVerifiedProtocolMarker(join(out, "native-runtime"), "native-lite-server.exe");

  for (const rel of [
    "bin/amhelper.exe",
    "native-runtime/native-lite-server.exe",
    "native-runtime/libdrm_client.dll",
    "native-runtime/libhybris-core.dll",
    "native-runtime/hybris-linker/q.so",
    "native-runtime/rootfs/system/lib64/libandroidappmusic.so",
    "native-runtime/rootfs/system/lib64/libdl.so",
  ]) {
    if (!(await exists(join(out, rel)))) throw new Error(`missing from ${out}: ${rel}`);
  }
  console.log(`laid out the windows-amd64 native plugin in ${out}`);
}

export async function bundleNative(target: NativeTarget = resolveTargetPlatform()): Promise<void> {
  if (target === "darwin-arm64") {
    await bundleDarwinArm64();
    return;
  }
  if (target === "linux-amd64") {
    await bundleLinuxAmd64();
    return;
  }
  await bundleWindowsAmd64();
}

if (process.argv[1] && import.meta.url === pathToFileURL(process.argv[1]).href) {
  await bundleNative();
}
