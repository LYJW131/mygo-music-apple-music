// Lays out the complete darwin-arm64 or linux-amd64 plugin in dist/plugin
// using the native wrapper backend (wrapper-manager + native-lite-server +
// locked Android runtime) instead of the Virtualization.framework Linux VM.

import { execFileSync } from "node:child_process";
import { access, chmod, cp, mkdir, mkdtemp, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { pathToFileURL } from "node:url";
import { buildPlugin, out, root } from "./build.ts";
import { buildHelper } from "./helper.ts";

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

function targetPlatform(): "darwin-arm64" | "linux-amd64" {
  const idx = process.argv.indexOf("--platform");
  const raw =
    (idx >= 0 ? process.argv[idx + 1] : "") ||
    process.env.TARGET_PLATFORM ||
    `${process.platform}-${process.arch === "x64" ? "amd64" : process.arch}`;
  if (raw === "darwin-arm64" || raw === "linux-amd64") return raw;
  throw new Error(`bundle:native supports darwin-arm64 and linux-amd64, not ${raw}`);
}

export async function bundleNative(platform = targetPlatform()): Promise<void> {
  const stage = await mkdtemp(join(tmpdir(), "mygo-native-bundle-"));
  try {
    if (platform === "darwin-arm64") {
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
      return;
    }

    // linux-amd64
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

if (import.meta.url === pathToFileURL(process.argv[1]).href) {
  await bundleNative();
}
