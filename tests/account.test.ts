// Native Apple ID sign-in, session restoration, background token renewal,
// and 401/403 token refresh speaking the amhelper --remote JSONL stdio RPC.

import assert from "node:assert/strict";
import { test } from "node:test";

const storage = new Map<string, unknown>();
const settings: Record<string, string> = {};

let activeToken = "";
let configuredUserToken = "";
let nextRefresh = 0;
let tokenErr: { code: string; message: string } | null = null;
const accepted = new Set(["tok1", "tok2", "tok3", "tokManual"]);
const asked: string[] = [];
const configures: Record<string, unknown>[] = [];

function makeMockHelper(): HostProcess {
  const outLines: string[] = [];
  const waiters: ((line: string | null) => void)[] = [];
  const push = (obj: unknown) => {
    const line = JSON.stringify(obj);
    const w = waiters.shift();
    if (w) w(line);
    else outLines.push(line);
  };
  return {
    pid: 1,
    write: (text) => {
      for (const raw of text.split("\n")) {
        if (!raw.trim()) continue;
        const req = JSON.parse(raw) as { id: number; method: string; params?: Record<string, any> };
        if (req.method === "hello") {
          push({
            id: req.id,
            ok: true,
            result: {
              version: "2",
              platform: "darwin",
              arch: "arm64",
              nativeSupported: true,
            },
          });
        } else if (req.method === "configure") {
          configures.push(req.params ?? {});
          configuredUserToken = String(req.params?.userToken ?? "");
          push({ id: req.id, ok: true, result: { ok: true } });
        } else if (req.method === "token") {
          asked.push(req.params?.refresh ? "token refresh" : "token");
          if (tokenErr) {
            push({ id: req.id, ok: false, error: tokenErr });
          } else if (!activeToken) {
            push({ id: req.id, ok: false, error: { code: "signIn", message: "Sign in with your Apple ID again." } });
          } else {
            push({
              id: req.id,
              ok: true,
              result: {
                token: activeToken,
                region: "jp",
                account: "user@apple.com",
                accountId: "acct-1",
                next: nextRefresh,
                source: "native",
              },
            });
          }
        } else if (req.method === "nativeSignIn") {
          asked.push("nativeSignIn");
          activeToken = "tok1";
          push({
            id: req.id,
            ok: true,
            result: {
              signedIn: true,
              token: "tok1",
              region: "jp",
              account: "user@apple.com",
              accountId: "acct-1",
              next: nextRefresh,
            },
          });
        } else if (req.method === "signOut") {
          asked.push("signOut");
          push({ id: req.id, ok: true, result: { ok: true } });
        } else if (req.method === "ampStorefront" || req.method === "ampProfile" || req.method === "ampLibrarySongs") {
          const user = configuredUserToken;
          asked.push(`${req.method} ${user}`);
          if (!accepted.has(user)) {
            push({
              id: req.id,
              ok: false,
              error: { code: "signIn", message: "Apple Music didn't accept the sign-in. Sign in again." },
            });
            continue;
          }
          if (req.method === "ampStorefront") {
            push({ id: req.id, ok: true, result: { id: "jp", defaultLanguageTag: "ja" } });
          } else if (req.method === "ampProfile") {
            push({ id: req.id, ok: true, result: { name: user, subscriptionActive: true } });
          } else {
            push({ id: req.id, ok: true, result: { tracks: [], more: false } });
          }
        } else {
          push({ id: req.id, ok: true, result: { ok: true } });
        }
      }
    },
    closeStdin: () => {},
    readLine: () => (outLines.length ? Promise.resolve(outLines.shift()!) : new Promise((r) => waiters.push(r))),
    wait: () => new Promise<number>(() => {}),
    kill: () => {},
    errorOutput: () => "",
  };
}

(globalThis as { host?: Host }).host = {
  platform: "darwin",
  arch: "arm64",
  dir: "/plugin",
  dataDir: "/data",
  storage: {
    get: <T>(k: string) => (storage.has(k) ? (structuredClone(storage.get(k)) as T) : undefined),
    set: (k, v) => void storage.set(k, structuredClone(v)),
    remove: (k) => void storage.delete(k),
  },
  setting: (key) => settings[key] ?? "",
  t: (text) => text,
  language: () => "en",
  removeDataDir: () => {},
  openURL: () => {},
  spawn: () => makeMockHelper(),
};

const { account, signIn, signOut, resetAccountSync } = await import("../src/account.ts");
const { ampCall } = await import("../src/api.ts");

const reset = () => {
  for (const key of Object.keys(settings)) delete settings[key];
  storage.clear();
  activeToken = "";
  configuredUserToken = "";
  nextRefresh = 0;
  tokenErr = null;
  accepted.clear();
  for (const token of ["tok1", "tok2", "tok3", "tokManual"]) accepted.add(token);
  asked.length = 0;
  configures.length = 0;
  resetAccountSync();
};

test("native sign-in opens amhelper's native window and stores account state", async () => {
  reset();
  nextRefresh = Math.floor(Date.now() / 1000) + 1800;
  const acc = await signIn();
  assert.deepEqual(acc && { id: acc.id, name: acc.name }, { id: "jp", name: "tok1" });
  assert.equal(storage.get("mediaUserToken"), "tok1");
  assert.ok(asked.includes("nativeSignIn"));
  const saved = storage.get("nativeAccount") as { account: string; token: string; signedOut?: boolean };
  assert.equal(saved.account, "user@apple.com");
  assert.equal(saved.token, "tok1");
  assert.equal(saved.signedOut, false);
});

test("account() restores an existing native session from amhelper once, and backs off when none exists", async () => {
  reset();
  assert.equal(await account(), null);
  assert.equal(await account(), null);
  assert.deepEqual(asked, ["token"]);

  reset();
  activeToken = "tok1";
  const acc = await account();
  assert.equal(acc?.name, "tok1");
  assert.equal(storage.get("mediaUserToken"), "tok1");
  await account();
  assert.deepEqual(
    asked.filter((a) => a.startsWith("token")),
    ["token"],
  );
});

test("signOut notifies amhelper and stays signed out until signIn is called again", async () => {
  reset();
  await signIn();
  asked.length = 0;
  signOut();
  await new Promise((r) => setTimeout(r, 10));
  assert.ok(asked.includes("signOut"));
  assert.equal(await account(), null);
  assert.equal((await signIn())?.name, "tok1");
});

test("a refused token triggers forced refresh from amhelper and retries once", async () => {
  reset();
  await signIn();
  accepted.delete("tok1");
  activeToken = "tok2";
  await ampCall("ampLibrarySongs", {}, { requireAuth: true });
  assert.equal(storage.get("mediaUserToken"), "tok2");
  assert.deepEqual(asked.slice(-2), ["token refresh", "ampLibrarySongs tok2"]);

  // If Apple also rejects the refreshed token, surface a signIn error.
  accepted.delete("tok2");
  await assert.rejects(
    ampCall("ampLibrarySongs", {}, { requireAuth: true }),
    (e: Error & { code?: string }) => e.code === "signIn",
  );
});

test("due tokens refresh in the background without blocking requests", async () => {
  reset();
  await signIn();
  const saved = storage.get("nativeAccount") as Record<string, unknown>;
  storage.set("nativeAccount", { ...saved, next: Date.now() - 1 });
  activeToken = "tok3";
  await ampCall("ampLibrarySongs", {}, { requireAuth: true });
  await new Promise((r) => setTimeout(r, 15));
  assert.equal(storage.get("mediaUserToken"), "tok3");
  const updated = storage.get("nativeAccount") as { next: number };
  assert.ok(updated.next > Date.now() + 50_000);
});

test("legacy wrapper storage keys are cleaned up on upgrade", async () => {
  reset();
  storage.set("wrapperAccount", { of: "remote\nhttp://127.0.0.1:9\n", token: "old", next: 4e12 });
  storage.set("sourceChecked", true);
  activeToken = "tok1";

  const acc = await account();
  assert.equal(acc?.name, "tok1");
  assert.equal(storage.has("wrapperAccount"), false);
  assert.equal(storage.has("sourceChecked"), false);
});

test("optional Media User Token signs in in MUT mode and switches back cleanly when cleared", async () => {
  reset();
  await signIn();
  assert.equal(configures.at(-1)?.authMode, "native");

  settings.mediaUserToken = "Cookie: geo=US; media-user-token=tokManual; itspod=55";
  const mutAcc = await account();
  assert.equal(mutAcc?.name, "tokManual");
  assert.equal(storage.get("mediaUserToken"), "tokManual");
  await new Promise((r) => setTimeout(r, 10));
  assert.equal(configures.at(-1)?.authMode, "mut");

  // Signing out in MUT mode stays signed out and does not sign out the native account.
  asked.length = 0;
  signOut();
  assert.equal(await account(), null);
  assert.equal(asked.includes("signOut"), false);

  // Explicit signIn() with MUT set re-activates MUT without opening nativeSignIn.
  assert.equal((await signIn())?.name, "tokManual");
  assert.equal(asked.includes("nativeSignIn"), false);

  // Rejected MUT surfaces a setup error.
  settings.mediaUserToken = "badToken";
  await assert.rejects(
    signIn(),
    (e: Error & { code?: string }) => e.code === "setup" && /Media User Token/.test(e.message),
  );

  // Clearing MUT returns to native mode and restores the remembered native account.
  settings.mediaUserToken = "";
  const restored = await account();
  assert.equal(restored?.name, "tok1");
  await new Promise((r) => setTimeout(r, 10));
  assert.equal(configures.at(-1)?.authMode, "native");
});
