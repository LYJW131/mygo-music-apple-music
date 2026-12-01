// The Sign-in Source matrix: web sign-in, a remote wrapper named by its
// address, and the built-in wrapper when the address is empty.

import assert from "node:assert/strict";
import { test } from "node:test";

const storage = new Map<string, unknown>();
const settings: Record<string, string> = {};
const jwt = `e30.${Buffer.from(JSON.stringify({ exp: 4e9 })).toString("base64url")}.sig`;

const rpcs: { method: string; params: Record<string, any> }[] = [];
let webSignIns = 0;
let tokenError: { code: string; message: string } | null = null;
let localLoggedInToken = "";
const accepted = new Set(["tokWeb", "tokManual", "tokRemote", "tokLocal"]);

function makeMockHelper(): HostProcess {
  const queue: string[] = [];
  const waiters: ((line: string | null) => void)[] = [];
  const send = (obj: unknown) => {
    const line = JSON.stringify(obj);
    const w = waiters.shift();
    if (w) w(line);
    else queue.push(line);
  };
  return {
    pid: 1,
    write: (text) => {
      for (const raw of text.split("\n")) {
        if (!raw.trim()) continue;
        const req = JSON.parse(raw) as { id: number; method: string; params?: Record<string, any> };
        rpcs.push({ method: req.method, params: req.params ?? {} });
        if (req.method === "hello") {
          send({
            id: req.id,
            ok: true,
            result: {
              version: "2",
              platform: "darwin",
              arch: "arm64",
              localWrapperSupported: true,
              httpPort: 12345,
              httpSecret: "sec",
            },
          });
        } else if (req.method === "token") {
          if (tokenError) {
            send({ id: req.id, ok: false, error: tokenError });
          } else if (!settings.wrapper) {
            if (!localLoggedInToken) {
              send({ id: req.id, ok: false, error: { code: "account", message: "no local account yet" } });
            } else {
              send({
                id: req.id,
                ok: true,
                result: { token: localLoggedInToken, region: "us", account: "local@apple.com", source: "local" },
              });
            }
          } else {
            send({
              id: req.id,
              ok: true,
              result: { token: "tokRemote", region: "us", account: "a@example.com", source: "remote" },
            });
          }
        } else if (req.method === "wrapperSignIn") {
          localLoggedInToken = "tokLocal";
          send({
            id: req.id,
            ok: true,
            result: { signedIn: true, token: "tokLocal", region: "us", account: "local@apple.com" },
          });
        } else {
          send({ id: req.id, ok: true, result: { ok: true } });
        }
      }
    },
    closeStdin: () => {},
    readLine: () => (queue.length ? Promise.resolve(queue.shift()!) : new Promise((r) => waiters.push(r))),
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
  webSignIn: async () => {
    webSignIns++;
    return { cookie: "media-user-token=tokWeb" };
  },
  spawn: () => makeMockHelper(),
};

(globalThis as { fetch?: typeof fetch }).fetch = async (input: string | URL | Request, init?: RequestInit) => {
  const url = new URL(String(input instanceof Request ? input.url : input));
  if (url.host === "music.apple.com") {
    return new Response(url.pathname === "/" ? '<script src="/assets/index-1.js">' : "eyJhbGciOiJFUzI1NiJ9.e30.sig");
  }
  const user = (init?.headers as Record<string, string>)["media-user-token"];
  if (!accepted.has(user)) return new Response("", { status: 401 });
  if (url.pathname === "/v1/me/storefront") return Response.json({ data: [{ id: "us" }] });
  if (url.pathname === "/v1/me/social-profile") return Response.json({ data: [{ attributes: { name: user } }] });
  if (url.pathname === "/v1/me/account") return Response.json({ data: [] });
  return Response.json({ data: [] });
};

const { signIn, retryWrapper } = await import("../src/account.ts");
const { currentSource, currentWrapperMode, helperHello } = await import("../src/amhelper.ts");

const reset = (overrides: Record<string, string> = {}) => {
  for (const key of Object.keys(settings)) delete settings[key];
  Object.assign(settings, overrides);
  storage.clear();
  storage.set("devToken", jwt);
  // These rows choose their source; the one-time 0.3.x fallback is tested apart.
  storage.set("sourceChecked", true);
  rpcs.length = 0;
  webSignIns = 0;
  tokenError = null;
  localLoggedInToken = "";
  retryWrapper();
};

const configures = () => rpcs.filter((r) => r.method === "configure").map((r) => r.params);
const calls = (method: string) => rpcs.filter((r) => r.method === method);

test("web sign-in opens Apple's page and ignores the wrapper settings", async () => {
  reset({ source: "web", wrapper: "http://wrapper.example", wrapperKey: "key", wrapperAccount: "a@example.com" });
  assert.equal((await signIn())?.name, "tokWeb");
  assert.equal(storage.get("mediaUserToken"), "tokWeb");
  assert.equal(webSignIns, 1);
  assert.equal(calls("token").length, 0);
  assert.equal(calls("wrapperSignIn").length, 0);
});

test("web sign-in with a media-user-token uses it instead of opening a page", async () => {
  reset({ source: "web", mediaUserToken: "tokManual", wrapper: "http://wrapper.example" });
  assert.equal((await signIn())?.name, "tokManual");
  assert.equal(storage.get("mediaUserToken"), "tokManual");
  assert.equal(webSignIns, 0);
  assert.equal(calls("token").length, 0);
  assert.equal(calls("wrapperSignIn").length, 0);
});

test("default source without an address opens the built-in wrapper's sign-in and ignores a media-user-token", async () => {
  reset({ source: "", wrapper: "", wrapperAccount: "a@example.com", mediaUserToken: "tokManual" });
  assert.equal(currentSource(), "wrapper");
  assert.equal(currentWrapperMode(), "local");
  assert.equal((await signIn())?.name, "tokLocal");
  assert.equal(storage.get("mediaUserToken"), "tokLocal");
  assert.equal(webSignIns, 0);
  assert.equal(calls("wrapperSignIn").length, 1);
  const cfg = configures().at(-1)!;
  assert.equal(cfg.wrapperMode, "local");
  assert.equal(cfg.wrapperUrl, "");
  assert.equal(cfg.wrapperAccount, "");
});

test("default source without an address falls back to web sign-in on platforms without the built-in wrapper", async () => {
  const prevArch = host.arch;
  (host as { arch: string }).arch = "x64";
  try {
    reset({ source: "", wrapper: "" });
    assert.equal(currentSource(), "wrapper");
    assert.equal(currentWrapperMode(), "none");
    assert.equal((await signIn())?.name, "tokWeb");
    assert.equal(storage.get("mediaUserToken"), "tokWeb");
    assert.equal(webSignIns, 1);
    assert.equal(calls("wrapperSignIn").length, 0);
  } finally {
    (host as { arch: string }).arch = prevArch;
  }
});

test("wrapper with an address signs in as the remote wrapper account without a window", async () => {
  reset({ source: "wrapper", wrapper: "http://wrapper.example", wrapperKey: "key", wrapperAccount: "a@example.com" });
  assert.equal((await signIn())?.name, "tokRemote");
  assert.equal(storage.get("mediaUserToken"), "tokRemote");
  assert.equal(webSignIns, 0);
  assert.equal(calls("wrapperSignIn").length, 0);
  assert.deepEqual(
    calls("token").map((r) => r.params.account),
    ["a@example.com"],
  );
  const cfg = configures().at(-1)!;
  assert.equal(cfg.wrapperMode, "remote");
  assert.equal(cfg.wrapperUrl, "http://wrapper.example");
  assert.equal(cfg.wrapperKey, "key");
  assert.equal(cfg.wrapperAccount, "a@example.com");
  assert.equal(cfg.manualUserToken, false);
});

test("wrapper with an address and a media-user-token uses the token and the wrapper only decrypts", async () => {
  reset({
    source: "wrapper",
    wrapper: "http://wrapper.example",
    wrapperAccount: "a@example.com",
    mediaUserToken: "tokManual",
  });
  assert.equal((await signIn())?.name, "tokManual");
  assert.equal(storage.get("mediaUserToken"), "tokManual");
  assert.equal(webSignIns, 0);
  assert.equal(calls("token").length, 0);
  assert.equal(calls("wrapperSignIn").length, 0);

  await helperHello();
  const cfg = configures().at(-1)!;
  assert.equal(cfg.wrapperMode, "remote");
  assert.equal(cfg.wrapperUrl, "http://wrapper.example");
  assert.equal(cfg.manualUserToken, true);
});

test("wrapper without an address opens the built-in wrapper's sign-in and ignores a media-user-token", async () => {
  reset({ source: "wrapper", wrapper: "", wrapperAccount: "a@example.com", mediaUserToken: "tokManual" });
  assert.equal((await signIn())?.name, "tokLocal");
  assert.equal(storage.get("mediaUserToken"), "tokLocal");
  assert.equal(webSignIns, 0);
  assert.equal(calls("wrapperSignIn").length, 1);
  const cfg = configures().at(-1)!;
  assert.equal(cfg.wrapperMode, "local");
  assert.equal(cfg.wrapperUrl, "");
  assert.equal(cfg.wrapperAccount, "");
});

test("the old local and remote setting values mean wrapper, with the address deciding the mode", () => {
  reset();
  for (const old of ["local", "remote"]) {
    settings.source = old;
    settings.wrapper = "http://wrapper.example";
    assert.equal(currentSource(), "wrapper");
    assert.equal(currentWrapperMode(), "remote");
    settings.wrapper = "";
    assert.equal(currentSource(), "wrapper");
    assert.equal(currentWrapperMode(), "local");
  }
});

test("an unreachable remote wrapper fails as setup and never falls back to the built-in one", async () => {
  reset({ source: "wrapper", wrapper: "http://wrapper.example", wrapperAccount: "a@example.com" });
  tokenError = { code: "setup", message: "can't reach the wrapper; check the wrapper address and key" };
  await assert.rejects(
    signIn(),
    (e: Error & { code?: string }) => e.code === "setup" && /can't reach the wrapper/.test(e.message),
  );
  assert.equal(webSignIns, 0);
  assert.equal(calls("wrapperSignIn").length, 0);
  assert.equal(configures().at(-1)?.wrapperMode, "remote");
});
