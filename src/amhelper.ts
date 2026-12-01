// amhelper --remote: the pure-Go helper shipped with the plugin (helper/).
// Speaks line-framed JSONL over stdin/stdout for playback, hardware sample-rate
// switching, Widevine L3 challenge/key parsing, FairPlay decryption, local or
// remote wrapper management, and private blobstore cover proxying.

import { fail, type FailCode, t } from "./util.ts";

export type AudioQuality = "hires" | "lossless" | "atmos-headphones" | "atmos-speakers" | "high" | "efficient";
export type SourceMode = "" | "wrapper";
export type WrapperMode = "none" | "local" | "remote";

export interface HelloResult {
  version: string;
  platform: string;
  arch: string;
  localWrapperSupported: boolean;
  httpPort: number;
  httpSecret: string;
}

export type HelperEvent =
  | { event: "ended"; trackId: string; position: number; duration: number }
  | { event: "error"; trackId?: string; code?: string; message: string };

interface RpcError {
  code?: string;
  message?: string;
}

interface RpcEnvelope {
  id?: number;
  ok?: boolean;
  result?: unknown;
  error?: RpcError;
  event?: string;
  trackId?: string;
  position?: number;
  duration?: number;
  code?: string;
  message?: string;
}

interface PendingCall {
  resolve: (value: unknown) => void;
  reject: (err: Error) => void;
  timer: ReturnType<typeof setTimeout>;
}

interface HelperSession {
  proc: HostProcess;
  hello: HelloResult;
  nextId: number;
  pending: Map<number, PendingCall>;
  lastConfig: string;
}

const VALID_QUALITIES = new Set<string>([
  "hires",
  "lossless",
  "atmos-headphones",
  "atmos-speakers",
  "high",
  "efficient",
]);

export function currentAudioQuality(): AudioQuality {
  const raw = host.setting("audioQuality").trim().toLowerCase();
  if (VALID_QUALITIES.has(raw)) return raw as AudioQuality;
  // Migration fallback for pre-0.4 losslessQuality setting.
  if (/^lossless$/i.test(host.setting("losslessQuality").trim())) return "lossless";
  return "hires";
}

export function soundCheckEnabled(): boolean {
  return !/^(off|no|false|0)$/i.test(host.setting("soundCheck").trim());
}

export function matchSampleRateEnabled(): boolean {
  return !/^(off|no|false|0)$/i.test(host.setting("matchSampleRate").trim());
}

export function currentSource(): SourceMode {
  const mode = host.setting("source").trim().toLowerCase();
  // 0.4.0's short-lived local/remote choices are accepted as the wrapper
  // choice they became; the address now decides which kind of wrapper.
  if (mode === "wrapper" || mode === "local" || mode === "remote") return "wrapper";
  return legacyRemote() ? "wrapper" : "";
}

// Before Sign-in Source existed (0.3.x), a Wrapper Address alone meant
// "play lossless through this wrapper". Listeners upgrading with one set land
// in wrapper mode until they pick a source themselves: checked once,
// remembered in storage, and dropped by setSetting as soon as Sign-in Source
// is chosen.
const LEGACY_CHECKED = "sourceChecked";
const LEGACY_REMOTE = "legacyRemote";

function legacyRemote(): boolean {
  if (host.storage.get<boolean>(LEGACY_CHECKED) === undefined) {
    host.storage.set(LEGACY_CHECKED, true);
    const wrapper = host.setting("wrapper").trim();
    if (!host.setting("source").trim() && wrapper) {
      host.storage.set(LEGACY_REMOTE, true);
      // 0.3.x named the wrapper's account it signed in as "<wrapper>\n<account>";
      // name it as this version does, so the sign-in carries over.
      const kept = host.storage.get<{ of?: string }>("wrapperAccount");
      if (kept?.of !== undefined && !kept.of.startsWith("remote\n")) {
        host.storage.set("wrapperAccount", { ...kept, of: `remote\n${kept.of}` });
      }
    }
  }
  return host.storage.get<boolean>(LEGACY_REMOTE) === true;
}

/** The listener chose a Sign-in Source: the 0.3.x fallback no longer applies. */
export function forgetLegacySource(): void {
  host.storage.set(LEGACY_CHECKED, true);
  host.storage.remove(LEGACY_REMOTE);
}

/** The wrapper mode the settings mean: remote with an address, built-in without one. */
export function currentWrapperMode(): WrapperMode {
  if (currentSource() !== "wrapper") return "none";
  return host.setting("wrapper").trim() ? "remote" : "local";
}

const program = () => (host.platform === "windows" ? "bin/amhelper.exe" : "bin/amhelper");

let session: Promise<HelperSession> | null = null;
let cachedHello: HelloResult | null = null;
let missing = false;
const listeners = new Set<(ev: HelperEvent) => void>();

/** Whether this platform's zip came without amhelper, as far as is known. */
export const helperMissing = (): boolean => missing;

/** Subscribe to async push events (`ended`, `error`) from amhelper. */
export function onHelperEvent(listener: (ev: HelperEvent) => void): () => void {
  listeners.add(listener);
  return () => listeners.delete(listener);
}

/** Whether a local or remote wrapper is configured/available for lossless playback. */
export function hasWrapper(): boolean {
  const mode = currentWrapperMode();
  if (mode === "remote") return true;
  if (mode === "local") return cachedHello ? cachedHello.localWrapperSupported : true;
  return false;
}

function buildConfig(): Record<string, unknown> {
  const wrapperMode = currentWrapperMode();
  return {
    dataDir: host.dataDir,
    pluginDir: host.dir,
    wrapperMode,
    wrapperUrl: wrapperMode === "remote" ? host.setting("wrapper").trim() : "",
    wrapperKey: wrapperMode === "remote" ? host.setting("wrapperKey").trim() : "",
    wrapperAccount: wrapperMode === "remote" ? host.setting("wrapperAccount").trim() : "",
    manualUserToken: wrapperMode === "remote" && !!host.setting("mediaUserToken").trim(),
    audioQuality: currentAudioQuality(),
    soundCheck: soundCheckEnabled(),
    matchSampleRate: matchSampleRateEnabled(),
    userToken: host.storage.get<string>("mediaUserToken") ?? "",
    devToken: host.storage.get<string>("devToken") ?? "",
    storefront: host.storage.get<string>("storefront") ?? "",
    listeningHistory: !/^(off|no|false|0)$/i.test(host.setting("listeningHistory").trim()),
    songCacheMB: host.setting("songCache").trim() === "off" ? -1 : Number(host.setting("songCache").trim() || 0),
  };
}

function toRpcError(err: RpcError | undefined, fallback: string): Error {
  const msg = err?.message || fallback;
  const code = err?.code;
  if (code === "signIn" || code === "setup" || code === "unavailable" || code === "unsupported") {
    return fail(code as FailCode, msg);
  }
  const out = new Error(`amhelper: ${msg}`);
  if (code) (out as Error & { helperCode?: string }).helperCode = code;
  return out;
}

function sendRaw<R>(s: HelperSession, method: string, params: Record<string, unknown>, timeoutMs = 30_000): Promise<R> {
  const id = s.nextId++;
  return new Promise<R>((resolve, reject) => {
    const timer = setTimeout(() => {
      s.pending.delete(id);
      reject(new Error(`amhelper: ${method} timed out`));
    }, timeoutMs);
    s.pending.set(id, {
      resolve: (v) => resolve(v as R),
      reject,
      timer,
    });
    try {
      s.proc.write(JSON.stringify({ id, method, params }) + "\n");
    } catch (e) {
      clearTimeout(timer);
      s.pending.delete(id);
      reject(e instanceof Error ? e : new Error(String(e)));
    }
  });
}

function startReadLoop(s: HelperSession): void {
  void (async () => {
    try {
      for (;;) {
        const line = await s.proc.readLine();
        if (line === null) break;
        const trimmed = line.trim();
        if (!trimmed) continue;
        let msg: RpcEnvelope;
        try {
          msg = JSON.parse(trimmed) as RpcEnvelope;
        } catch {
          continue;
        }
        if (typeof msg.id === "number") {
          const call = s.pending.get(msg.id);
          if (!call) continue;
          s.pending.delete(msg.id);
          clearTimeout(call.timer);
          if (msg.ok) call.resolve(msg.result);
          else call.reject(toRpcError(msg.error, "request failed"));
          continue;
        }
        if (msg.event === "ended" && typeof msg.trackId === "string") {
          const ev: HelperEvent = {
            event: "ended",
            trackId: msg.trackId,
            position: msg.position ?? 0,
            duration: msg.duration ?? 0,
          };
          for (const cb of listeners) {
            try {
              cb(ev);
            } catch {
              // Listener errors must not break the reader loop.
            }
          }
        } else if (msg.event === "error") {
          const ev: HelperEvent = {
            event: "error",
            trackId: msg.trackId,
            code: msg.code,
            message: msg.message ?? "playback error",
          };
          for (const cb of listeners) {
            try {
              cb(ev);
            } catch {
              // Listener errors must not break the reader loop.
            }
          }
        }
      }
    } finally {
      const tail = s.proc.errorOutput().trim().split("\n").pop() ?? "exited";
      for (const [, call] of s.pending) {
        clearTimeout(call.timer);
        call.reject(new Error(`amhelper: ${tail}`));
      }
      s.pending.clear();
      if (session) {
        void session
          .then((cur) => {
            if (cur === s) session = null;
          })
          .catch(() => {});
      }
    }
  })();
}

async function start(): Promise<HelperSession> {
  let proc: HostProcess;
  try {
    proc = host.spawn(program(), ["--remote"]);
  } catch (e) {
    if (/allow/i.test((e as Error).message)) {
      throw fail("setup", t("Allow Apple Music to start programs in its settings, to play songs"));
    }
    missing = true;
    throw e;
  }
  missing = false;
  const s: HelperSession = {
    proc,
    hello: { version: "", platform: "", arch: "", localWrapperSupported: false, httpPort: 0, httpSecret: "" },
    nextId: 1,
    pending: new Map(),
    lastConfig: "",
  };
  startReadLoop(s);
  try {
    const hello = await sendRaw<HelloResult>(s, "hello", {}, 5000);
    s.hello = hello;
    cachedHello = hello;
    const cfg = buildConfig();
    const cfgJSON = JSON.stringify(cfg);
    await sendRaw(s, "configure", cfg, 10_000);
    s.lastConfig = cfgJSON;
  } catch (e) {
    proc.kill();
    throw e;
  }
  return s;
}

async function ensureSession(): Promise<HelperSession> {
  if (!session) {
    const started = start();
    session = started;
    started.catch(() => {
      if (session === started) session = null;
    });
  }
  const s = await session;
  const cfg = buildConfig();
  const cfgJSON = JSON.stringify(cfg);
  if (s.lastConfig !== cfgJSON) {
    await sendRaw(s, "configure", cfg, 10_000);
    s.lastConfig = cfgJSON;
  }
  return s;
}

/** Sends a JSONL RPC method call to amhelper --remote. */
export async function rpc<R = Record<string, unknown>>(
  method: string,
  params: Record<string, unknown> = {},
  timeoutMs = 30_000,
): Promise<R> {
  const s = await ensureSession();
  return sendRaw<R>(s, method, params, timeoutMs);
}

/** Returns amhelper's hello metadata (starting amhelper if needed). */
export async function helperHello(): Promise<HelloResult> {
  const s = await ensureSession();
  return s.hello;
}

/** Pushes updated settings/tokens to amhelper if it is already running. */
export async function reconfigure(): Promise<void> {
  if (!session) return;
  try {
    const s = await session;
    const cfg = buildConfig();
    const cfgJSON = JSON.stringify(cfg);
    if (s.lastConfig !== cfgJSON) {
      await sendRaw(s, "configure", cfg, 10_000);
      s.lastConfig = cfgJSON;
    }
  } catch {
    // Next RPC call will respawn or propagate any real startup error.
  }
}

/** Starts amhelper ahead of the first song. */
export function warmHelper(): void {
  if (!missing) void ensureSession().catch(() => {});
}
