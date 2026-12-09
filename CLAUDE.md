# Apple Music for MyGo Music

A [MyGo Music](https://github.com/egoist/mygo-music) plugin: Apple Music's catalog, the listener's library, and native
lossless / Dolby Atmos / HE-AAC / AAC playback powered by the pure-Go (`CGO_ENABLED=0`) in-process
`github.com/SyngUp/amcore-hiro-go` engine embedded in `helper/` (`bin/amhelper --remote`). The plugin spec is MyGo
Music's README ("Plugins") and `internal/plugin/*.go`.

## Commands

```bash
npm run build        # src/ → dist/plugin (index.js bundle + plugin.json, locales, READMEs, LICENSE)
npm test             # build, then node --test tests/*.test.ts (offline)
npm run check        # typecheck + prettier --check + test + test:helper + package; what CI runs
npm run test:helper  # CGO_ENABLED=0 go vet + go test -race in helper/
npm run helper       # builds amhelper for this machine into dist/plugin/bin
npm run format       # prettier --write
npm run test:e2e     # plays ALAC and Hi-Res ALAC through MyGo's own plugin host and player, no account (CI)
npm run test:live    # signed out, real Apple API (not in CI)
```

Node 22.18+ runs the `.ts` scripts and tests directly (type stripping); there is no tsx. Go (`helper/go.mod`) builds
and tests `amhelper` for all 6 desktop platforms (`darwin/arm64`, `darwin/amd64`, `linux/amd64`, `linux/arm64`,
`windows/amd64`, `windows/arm64`) with `CGO_ENABLED=0`.

## Layout

- `src/index.ts` exports exactly the functions MyGo calls; `tests/plugin.test.ts` pins that list. Add an export there
  and in the test together.
- `src/api.ts` requests to amp-api (dev token + `media-user-token`, 401 retries once with a fresh dev token, and a
  refused user token once after asking `amhelper` to mint a fresh one via `amcore.Manager`), `session.ts` tokens,
  `account.ts` + `nativeaccount.ts` native Apple ID sign-in (`nativeSignIn` / `token` / `signOut` RPCs), `models.ts`
  Apple resources → MyGo shapes.
- Pages: `browse.ts` (home, charts, recently added), `search.ts`, `library.ts`, `pages.ts` (album/artist/playlist),
  `stations.ts`, `lyrics.ts` (TTML).
- Playing: `playback.ts` maps a track ID to `{trackId, kind, quality}`; `remote.ts` sends that to `amhelper`'s
  `play`/`prefetch`, and `prefetch.ts` sends the same request to `resolve` for browse-ahead warming. The helper runs
  `amcore-hiro-go` (`amcore.Manager`, `amhelper.StartInProcess`, `playback.Resolver`, `player.Engine`, and `activity`)
  purely in-process with zero `127.0.0.1` audio loopback listener. A song the listener uploaded (`i.…`) is kind
  `upload`; catalog songs are kind `catalog`.
- Playback lease keepalive: `helper/remote.go` triggers non-blocking `Manager.EnsurePlaybackLease` on catalog start and
  resume and calls `Manager.StopLease` on sign-out/account removal.
- Listening history: the helper reports plays directly with `amcore-hiro-go/activity`, fed by real engine positions for
  start, pause, resume, seek, and end. TypeScript sends the guessed container (`prefetch.ts` `originOf`) and the
  `listeningHistory` setting.
- `helper/`: `main.go` (`--remote`, `--signin-window`, and legacy HTTP entrypoint), `remote.go` (JSONL stdio RPC server
  sharing a single `*ampapi.Client` and `*amcore.Manager` with in-process `amhelper.StartInProcess`), `mut_playback.go`
  and `internal/widevine/` (plugin-only in-process 256 kbps CENC AAC playback when signed in via manual `mediaUserToken`,
  keeping `amcore-hiro-go` free of Widevine), `signin_server.go` and `signin_window.go` (ephemeral loopback callback +
  native `mygo/ui` Apple ID + 2FA window across all 6 desktop platforms), `coverloopback.go` (lazy loopback proxy
  strictly for private blobstore playlist covers), `player.go` (unit conversion over `amcore-hiro-go/player`),
  `standin.go` + `cmd/fakeapple` (offline AES-128-CBC E2E test stand-in activated only when `AMHELPER_APPLE` is set).
- **`amcore-hiro-go` single source of truth**: FairPlay DRM, Store provisioning/login, SAP signing, HLS parsing, TTML
  lyrics, AMP API, fMP4 decrypt/repair, `playback`, `player`, and `activity` belong exclusively in
  `github.com/SyngUp/amcore-hiro-go` (root + nested `player` module). Do not duplicate protocol or playback state
  machines in `helper/`; land cohesive APIs in `amcore-hiro-go` first, tag them, and consume released semver tags here
  (temporary untracked `GOWORK` for simultaneous local edits; `.github/workflows/amcore-sync.yml` keeps tags aligned).
- Library ahead: `index.ts` wraps every export in `foreground` (`background.ts`), and `warmup.ts` fetches favorites,
  saved albums, stations, recently added and the 20 playlists changed last, one request at a time, pausing while the
  app asks for anything and a second after.
- Upstream watch: `.github/workflows/upstream.yml` runs `scripts/upstream-watch.ts` when MyGo releases and checks
  `README.md`'s `<a id="ringo"></a>` / `<a id="limits"></a>` section (`scripts/upstream-watch/limits.ts`).

## Runtime constraints

The bundle runs in MyGo's moejs runtime, not Node:

- One ES module that imports nothing at runtime; `scripts/build.ts` fails the build otherwise. No Node APIs, no
  `Buffer`, no `crypto.subtle`. There are `fetch`, `BigInt`, `TextEncoder`, `atob`, timers and the `host` global.
- Never touch `host` at module load: tests import `src/` modules directly without one.
- Erasable TypeScript only (no `enum`, `namespace`, parameter properties): `erasableSyntaxOnly` is on, as Node strips
  types. Relative imports end in `.ts`.
- Errors the app should act on carry a code: `fail("signIn" | "setup" | "unavailable" | "unsupported", message)`.
- `host.storage` keys: `nativeAccount`, `givenToken`, `givenTokenSignedOut`, `mediaUserToken`, `storefront`, `profile`
  (name and picture, a day), `devToken`, `covers`. Deprecated keys (`wrapperAccount`, `sourceChecked`) are removed
  cleanly on upgrade.

## Conventions

- User-facing text goes through `t("English text")` and needs an entry in `locales/zh-CN.json`; `tests/plugin.test.ts`
  checks every `t("…")`, navigation title, and setting label/help/option.
- Never print or commit a media-user-token or developer token.
- `plugin.json` holds the version; `package.json` has none.
- Commits follow Conventional Commits, in English: `type(scope): summary`, signed off (`git commit -s`), with
  `Co-Authored-By` trailer.
