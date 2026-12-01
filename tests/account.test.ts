// Signing in via remote wrapperAccount or built-in local wrapper 2FA login,
// speaking the amhelper --remote JSONL stdio RPC protocol.

import assert from "node:assert/strict";
import { mock, test } from "node:test";

const storage = new Map<string, unknown>();
const settings: Record<string, string> = { wrapper: "http://wrapper.example", source: "wrapper" };
const jwt = `e30.${Buffer.from(JSON.stringify({ exp: 4e9 })).toString("base64url")}.sig`;
storage.set("devToken", jwt);

let tokens: Record<string, string> = { "a@example.com": "tokA1", "b@example.com": "tokB1" };
let next = 0;
let wrapperDown = false;
let localSupported = true;
let localLoggedInToken = "";
const openedURLs: string[] = [];
const prompted: string[] = [];
const accepted = new Set(["tokA1", "tokA2", "tokB1", "tokLocal1", "tokLocal2"]);
const asked: string[] = [];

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
              localWrapperSupported: localSupported,
              httpPort: 12345,
              httpSecret: "sec",
            },
          });
        } else if (req.method === "configure") {
          push({ id: req.id, ok: true, result: { ok: true } });
        } else if (req.method === "token") {
          let named = String(req.params?.account ?? "");
          asked.push(`token ${named}`);
          if (wrapperDown) {
            push({ id: req.id, ok: false, error: { code: "internal", message: "wrapper unreachable" } });
          } else if (localSupported && !settings.wrapper) {
            if (!localLoggedInToken) {
              push({ id: req.id, ok: false, error: { code: "account", message: "no local account yet" } });
            } else {
              push({
                id: req.id,
                ok: true,
                result: { token: localLoggedInToken, region: "us", next, account: "local@apple.com", source: "local" },
              });
            }
          } else {
            if (named === "") named = "a@example.com";
            if (!tokens[named]) {
              push({
                id: req.id,
                ok: false,
                error: {
                  code: "account",
                  message: `the wrapper holds no account "${named}"; it holds a@example.com (US)`,
                },
              });
            } else {
              push({
                id: req.id,
                ok: true,
                result: { token: tokens[named], region: "us", next, account: named, source: "remote" },
              });
            }
          }
        } else if (req.method === "wrapperSignIn") {
          asked.push("wrapperSignIn");
          localLoggedInToken = "tokLocal1";
          push({
            id: req.id,
            ok: true,
            result: { signedIn: true, token: "tokLocal1", region: "us", account: "local@apple.com", next },
          });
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
  openURL: (url) => void openedURLs.push(url),
  signInPrompt: async ({ text }) => void prompted.push(text ?? ""),
  spawn: () => makeMockHelper(),
};

mock.method(globalThis, "fetch", async (input: string | URL, init?: RequestInit) => {
  const url = new URL(String(input));
  if (url.host === "music.apple.com") {
    return new Response(url.pathname === "/" ? '<script src="/assets/index-1.js">' : "eyJhbGciOiJFUzI1NiJ9.e30.sig");
  }
  const user = (init?.headers as Record<string, string>)["media-user-token"];
  asked.push(`${url.pathname} ${user}`);
  if (!accepted.has(user)) return new Response("", { status: 401 });
  if (url.pathname === "/v1/me/storefront")
    return Response.json({ data: [{ id: user.startsWith("tokB") ? "jp" : "us" }] });
  if (url.pathname === "/v1/me/social-profile") return Response.json({ data: [{ attributes: { name: user } }] });
  if (url.pathname === "/v1/me/account") return Response.json({ data: [] });
  if (url.pathname === "/v1/me/library/songs") return Response.json({ data: [] });
  throw new Error(`unexpected fetch ${url}`);
});

const { account, signIn, signOut, retryWrapper } = await import("../src/account.ts");
const { me } = await import("../src/api.ts");

const reset = (overrides: Record<string, string> = {}) => {
  for (const key of Object.keys(settings)) delete settings[key];
  Object.assign(
    settings,
    { wrapper: "http://wrapper.example", source: "wrapper", wrapperAccount: "a@example.com" },
    overrides,
  );
  storage.clear();
  storage.set("devToken", jwt);
  tokens = { "a@example.com": "tokA1", "b@example.com": "tokB1" };
  next = 0;
  wrapperDown = false;
  localSupported = true;
  localLoggedInToken = "";
  accepted.clear();
  for (const token of ["tokA1", "tokA2", "tokA3", "tokB1", "tokLocal1", "tokLocal2"]) accepted.add(token);
  asked.length = 0;
  openedURLs.length = 0;
  prompted.length = 0;
  retryWrapper();
};

const storedWrapperAccounts = () => (storage.get("wrapperAccount") ?? {}) as Record<string, any>;
const remoteKey = (account = "a@example.com") => `remote\nhttp://wrapper.example\n${account}`;

test("the account named is signed in with, and the wrapper asked once", async () => {
  reset();
  next = Math.floor(Date.now() / 1000) + 1800;
  assert.equal((await account())?.name, "tokA1");
  assert.equal(storage.get("mediaUserToken"), "tokA1");
  await account();
  assert.deepEqual(
    asked.filter((a) => a.startsWith("token")),
    ["token a@example.com"],
  );
});

test("naming another account signs out of the first and in as it", async () => {
  reset({ wrapperAccount: "b@example.com" });
  const a = await account();
  assert.deepEqual(a && { id: a.id, name: a.name }, { id: "jp", name: "tokB1" });
  assert.equal(storage.get("mediaUserToken"), "tokB1");
  assert.equal(storedWrapperAccounts()[remoteKey("b@example.com")]?.token, "tokB1");
});

test("an empty account name uses the wrapper's first account, and one named nowhere is setup", async () => {
  reset({ wrapperAccount: "" });
  assert.equal((await account())?.name, "tokA1");
  assert.equal(storage.get("mediaUserToken"), "tokA1");
  settings.wrapperAccount = "c@example.com";
  assert.equal(await account(), null);
  await assert.rejects(
    signIn(),
    (e: Error & { code?: string }) => e.code === "setup" && /c@example\.com/.test(e.message),
  );
});

test("signed out, the account stays signed out until signing in", async () => {
  reset();
  assert.equal((await account())?.name, "tokA1");
  signOut();
  assert.equal(await account(), null);
  assert.equal((await signIn())?.name, "tokA1");
});

test("a token given in the settings is the account, with the wrapper only decrypting", async () => {
  reset();
  settings.mediaUserToken = "tokB1";
  assert.equal((await account())?.id, "jp");
  assert.equal(storage.get("mediaUserToken"), "tokB1");
  assert.equal(storage.has("wrapperAccount"), false);
  assert.equal(
    asked.some((a) => a.startsWith("token")),
    false,
  );
  settings.mediaUserToken = "";
  storage.delete("profile");
  assert.equal((await account())?.name, "tokA1");
  assert.equal(storedWrapperAccounts()[remoteKey()]?.token, "tokA1");
});

test("a token Apple refuses is asked for again, and the request made again with the new one", async () => {
  reset();
  assert.equal((await account())?.name, "tokA1");
  accepted.delete("tokA1");
  tokens = { ...tokens, "a@example.com": "tokA2" };
  await me("/library/songs");
  assert.equal(storage.get("mediaUserToken"), "tokA2");
  assert.deepEqual(asked.slice(-2), ["token a@example.com", "/v1/me/library/songs tokA2"]);
  accepted.delete("tokA2");
  await assert.rejects(
    me("/library/songs"),
    (e: Error & { code?: string }) => e.code === "setup" && /wrapper/.test(e.message),
  );
  accepted.add("tokA2");
});

test("once the wrapper has refreshed the token, it's asked again, in the background", async () => {
  reset();
  assert.equal((await account())?.name, "tokA1");
  const all = storedWrapperAccounts();
  all[remoteKey()] = { ...all[remoteKey()], next: Date.now() - 1 };
  storage.set("wrapperAccount", all);
  tokens = { ...tokens, "a@example.com": "tokA3" };
  await me("/library/songs");
  await new Promise((r) => setTimeout(r, 15));
  assert.equal(storage.get("mediaUserToken"), "tokA3");
  assert.equal(storedWrapperAccounts()[remoteKey()]?.next > Date.now() + 50_000, true);
});

test("a wrapper not answering isn't asked again within a minute, but signing in asks it", async () => {
  reset({ wrapperAccount: "b@example.com" });
  wrapperDown = true;
  assert.equal(await account(), null);
  assert.equal(await account(), null);
  assert.deepEqual(asked, ["token b@example.com"]);
  wrapperDown = false;
  assert.equal((await signIn())?.id, "jp");
});

test("built-in wrapper login uses its native sign-in RPC, ignores a media-user-token, and stores local state", async () => {
  reset({ wrapper: "", wrapperAccount: "", mediaUserToken: "tokB1" });
  const acc = await signIn();
  assert.equal(acc?.name, "tokLocal1");
  assert.equal(storage.get("mediaUserToken"), "tokLocal1");
  assert.deepEqual(openedURLs, []);
  assert.equal(prompted.length, 0);
  assert.ok(asked.includes("wrapperSignIn"));
  const saved = storedWrapperAccounts()["local\n\n"];
  assert.equal(saved?.source, "local");
  assert.equal(saved?.token, "tokLocal1");
});

test("remote and built-in wrapper sign-ins are remembered separately", async () => {
  reset();
  assert.equal((await account())?.name, "tokA1");

  settings.wrapper = "";
  assert.equal(await account(), null);
  assert.equal((await signIn())?.name, "tokLocal1");
  assert.equal(storage.get("mediaUserToken"), "tokLocal1");

  settings.wrapper = "http://wrapper.example";
  storage.delete("profile");
  assert.equal((await account())?.name, "tokA1");
  assert.equal(storage.get("mediaUserToken"), "tokA1");
  assert.deepEqual(
    asked.filter((a) => a === "token a@example.com"),
    ["token a@example.com"],
  );
  assert.equal(storedWrapperAccounts()[remoteKey()]?.token, "tokA1");
  assert.equal(storedWrapperAccounts()["local\n\n"]?.token, "tokLocal1");
});
