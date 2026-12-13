// Vertex AI Gemini REST client for scripts/upstream-watch.ts.
//
// In GitHub Actions, google-github-actions/auth mints short-lived OAuth2
// access tokens via keyless OIDC WIF (without writing an ADC file to disk, so
// bubblewrap-sandboxed commands cannot read credentials). If a long run nears
// the 1-hour token lifetime (or gets HTTP 401), this client refreshes the
// token in memory through GitHub's OIDC endpoint -> Google STS -> IAM
// Credentials API. Primary and optional fallback GCP projects fail over on
// 429/503/529 rate-limit or overload responses.

import { execFileSync } from "node:child_process";
import { setTimeout as sleep } from "node:timers/promises";

export type VertexFunctionCall = {
  id?: string;
  name: string;
  args?: Record<string, unknown>;
};

export type VertexFunctionResponse = {
  id?: string;
  name: string;
  response: Record<string, unknown>;
};

export type VertexPart = {
  text?: string;
  thought?: boolean;
  thoughtSignature?: string;
  functionCall?: VertexFunctionCall;
  functionResponse?: VertexFunctionResponse;
};

export type VertexContent = {
  role: "user" | "model";
  parts: VertexPart[];
};

export type VertexTool = {
  name: string;
  description: string;
  input_schema: Record<string, unknown>;
};

export type VertexUsage = {
  inputTokens: number;
  cachedReadTokens: number;
  outputTokens: number;
  thoughtTokens: number;
};

export type VertexResponse = {
  model: string;
  parts: VertexPart[];
  finishReason: string | null;
  blockReason: string | null;
  usage: VertexUsage;
};

export type ThinkingLevel = "LOW" | "MEDIUM" | "HIGH";

export type VertexTargetConfig = {
  projectId: string;
  location: string;
  accessToken?: string;
  wifProvider?: string;
  serviceAccount?: string;
};

export type GitHubOidcConfig = {
  requestUrl: string;
  requestToken: string;
};

export type VertexClientOptions = {
  primary: VertexTargetConfig;
  fallback?: VertexTargetConfig;
  oidc?: GitHubOidcConfig;
  fetchImpl?: typeof fetch;
  sleepImpl?: (ms: number) => Promise<void>;
  nowImpl?: () => number;
  localTokenProvider?: (projectId: string) => string;
  maxAttempts?: number;
  baseRetryDelayMs?: number;
  maxRetryDelayMs?: number;
  timeoutMs?: number;
  tokenRefreshAfterMs?: number;
};

type RuntimeTarget = VertexTargetConfig & {
  token: string;
  tokenAcquiredAt: number;
  cooldownUntil: number;
  isFallback: boolean;
};

type StreamChunk = {
  modelVersion?: string;
  promptFeedback?: { blockReason?: string };
  candidates?: {
    content?: { parts?: VertexPart[] };
    finishReason?: string;
  }[];
  usageMetadata?: {
    promptTokenCount?: number;
    cachedContentTokenCount?: number;
    candidatesTokenCount?: number;
    thoughtsTokenCount?: number;
  };
};

const RETRYABLE_STATUSES = new Set([429, 500, 502, 503, 504, 529]);
const FAILOVER_STATUSES = new Set([429, 503, 529]);
const GLOBAL_BASE = "https://aiplatform.googleapis.com/v1";

export function vertexUrl(projectId: string, location: string, model: string): string {
  const base = location === "global" ? GLOBAL_BASE : `https://${location}-aiplatform.googleapis.com/v1`;
  return `${base}/projects/${encodeURIComponent(projectId)}/locations/${encodeURIComponent(location)}/publishers/google/models/${encodeURIComponent(model)}:streamGenerateContent?alt=sse`;
}

export function parseRetryAfterMs(header: string | null | undefined, maxMs: number, now = Date.now()): number | null {
  const value = header?.trim();
  if (!value) return null;
  if (/^\d+$/.test(value)) return Math.min(maxMs, Math.max(500, Number(value) * 1000));
  const at = Date.parse(value);
  if (!Number.isNaN(at)) return Math.min(maxMs, Math.max(500, at - now));
  return null;
}

// Reassembles SSE chunks into one model turn while keeping every thought
// signature and functionCall intact so subsequent turns verify cleanly.
export function assembleStreamChunks(chunks: StreamChunk[], fallbackModel: string): VertexResponse {
  const parts: VertexPart[] = [];
  let finishReason: string | null = null;
  let blockReason: string | null = null;
  let model = fallbackModel;
  let prompt = 0;
  let cachedRead = 0;
  let candidates = 0;
  let thoughts = 0;

  for (const chunk of chunks) {
    if (chunk.modelVersion) model = chunk.modelVersion;
    if (chunk.promptFeedback?.blockReason) blockReason = chunk.promptFeedback.blockReason;
    const cand = chunk.candidates?.[0];
    if (cand?.finishReason) finishReason = cand.finishReason;
    if (chunk.usageMetadata) {
      prompt = chunk.usageMetadata.promptTokenCount ?? prompt;
      cachedRead = chunk.usageMetadata.cachedContentTokenCount ?? cachedRead;
      candidates = chunk.usageMetadata.candidatesTokenCount ?? candidates;
      thoughts = chunk.usageMetadata.thoughtsTokenCount ?? thoughts;
    }
    for (const part of cand?.content?.parts ?? []) {
      const hasMeta = Boolean(part.functionCall || part.functionResponse || part.thoughtSignature);
      if (!hasMeta && typeof part.text === "string") {
        if (!part.text) continue;
        const prev = parts.at(-1);
        if (
          prev &&
          !prev.functionCall &&
          !prev.functionResponse &&
          !prev.thoughtSignature &&
          typeof prev.text === "string" &&
          Boolean(prev.thought) === Boolean(part.thought)
        ) {
          prev.text += part.text;
          continue;
        }
      }
      parts.push({ ...part });
    }
  }

  return {
    model,
    parts,
    finishReason,
    blockReason,
    usage: {
      inputTokens: Math.max(0, prompt - cachedRead),
      cachedReadTokens: cachedRead,
      outputTokens: candidates + thoughts,
      thoughtTokens: thoughts,
    },
  };
}

export function parseSsePayload(text: string): StreamChunk[] {
  const chunks: StreamChunk[] = [];
  for (const rawLine of text.split(/\r?\n/)) {
    const line = rawLine.trim();
    if (!line.startsWith("data:")) continue;
    const data = line.slice(5).trim();
    if (!data || data === "[DONE]") continue;
    chunks.push(JSON.parse(data) as StreamChunk);
  }
  return chunks;
}

function defaultLocalToken(projectId: string): string {
  if (process.env.CI) throw new Error(`Missing Vertex AI access token / OIDC config in CI for ${projectId}`);
  return execFileSync("gcloud", ["auth", "print-access-token", `--project=${projectId}`], {
    encoding: "utf8",
    stdio: ["ignore", "pipe", "pipe"],
    timeout: 15_000,
  }).trim();
}

async function mintTokenViaOidc(
  oidc: GitHubOidcConfig,
  wifProvider: string,
  serviceAccount: string,
  fetchImpl: typeof fetch,
): Promise<string> {
  const audience = `https://iam.googleapis.com/${wifProvider}`;
  const oidcUrl = `${oidc.requestUrl}${oidc.requestUrl.includes("?") ? "&" : "?"}audience=${encodeURIComponent(audience)}`;
  const idRes = await fetchImpl(oidcUrl, {
    headers: { authorization: `Bearer ${oidc.requestToken}` },
    signal: AbortSignal.timeout(20_000),
  });
  if (!idRes.ok) throw new Error(`GitHub OIDC token request failed: HTTP ${idRes.status}`);
  const subjectToken = ((await idRes.json()) as { value?: string }).value;
  if (!subjectToken) throw new Error("GitHub OIDC token response missing value");

  const stsRes = await fetchImpl("https://sts.googleapis.com/v1/token", {
    method: "POST",
    headers: { "content-type": "application/json" },
    body: JSON.stringify({
      audience: `//iam.googleapis.com/${wifProvider}`,
      grantType: "urn:ietf:params:oauth:grant-type:token-exchange",
      requestedTokenType: "urn:ietf:params:oauth:token-type:access_token",
      scope: "https://www.googleapis.com/auth/cloud-platform",
      subjectTokenType: "urn:ietf:params:oauth:token-type:jwt",
      subjectToken,
    }),
    signal: AbortSignal.timeout(20_000),
  });
  if (!stsRes.ok)
    throw new Error(`GCP STS exchange failed: HTTP ${stsRes.status} ${(await stsRes.text()).slice(0, 200)}`);
  const federatedToken = ((await stsRes.json()) as { access_token?: string }).access_token;
  if (!federatedToken) throw new Error("GCP STS response missing access_token");

  const iamUrl = `https://iamcredentials.googleapis.com/v1/projects/-/serviceAccounts/${encodeURIComponent(serviceAccount)}:generateAccessToken`;
  const iamRes = await fetchImpl(iamUrl, {
    method: "POST",
    headers: {
      authorization: `Bearer ${federatedToken}`,
      "content-type": "application/json",
    },
    body: JSON.stringify({
      scope: ["https://www.googleapis.com/auth/cloud-platform"],
      lifetime: "3600s",
    }),
    signal: AbortSignal.timeout(20_000),
  });
  if (!iamRes.ok)
    throw new Error(`GCP IAM generateAccessToken failed: HTTP ${iamRes.status} ${(await iamRes.text()).slice(0, 200)}`);
  const accessToken = ((await iamRes.json()) as { accessToken?: string }).accessToken;
  if (!accessToken) throw new Error("GCP IAM response missing accessToken");
  return accessToken;
}

export class VertexClient {
  private readonly primary: RuntimeTarget;
  private readonly fallback: RuntimeTarget | null;
  private active: RuntimeTarget;
  private readonly oidc?: GitHubOidcConfig;
  private readonly fetchImpl: typeof fetch;
  private readonly sleepImpl: (ms: number) => Promise<void>;
  private readonly nowImpl: () => number;
  private readonly localTokenProvider: (projectId: string) => string;
  private readonly maxAttempts: number;
  private readonly baseRetryDelayMs: number;
  private readonly maxRetryDelayMs: number;
  private readonly timeoutMs: number;
  private readonly tokenRefreshAfterMs: number;

  constructor(options: VertexClientOptions) {
    this.nowImpl = options.nowImpl ?? Date.now;
    const now = this.nowImpl();
    this.primary = {
      ...options.primary,
      location: options.primary.location || "global",
      token: options.primary.accessToken ?? "",
      tokenAcquiredAt: options.primary.accessToken ? now : 0,
      cooldownUntil: 0,
      isFallback: false,
    };
    this.fallback = options.fallback?.projectId
      ? {
          ...options.fallback,
          location: options.fallback.location || options.primary.location || "global",
          token: options.fallback.accessToken ?? "",
          tokenAcquiredAt: options.fallback.accessToken ? now : 0,
          cooldownUntil: 0,
          isFallback: true,
        }
      : null;
    this.active = this.primary;
    this.oidc = options.oidc;
    this.fetchImpl = options.fetchImpl ?? fetch;
    this.sleepImpl = options.sleepImpl ?? ((ms) => sleep(ms));
    this.localTokenProvider = options.localTokenProvider ?? defaultLocalToken;
    this.maxAttempts = options.maxAttempts ?? 6;
    this.baseRetryDelayMs = options.baseRetryDelayMs ?? 4_000;
    this.maxRetryDelayMs = options.maxRetryDelayMs ?? 45_000;
    this.timeoutMs = options.timeoutMs ?? 10 * 60_000;
    // OAuth2 access tokens last 60 min; refresh proactively after 50 min.
    this.tokenRefreshAfterMs = options.tokenRefreshAfterMs ?? 50 * 60_000;
  }

  private async ensureToken(target: RuntimeTarget, forceRefresh = false): Promise<string> {
    const expired =
      !target.token ||
      (target.tokenAcquiredAt > 0 && this.nowImpl() - target.tokenAcquiredAt >= this.tokenRefreshAfterMs);
    if (!forceRefresh && !expired) return target.token;
    if (this.oidc && target.wifProvider && target.serviceAccount) {
      target.token = await mintTokenViaOidc(this.oidc, target.wifProvider, target.serviceAccount, this.fetchImpl);
      target.tokenAcquiredAt = this.nowImpl();
      return target.token;
    }
    if (forceRefresh || !target.token) {
      target.token = this.localTokenProvider(target.projectId);
      target.tokenAcquiredAt = this.nowImpl();
    }
    return target.token;
  }

  private otherTarget(current: RuntimeTarget): RuntimeTarget | null {
    if (!this.fallback) return null;
    return current.isFallback ? this.primary : this.fallback;
  }

  async generate(params: {
    model: string;
    system: string;
    tools: VertexTool[];
    contents: VertexContent[];
    thinkingLevel: ThinkingLevel;
    maxOutputTokens?: number;
  }): Promise<VertexResponse> {
    const payload = {
      systemInstruction: { parts: [{ text: params.system }] },
      contents: params.contents,
      tools: [
        {
          functionDeclarations: params.tools.map((t) => ({
            name: t.name,
            description: t.description,
            parametersJsonSchema: t.input_schema,
          })),
        },
      ],
      generationConfig: {
        maxOutputTokens: params.maxOutputTokens ?? 32_768,
        thinkingConfig: {
          thinkingLevel: params.thinkingLevel,
          includeThoughts: true,
        },
      },
    };
    const body = JSON.stringify(payload);

    let lastError = "Vertex AI request failed";
    let refreshedOn401 = false;
    for (let attempt = 1; attempt <= this.maxAttempts; attempt++) {
      const target = this.active;
      let token: string;
      try {
        token = await this.ensureToken(target);
      } catch (error) {
        const alternate = this.otherTarget(target);
        if (alternate && attempt < this.maxAttempts) {
          this.active = alternate;
          lastError = error instanceof Error ? error.message : String(error);
          continue;
        }
        throw error;
      }

      try {
        const res = await this.fetchImpl(vertexUrl(target.projectId, target.location, params.model), {
          method: "POST",
          headers: {
            authorization: `Bearer ${token}`,
            "content-type": "application/json",
          },
          body,
          signal: AbortSignal.timeout(this.timeoutMs),
        });
        if (res.ok) {
          target.cooldownUntil = 0;
          const text = await res.text();
          const chunks = parseSsePayload(text);
          if (!chunks.length) throw new Error("Vertex AI returned an empty SSE stream");
          return assembleStreamChunks(chunks, params.model);
        }

        const errText = (await res.text()).slice(0, 400);
        lastError = `Vertex AI HTTP ${res.status} (${target.projectId}): ${errText}`;

        if (res.status === 401 && !refreshedOn401 && attempt < this.maxAttempts) {
          refreshedOn401 = true;
          try {
            await this.ensureToken(target, true);
            continue;
          } catch (refreshError) {
            lastError = `${lastError}; token refresh failed: ${refreshError instanceof Error ? refreshError.message : String(refreshError)}`;
          }
        }

        const now = this.nowImpl();
        const targetDelayMs =
          parseRetryAfterMs(res.headers.get("retry-after"), this.maxRetryDelayMs, now) ??
          Math.min(this.maxRetryDelayMs, this.baseRetryDelayMs * 2 ** (attempt - 1));

        const alternate = this.otherTarget(target);
        if (attempt < this.maxAttempts && FAILOVER_STATUSES.has(res.status) && alternate) {
          target.cooldownUntil = now + targetDelayMs;
          if (alternate.cooldownUntil <= now) {
            this.active = alternate;
            await this.sleepImpl(500);
          } else {
            const next = alternate.cooldownUntil < target.cooldownUntil ? alternate : target;
            this.active = next;
            await this.sleepImpl(Math.max(500, next.cooldownUntil - now));
          }
          continue;
        }

        if (attempt < this.maxAttempts && RETRYABLE_STATUSES.has(res.status)) {
          target.cooldownUntil = now + targetDelayMs;
          await this.sleepImpl(targetDelayMs);
          continue;
        }
        throw new Error(lastError);
      } catch (error) {
        if (error instanceof Error && error.message === lastError) throw error;
        lastError = error instanceof Error ? error.message : String(error);
        if (attempt < this.maxAttempts) {
          await this.sleepImpl(Math.min(16_000, 1_000 * 2 ** (attempt - 1)));
          continue;
        }
        throw new Error(lastError);
      }
    }
    throw new Error(lastError);
  }
}

// Captures Vertex AI credentials from process.env and immediately removes
// tokens and OIDC request credentials so child commands never inherit them.
export function createVertexClientFromEnv(env: NodeJS.ProcessEnv = process.env): VertexClient {
  const requestUrl = env.ACTIONS_ID_TOKEN_REQUEST_URL;
  const requestToken = env.ACTIONS_ID_TOKEN_REQUEST_TOKEN;
  delete env.ACTIONS_ID_TOKEN_REQUEST_URL;
  delete env.ACTIONS_ID_TOKEN_REQUEST_TOKEN;

  const accessToken = env.VERTEX_ACCESS_TOKEN;
  const fallbackAccessToken = env.VERTEX_FALLBACK_ACCESS_TOKEN;
  delete env.VERTEX_ACCESS_TOKEN;
  delete env.VERTEX_FALLBACK_ACCESS_TOKEN;

  const projectId = env.GCP_PROJECT_ID || env.GOOGLE_CLOUD_PROJECT;
  if (!projectId) throw new Error("GCP_PROJECT_ID (or GOOGLE_CLOUD_PROJECT) isn't set");

  const primary: VertexTargetConfig = {
    projectId,
    location: env.GCP_LOCATION || env.GOOGLE_CLOUD_LOCATION || "global",
    accessToken,
    wifProvider: env.GCP_WIF_PROVIDER,
    serviceAccount: env.GCP_SERVICE_ACCOUNT,
  };

  const fallbackProjectId = env.GCP_FALLBACK_PROJECT_ID;
  const fallback: VertexTargetConfig | undefined = fallbackProjectId
    ? {
        projectId: fallbackProjectId,
        location: env.GCP_FALLBACK_LOCATION || primary.location,
        accessToken: fallbackAccessToken,
        wifProvider: env.GCP_FALLBACK_WIF_PROVIDER,
        serviceAccount: env.GCP_FALLBACK_SERVICE_ACCOUNT,
      }
    : undefined;

  return new VertexClient({
    primary,
    fallback,
    oidc: requestUrl && requestToken ? { requestUrl, requestToken } : undefined,
  });
}
