# Apple Music for MyGo Music

A [MyGo Music](https://github.com/egoist/mygo-music) plugin: Apple Music's catalog, the listener's library and whole
songs through the music.apple.com web player's API. Stream resolution (webPlayback, playlists, Widevine,
uploads, quality fallback and FairPlay preparation) is Go in `amcore-go/playback`, embedded in the Go helper
(`helper/`); `bin/amhelper --remote` decrypts and plays through the remote playback engine. Lossless (ALAC) goes
through the listener's wrapper-manager and amhelper. The plugin spec is MyGo Music's README ("Plugins") and
`internal/plugin/*.go`.

## Commands

```bash
npm run build        # src/ → dist/plugin (index.js bundle + plugin.json, locales, READMEs, LICENSE)
npm test             # build, then node --test tests/*.test.ts (offline)
npm run check        # typecheck + prettier --check + test + test:helper + package; what CI runs
npm run test:helper  # go vet + go test in helper/
npm run helper       # builds amhelper for this machine into dist/plugin/bin
npm run format       # prettier --write
npm run test:e2e     # plays AAC and ALAC through MyGo's own plugin host and player, no account (CI, every platform)
npm run test:live    # signed out, real Apple API (not in CI)
APPLE_MUSIC_TOKEN_FILE=… npm run test:signed-in   # signed in, plays one song through amhelper and ffmpeg (not in CI;
                                                  # npm run helper after its build, or it plays through ffmpeg twice)
APPLE_MUSIC_WRITE_TOKEN_FILE=… npm run test:live-write   # changes an account kept for testing, and puts it back:
                                                         # a playlist made, edited and deleted (not in CI)
```

Node 22.18+ runs the `.ts` scripts and tests directly (type stripping); there is no tsx. Go (`helper/go.mod`) builds
and tests amhelper.

## Layout

- `src/index.ts` exports exactly the functions MyGo calls; `tests/plugin.test.ts` pins that list. Add an export there
  and in the test together.
- `src/api.ts` requests to amp-api (dev token + `media-user-token`, 401 retries once with a fresh dev token, and a
  refused token from the wrapper once after asking it again), `session.ts` tokens, `account.ts` sign-in (web sign-in, or the wrapper mode the Wrapper Address selects: filled means a remote wrapper's
  account, empty means the built-in wrapper's sign-in window; the `mediaUserToken` setting replaces web sign-in, and
  with a remote wrapper it is the account while the wrapper only decrypts), `wrapperaccount.ts` the token of an
  account the wrapper holds (helper RPC `token`, asked again at the shared wrapperhost schedule, a little after the
  wrapper's `next_refresh_at`, between a minute and an hour; the setting names one exactly by Apple ID or instance
  id, never a region, and empty uses the first ready account), `models.ts` Apple resources → MyGo shapes.
- Pages: `browse.ts` (home, charts, recently added), `search.ts`, `library.ts`, `pages.ts` (album/artist/playlist),
  `stations.ts`, `lyrics.ts` (TTML).
- Playing: `playback.ts` only maps a track ID to `{trackId, kind, quality}`; `remote.ts` sends that to the
  helper's `play`/`prefetch`, and `prefetch.ts` sends the same small request to `resolve` for browse-ahead warming.
  The helper's `amcore-go/playback` resolver does webPlayback, playlist choice, Widevine licensing in Go, upload
  blobstore lookup, FairPlay `/prepare`, quality fallback and persistent AAC/trait/negative caching. A song the
  listener uploaded (`i.…`) is kind `upload`; catalog songs are kind `catalog`.
- Listening history: the helper reports plays directly with `amcore-go/activity`, as the web player's MusicKit does
  (`universal-activity-service.itunes.apple.com/play`), fed by real engine positions for start, pause, resume, seek and
  end. TypeScript only sends the guessed container with each play request (`prefetch.ts` `originOf`) and the
  `listeningHistory` setting with configure; setting it to `off` stops reporting.
- Lossless: `lossless.ts` now keeps only wrapper availability and the browse/wake policy in TypeScript. The Go
  resolver chooses Atmos binaural/downmix, HE-AAC, ALAC and AAC fallback; Hi-Res uses the wrapper's master where
  needed and ordinary lossless can use the catalog `enhancedHls` master. Quality changes need no TypeScript cache
  invalidation because cache keys include the quality actually supplied.
- Sound Check: `soundcheck.ts` turns the loudness amhelper reads from each file's header (`helper/loudness.go`, the
  `tlou` box: LKFS and true peak) into the stream's `gain` and `peak` for MyGo's player (`10^((gain+4)/20)`, capped at
  `1/peak`), bringing songs to -16 LKFS: `gain = -20 - LKFS`, the peak given only for a lift.
- `helper/`: `main.go` the legacy loopback proxy and `--remote` entrypoint, `remote.go` the JSONL RPC control
  plane and stream preparation through `amcore-go`, `player.go` the playback protocol's unit conversion over
  `github.com/AMDL-Web/amcore-go/player` (progressive download, ALAC/AAC-LC/HE-AAC decoding, prefetch, Sound Check,
  volume and sample-rate matching), and `cmd/fakeapple` a test double for a wrapper and Apple's CDN. Decryption,
  HLS, wrapper access and the legacy proxy routes live in `github.com/AMDL-Web/amcore-go` and its `amhelper` package.
- **`amcore-go` single source of truth**: FairPlay/Widevine DRM, HLS parsing, TTML lyrics, AMP API, wrapper/wrapperhost,
  fMP4 decrypt/repair, `playback`, `player`, and `activity` belong exclusively in `github.com/AMDL-Web/amcore-go`. Do
  not duplicate protocol or playback state machines in `helper/`; land cohesive APIs in `amcore-go` first, tag them,
  and consume released semver tags here (temporary untracked `GOWORK` for simultaneous local edits; `.github/workflows/amcore-sync.yml` keeps tags aligned).
- Library ahead: `index.ts` wraps every export in `foreground` (`background.ts`), and `warmup.ts` fetches favorites,
  saved albums, stations, recently added and the 20 playlists changed last, one request at a time, pausing while the
  app asks for anything and a second after. Answers are `kept`: a library playlist until its `lastModifiedDate`
  changes, the rest for 10 minutes; writes `forget` what they change. A function's second argument `ahead` marks a
  background call; the app only ever passes one.
- Playlist edits (`library.ts`): renamed, deleted, songs taken out by their library IDs, a new order PUT whole. Apple
  answers with the playlist as it was for a while after, its date too, so for 5 minutes the plugin answers with what
  the listener made of it (`edited`).
- Liked is Favorite Songs, the library playlist with `canDelete: false` and no catalog version, hidden from
  `playlists`; liking is a rating of 1.
- Upstream watch: `.github/workflows/upstream.yml` runs `scripts/upstream-watch.ts` when MyGo releases. Claude Fable
  (Anthropic API through GitHub OIDC, no key) reads the diff against the plugin, runs what it can on the runner, and
  `scripts/upstream-watch/report.ts` turns its report into a comment by lyjw131[bot] on the open Automation issue.
  Commands run under bubblewrap only to keep the job's OIDC request token from them. It runs Fable 5.2 at its standard
  speed (`--speed fast` is its fast mode, at twice the price). When the report says the plugin needs a change, the same conversation makes it (`npm run check`
  must pass, no `.github/`). The report also says which entries of README.md's list of what the plugin can't do
  (`#limits`, with the comparison above it; `scripts/upstream-watch/limits.ts` cuts it out, and it is the only list)
  the release lifts, by MyGo's files and symbols; one the model is sure of and can show working here is made next,
  from the same plugin commit without the fix (`npm run check` and `scripts/e2e.ts` at `minAppVersion` and the release
  must pass, and both READMEs' list and comparison change with it). Breakers (`scripts/upstream-watch/breakers.ts`):
  the check 30 minutes and $10, the fix and the feature 20 minutes and $10 each (past them the model is told to hand
  in; past 1.5 times the phase stops), so at worst 105 minutes and $45 a run, and 3 automatic runs a day.
  `scripts/upstream-watch/propose.ts` opens a draft pull request of one commit for each, the fix on
  `upstream/mygo-<tag>` and the feature (`feat`) on `upstream/mygo-<tag>-feature`, each naming the other, made through
  `createCommitOnBranch` so GitHub signs it as lyjw131[bot], co-authored by the Claude models only. An open one for
  the same release is reused; an open feature one marks the entries it lifts in its description, and later checks
  don't make those again. `workflow_dispatch`'s `draft_pr` and `feature_pr` turn either off. To run it locally, set
  `ANTHROPIC_BASE_URL` to the magpie gateway (`http://127.0.0.1:3425`) and any `ANTHROPIC_API_KEY`.
  `helper/cmd/fakeapple` stands in for a wrapper and Apple's CDN (Temari's published sample, looped, and the web
  player's CENC AAC, made from `testdata/tone.aac`), so amhelper runs end to end without an account; amhelper asks it
  for Apple's files when `AMHELPER_APPLE` is set.
- End to end: `scripts/e2e.ts` checks out MyGo (its `minAppVersion` and newest release) into `dist/e2e`, copies
  `e2e/mygo_test.go` into its `internal/player`, and runs it: MyGo's plugin host loads the built plugin with a song
  of each kept in its storage, and MyGo's player plays what it answers, checked sample for sample against the same
  audio unencrypted. CI runs it on each platform a release ships amhelper for.
- Types: `src/types/host.d.ts` (the global `host`), `music.ts` (what MyGo takes), `apple.ts` (what Apple answers).

## Runtime constraints

The bundle runs in MyGo's moejs runtime, not Node:

- One ES module that imports nothing at runtime; `scripts/build.ts` fails the build otherwise. No Node APIs, no
  `Buffer`, no `crypto.subtle`. There are `fetch`, `BigInt`, `TextEncoder`, `atob`, timers and the `host` global.
- Never touch `host` at module load: tests import `src/` modules directly without one.
- Erasable TypeScript only (no `enum`, `namespace`, parameter properties): `erasableSyntaxOnly` is on, as Node strips
  types. Relative imports end in `.ts`.
- Errors the app should act on carry a code: `fail("signIn" | "setup" | "unavailable" | "unsupported", message)`.
- `host.storage` keys: `mediaUserToken`, `givenToken` (the `mediaUserToken` setting last signed in with, for accounts
  the sign-in window can't sign in to), `storefront`, `profile` (name and picture, a day), `devToken`, `covers`,
  `quality` (the app's last asked), `wrapperAccount` (the wrapper sign-ins remembered, keyed by their `of`:
  effective local/remote source, wrapper address and account named, each with the token it gave and when to ask
  again).

## Conventions

- User-facing text goes through `t("English text")` and needs an entry in `locales/zh-CN.json`; a test checks every
  `t("…")` and navigation title. Chinese follows Apple Music's own Simplified Chinese wording (资料库, 歌单, 个人收藏,
  国家或地区, 账户), from the web player's translation strings.
- Comments say why, in plain sentences. Keep the existing tone.
- Never print or commit a media-user-token or developer token. Signed-in tests read the token from a file.
- `plugin.json` holds the version; `package.json` has none.
- Commits follow Conventional Commits, in English: `type(scope): summary` (types `feat`, `fix`, `perf`, `docs`,
  `test`, `build`, `ci`, `chore`; scopes such as `lossless`, `playback`, `library`, `helper`), lower case, no full
  stop. The body says what changed and why in plain sentences, wrapped at 72. Sign off (`git commit -s`), and end
  with the `Co-Authored-By` trailer.

## Releasing

MyGo installs the latest release's zip for its platform (`mygo-music-apple-music-v<version>-<os>-<arch>.zip`, with
`bin/amhelper`), else the one without a platform (AAC only), else the default branch, which has no built `index.js`: a
release is required. `scripts/package.ts` builds all of them; `scripts/helper.ts` lists the platforms.

1. Raise `version` in `plugin.json`, push to `main`, wait for CI.
2. Tag that commit `v<version>` and push the tag. The **Release** workflow checks the tag matches `plugin.json` and is
   on `main`, runs CI (`npm run check`, and the end-to-end test on every platform), and publishes the release with the zips and their SHA-256. Every listener is
   offered it as an update, so ask the maintainer before pushing a tag.

To try a build in the local app, unzip `dist/release/…-linux-amd64.zip` (or copy `dist/plugin/*` after
`npm run helper`) into `~/.config/MyGo Music/plugins/apple-music/` (a real
directory: symlinks aren't loaded) and restart MyGo.
