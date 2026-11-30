// Lays out the complete native plugin in dist/plugin using the native wrapper
// backend (wrapper-manager + native-lite-server + pinned Android runtime):
//   - darwin-arm64 (default on macOS arm64)
//   - linux-amd64 (--platform linux-amd64, or default on Linux x64)
//   - windows-amd64 (--platform windows-amd64, or default on Windows x64)
//
// Proprietary Android .so libraries are fetched at build/release time from
// AMDL-Web/wrapper (or copied from local WRAPPER_ROOTFS_DIR / NATIVE_RUNTIME_SRC)
// and never committed to this repo.

import { execFileSync } from "node:child_process";
import { access, chmod, cp, mkdir, mkdtemp, readdir, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { pathToFileURL } from "node:url";
import { buildPlugin, out, root } from "./build.ts";
import { buildHelper } from "./helper.ts";

type NativeTarget = "darwin-arm64" | "linux-amd64" | "windows-amd64";

const managerDir = resolve(process.env.WRAPPER_MANAGER_DIR || join(root, "../wrapper/manager"));
const nativeLiteDir = resolve(process.env.NATIVE_LITE_DIR || join(root, "../native-lite"));
const nativeDistDir = process.env.NATIVE_DIST_DIR ? resolve(process.env.NATIVE_DIST_DIR) : "";
const signinDir = resolve(process.env.SIGNIN_WINDOW_DIR || join(root, "../amcore-go/wrapperhost/signinwindow"));
const signinApp = join(signinDir, "dist/Apple Music Sign-In.app");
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
  const nativeBuildDir = resolve(process.env.NATIVE_BUILD_DIR || join(nativeLiteDir, "macos/inkcitrus/build"));
  const nativeRuntimeSrc = resolve(
    process.env.NATIVE_RUNTIME_SRC || join(nativeLiteDir, "macos/inkcitrus/native/macos/android-arm64"),
  );
  if (!(await exists(join(nativeBuildDir, "core-loader")))) {
    throw new Error(`missing native-lite core-loader at ${join(nativeBuildDir, "core-loader")}`);
  }

  const stage = await mkdtemp(join(tmpdir(), "mygo-native-bundle-"));
  try {
    const managerOut = join(stage, "wrapper-manager");
    run("go", ["build", "-o", managerOut, "."], managerDir, {
      CGO_ENABLED: "0",
      GOOS: "darwin",
      GOARCH: "arm64",
    });

    const pkgOut = join(stage, "pkg");
    run(join(nativeLiteDir, "macos/scripts/package-macos-arm64.sh"), [nativeBuildDir, nativeRuntimeSrc, pkgOut]);
    const pkgDir = join(pkgOut, "native-lite-macos-arm64");

    run(join(signinDir, "build.sh"), []);
    await buildPlugin();

    await rm(join(out, "vz-runtime"), { recursive: true, force: true });
    await rm(join(out, "bin/amdl-vz"), { force: true });
    await rm(join(out, "native-runtime"), { recursive: true, force: true });
    await mkdir(join(out, "bin"), { recursive: true });
    await mkdir(join(out, "native-runtime"), { recursive: true });

    await cp(await buildHelper("darwin", "arm64"), join(out, "bin/amhelper"));
    await cp(managerOut, join(out, "bin/wrapper-manager"));
    await cp(pkgDir, join(out, "native-runtime"), { recursive: true });
    await cp(signinApp, join(out, "bin/Apple Music Sign-In.app"), { recursive: true });

    await chmod(join(out, "bin/wrapper-manager"), 0o755);
    await chmod(join(out, "native-runtime/native-lite-server"), 0o755);

    run("codesign", ["--force", "--sign", signIdentity, join(out, "bin/wrapper-manager")]);
    run("codesign", ["--force", "--sign", signIdentity, join(out, "native-runtime/native-lite-server")]);
    run("codesign", ["--force", "--sign", signIdentity, join(out, "bin/Apple Music Sign-In.app")]);
    run("codesign", ["--verify", "--deep", "--strict", join(out, "bin/Apple Music Sign-In.app")]);

    for (const rel of [
      "bin/amhelper",
      "bin/wrapper-manager",
      "bin/Apple Music Sign-In.app/Contents/MacOS/wrapper-signin",
      "native-runtime/native-lite-server",
      "native-runtime/runtime/wrapper-main",
    ]) {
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
    const managerOut = join(stage, "wrapper-manager");
    run("go", ["build", "-trimpath", "-ldflags=-s -w", "-o", managerOut, "."], managerDir, {
      CGO_ENABLED: "0",
      GOOS: "linux",
      GOARCH: "amd64",
    });

    let pkgDir = nativeDistDir;
    if (!pkgDir) {
      let nativeBuildDir = resolve(process.env.NATIVE_BUILD_DIR || join(nativeLiteDir, "runtime/linux-amd64"));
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
    await rm(join(out, "bin/amdl-vz"), { force: true });
    await rm(join(out, "bin/Apple Music Sign-In.app"), { recursive: true, force: true });
    await rm(join(out, "native-runtime"), { recursive: true, force: true });
    await mkdir(join(out, "bin"), { recursive: true });
    await mkdir(join(out, "native-runtime"), { recursive: true });

    await cp(await buildHelper("linux", "amd64"), join(out, "bin/amhelper"));
    await cp(managerOut, join(out, "bin/wrapper-manager"));
    await cp(pkgDir, join(out, "native-runtime"), { recursive: true });

    await chmod(join(out, "bin/amhelper"), 0o755);
    await chmod(join(out, "bin/wrapper-manager"), 0o755);
    await chmod(join(out, "native-runtime/native-lite-server"), 0o755);

    for (const rel of [
      "bin/amhelper",
      "bin/wrapper-manager",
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

async function bundleWindowsAmd64(): Promise<void> {
  const rtSrc = await resolveWindowsRuntimeSrc();
  for (const rel of ["native-lite-server.exe", "libdrm_client.dll", "libhybris-core.dll", "hybris-linker/q.so"]) {
    if (!(await exists(join(rtSrc, rel)))) {
      throw new Error(`missing Windows runtime artifact: ${join(rtSrc, rel)}`);
    }
  }

  const ucrtBin = process.env.UCRT_BIN || "/ucrt64/bin";
  const stage = await mkdtemp(join(tmpdir(), "mygo-win-native-bundle-"));
  try {
    const managerOut = join(stage, "wrapper-manager.exe");
    run("go", ["build", "-trimpath", "-ldflags=-s -w", "-o", managerOut, "."], managerDir, {
      CGO_ENABLED: "0",
      GOOS: "windows",
      GOARCH: "amd64",
    });

    await buildPlugin();

    await rm(join(out, "vz-runtime"), { recursive: true, force: true });
    await rm(join(out, "bin"), { recursive: true, force: true });
    await rm(join(out, "native-runtime"), { recursive: true, force: true });
    await mkdir(join(out, "bin"), { recursive: true });
    await mkdir(join(out, "native-runtime/hybris-linker"), { recursive: true });
    await mkdir(join(out, "native-runtime/notices"), { recursive: true });
    await mkdir(join(out, "native-runtime/rootfs/system/lib64"), { recursive: true });

    await cp(await buildHelper("windows", "amd64"), join(out, "bin/amhelper.exe"));
    await cp(managerOut, join(out, "bin/wrapper-manager.exe"));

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

    const noticesSrc = join(rtSrc, "notices");
    if (await exists(noticesSrc)) {
      await cp(noticesSrc, join(out, "native-runtime/notices"), { recursive: true });
    } else {
      const thirdParty = join(nativeLiteDir, "windows/third_party");
      for (const rel of ["LICENSE.Adam", "THIRD_PARTY.md", "dobby/LICENSE", "dobby/VERSION.native-lite"]) {
        const p = join(thirdParty, rel);
        if (await exists(p)) await cp(p, join(out, "native-runtime/notices", rel.replace(/\//g, ".")));
      }
      const hybrisDir = join(thirdParty, "libhybris-win");
      if (await exists(hybrisDir)) {
        for (const ent of await readdir(hybrisDir)) {
          if (ent.startsWith("LICENSE.")) {
            await cp(join(hybrisDir, ent), join(out, "native-runtime/notices", ent));
          }
        }
      }
    }

    const py = findPythonCommand();
    const fetchArgs = [
      join(nativeLiteDir, "windows/scripts/fetch-wrapper-lib64.py"),
      join(out, "native-runtime/rootfs/system/lib64"),
    ];
    const localRootfs =
      process.env.WRAPPER_ROOTFS_DIR ||
      ((await exists(join(root, "../wrapper/rootfs/system/lib64")))
        ? join(root, "../wrapper/rootfs/system/lib64")
        : "");
    if (localRootfs) fetchArgs.push("--from-dir", localRootfs);
    run(py, fetchArgs);

    for (const rel of [
      "bin/amhelper.exe",
      "bin/wrapper-manager.exe",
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
  } finally {
    await rm(stage, { recursive: true, force: true });
  }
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

if (import.meta.url === pathToFileURL(process.argv[1]).href) {
  await bundleNative();
}
