import assert from "node:assert/strict";
import { mkdir, mkdtemp, readdir, readFile, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { dirname, join } from "node:path";
import { test } from "node:test";
import { copyWindowsNotices } from "../scripts/bundle-native.ts";

const REQUIRED_FIXTURE_FILES = [
  "LICENSE",
  "third_party/THIRD_PARTY.md",
  "third_party/LICENSE.Adam",
  "third_party/LICENSE.cJSON",
  "third_party/LICENSE.cpp-httplib",
  "third_party/dobby/LICENSE",
  "third_party/libhybris-win/LICENSE.Apache2",
  "third_party/libhybris-win/LICENSE.BSD-2",
  "third_party/libhybris-win/LICENSE.BSD-3",
  "third_party/libhybris-win/LICENSE.BSD-4",
  "third_party/libhybris-win/LICENSE.GPL3",
  "third_party/libhybris-win/LICENSE.ISC",
  "third_party/libhybris-win/LICENSE.LGPLv21",
  "third_party/libhybris-win/LICENSE.MIT",
];

async function seedFile(root: string, rel: string, content = rel): Promise<void> {
  const full = join(root, rel);
  await mkdir(dirname(full), { recursive: true });
  await writeFile(full, content);
}

test("copyWindowsNotices copies root third_party licenses with package-windows-amd64 naming", async () => {
  const stage = await mkdtemp(join(tmpdir(), "bundle-native-test-"));
  try {
    const rtSrc = join(stage, "runtime");
    const nativeLiteRoot = join(stage, "native-lite");
    const noticesOut = join(stage, "out/notices");
    await mkdir(rtSrc, { recursive: true });

    for (const rel of REQUIRED_FIXTURE_FILES) {
      await seedFile(nativeLiteRoot, rel, `content:${rel}`);
    }
    await seedFile(nativeLiteRoot, "third_party/dobby/VERSION.native-lite", "dobby-ver");
    await seedFile(nativeLiteRoot, "third_party/libhybris-win/LICENSE.Extra", "extra-lic");

    await copyWindowsNotices(rtSrc, nativeLiteRoot, noticesOut);

    const files = (await readdir(noticesOut)).sort();
    assert.deepEqual(files, [
      "Dobby.VERSION.native-lite",
      "LICENSE",
      "LICENSE.Adam",
      "LICENSE.Apache2",
      "LICENSE.BSD-2",
      "LICENSE.BSD-3",
      "LICENSE.BSD-4",
      "LICENSE.Dobby",
      "LICENSE.Extra",
      "LICENSE.GPL3",
      "LICENSE.ISC",
      "LICENSE.LGPLv21",
      "LICENSE.MIT",
      "LICENSE.cJSON",
      "LICENSE.cpp-httplib",
      "THIRD_PARTY.md",
    ]);
    assert.equal(await readFile(join(noticesOut, "LICENSE"), "utf8"), "content:LICENSE");
    assert.equal(await readFile(join(noticesOut, "LICENSE.Dobby"), "utf8"), "content:third_party/dobby/LICENSE");
    assert.equal(await readFile(join(noticesOut, "Dobby.VERSION.native-lite"), "utf8"), "dobby-ver");
    assert.equal(await readFile(join(noticesOut, "LICENSE.cJSON"), "utf8"), "content:third_party/LICENSE.cJSON");
    assert.equal(
      await readFile(join(noticesOut, "LICENSE.cpp-httplib"), "utf8"),
      "content:third_party/LICENSE.cpp-httplib",
    );
  } finally {
    await rm(stage, { recursive: true, force: true });
  }
});

test("copyWindowsNotices succeeds when optional dobby VERSION.native-lite is absent", async () => {
  const stage = await mkdtemp(join(tmpdir(), "bundle-native-test-"));
  try {
    const rtSrc = join(stage, "runtime");
    const nativeLiteRoot = join(stage, "native-lite");
    const noticesOut = join(stage, "out/notices");
    await mkdir(rtSrc, { recursive: true });

    for (const rel of REQUIRED_FIXTURE_FILES) {
      await seedFile(nativeLiteRoot, rel);
    }

    await copyWindowsNotices(rtSrc, nativeLiteRoot, noticesOut);
    const files = await readdir(noticesOut);
    assert.ok(files.includes("LICENSE.Dobby"));
    assert.ok(!files.includes("Dobby.VERSION.native-lite"));
  } finally {
    await rm(stage, { recursive: true, force: true });
  }
});

test("copyWindowsNotices fails when a required license is missing", async () => {
  const stage = await mkdtemp(join(tmpdir(), "bundle-native-test-"));
  try {
    const rtSrc = join(stage, "runtime");
    const nativeLiteRoot = join(stage, "native-lite");
    const noticesOut = join(stage, "out/notices");
    await mkdir(rtSrc, { recursive: true });

    for (const rel of REQUIRED_FIXTURE_FILES) {
      if (rel === "third_party/LICENSE.cJSON") continue;
      await seedFile(nativeLiteRoot, rel);
    }

    await assert.rejects(
      () => copyWindowsNotices(rtSrc, nativeLiteRoot, noticesOut),
      /missing required license\/notice:.*LICENSE\.cJSON/,
    );
  } finally {
    await rm(stage, { recursive: true, force: true });
  }
});

test("copyWindowsNotices prefers pre-packaged rtSrc/notices when present", async () => {
  const stage = await mkdtemp(join(tmpdir(), "bundle-native-test-"));
  try {
    const rtSrc = join(stage, "runtime");
    const noticesOut = join(stage, "out/notices");
    await seedFile(rtSrc, "notices/PINS.txt", "pinned");
    await seedFile(rtSrc, "notices/LICENSE.Dobby", "prepackaged-dobby");

    await copyWindowsNotices(rtSrc, join(stage, "nonexistent-native-lite"), noticesOut);

    const files = (await readdir(noticesOut)).sort();
    assert.deepEqual(files, ["LICENSE.Dobby", "PINS.txt"]);
    assert.equal(await readFile(join(noticesOut, "PINS.txt"), "utf8"), "pinned");
  } finally {
    await rm(stage, { recursive: true, force: true });
  }
});
