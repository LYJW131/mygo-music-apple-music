# Apple Music for MyGo Music

[![Install in MyGo Music](docs/install-badge.en.svg)](https://lyjw131.github.io/mygo-music-apple-music/install.html)

Search and play Apple Music in [MyGo Music](https://github.com/egoist/mygo-music). Ships with a built-in native
lossless engine supporting up to 24-bit/192 kHz Hi-Res Lossless ALAC, Dolby Atmos, HE-AAC and 256 kbps AAC.

[中文](README.md)

> [!NOTE]
> **What changed in 0.4.0 & upgrade notes**
>
> - **Built-in native lossless wrapper**: works out of the box on macOS Apple silicon, Windows x64, and Linux x64—no VM
>   or external server required.
> - **Direct playback via `amhelper`**: drops the ffmpeg requirement and ships native `amhelper` across all 6 desktop
>   platforms (including Intel Mac, Windows arm64, and Linux arm64). You **must** allow the plugin to start programs under
>   **Plugins > Apple Music**.
> - **Smooth upgrade from 0.3.x**: existing remote **Wrapper Address** and sign-in state carry over automatically. Choose
>   your tier in the plugin's own **Audio Quality** setting (**Hi-Res Lossless** by default) instead of MyGo Music's
>   global quality menu.
> - **Minimum app version**: requires MyGo Music `0.1.23` or later.

## Install and use

1. Click the badge above to install, or paste `https://github.com/LYJW131/mygo-music-apple-music` in **Plugins > `+`**
   in the sidebar (in MyGo Music 0.1.25 and earlier, Plugins is in Settings, here and below).
2. Switch the source to **Apple Music** and allow it to start programs under **Plugins > Apple Music**.
3. Keep **Sign-in Source** on **Wrapper (lossless)** with **Wrapper Address** empty, then click Sign In and enter your
   Apple ID, password, and two-factor verification code.
4. Pick your desired level under **Audio Quality** (**Hi-Res Lossless** by default).

> The built-in lossless wrapper supports macOS Apple silicon, Windows x64, and Linux x64. For other architectures,
> AAC-only web sign-in, passkeys, or self-hosted servers, see [Other sign-in options & remote wrapper](#lossless) below.

## Features & technical highlights

- **Full catalog & library**: Home recommendations, charts, stations, search, recently added, library albums and
  playlists, favorites, library management, playlist creation/editing/reordering, uploaded tracks, and word-by-word
  lyrics with translations.
- **Zero-setup native lossless**: runs Apple Music decryption natively via
  [native-lite](https://github.com/AMDL-Web/native-lite) with no VM or Docker; starts on demand in a second or two and
  shuts down after 5 idle minutes.
- **Native sample-rate playback**: shares the pure-Go [amcore-go](https://github.com/AMDL-Web/amcore-go) playback core
  with [Ringo](https://github.com/LYJW131/ringo). `amhelper` outputs audio directly, bypassing MyGo Music's fixed 48 kHz
  resampling (with macOS **Match Hardware Sample Rate** enabled by default and restored on quit).
- **Playback polish**: **Sound Check** using Apple's track/album loudness data, a **Song Cache** (2 GB default) for
  instant replays, and accurate **Use Listening History** reporting (optional in plugin settings).

<a id="ringo"></a>

## Compared with Ringo

[Ringo](https://github.com/LYJW131/ringo) is a standalone Apple Music desktop client by the same author, sharing the
same `amcore-go` + `native-lite` playback and decryption stack. Playback capabilities, audio tiers, word-by-word lyrics,
playlist editing, and built-in lossless are now aligned; the real difference is the UI layer (the plugin only hands MyGo
Music data, whereas Ringo controls the app itself).

### Differences (left: MyGo Music + plugin, right: Ringo)

Only the differences are listed below: visual ones sit beside their screenshots, and the rest follow in a short table.

- **Home & sidebar**: Ringo uses Apple Music's 3:4 editorial cards and large banners, adds Pinned items in the sidebar
  (pin, unpin, drag to reorder), shows the playing audio quality in the player bar, and lays out the interface in Apple
  Music's wording. The plugin only supplies data, leaving layout, player bar and copy to MyGo Music.

  ![Home & sidebar comparison: left MyGo Music + plugin, right Ringo](docs/compare/home.jpg)

- **Search**: Ringo groups results into Top Results, Artists, Albums and other sections on one page; the plugin is
  limited to MyGo Music's per-type search tabs.

  ![Search comparison: left MyGo Music + plugin, right Ringo](docs/compare/search.jpg)

- **Artist page**: Ringo shows a full-bleed hero header, artist bio (`i`), Latest Release and Apple Music's multi-column
  Top Songs; the plugin shows a round avatar over a flat track list.

  ![Artist page comparison: left MyGo Music + plugin, right Ringo](docs/compare/artist.jpg)

- **Album page**: Ringo adds cover-tinted backdrop gradients, audio quality badges (such as Hi-Res Lossless), copyright
  and clickable record label pages, plus More By / Other Versions shelves below; the plugin has a plain header without
  badges, label pages or related shelves.

  ![Album page comparison: left MyGo Music + plugin, right Ringo](docs/compare/album.jpg)

- **Library**: Ringo supports sorting (Title / Recently Added, ascending / descending), a Favorites-only filter and
  in-page search; the plugin's library pages show a flat grid.

  ![Library comparison: left MyGo Music + plugin, right Ringo](docs/compare/library.jpg)

- **Accounts & settings**: Ringo keeps multiple accounts across regions and switches between them with one click; the
  plugin signs in to one account at a time, and switching remote wrapper accounts means typing an Apple ID in settings.

  ![Accounts & settings comparison: left MyGo Music + plugin, right Ringo](docs/compare/accounts.jpg)

**Other differences not shown above** (last column names an entry under [What the plugin can't do](#limits)):

| Difference                                                           | MyGo Music + this plugin                    | Ringo                    | Why the plugin lacks it    |
| -------------------------------------------------------------------- | ------------------------------------------- | ------------------------ | -------------------------- |
| Autoplay (similar songs once the queue ends)                         | ❌                                          | ✅                       | Autoplay                   |
| Motion artwork (Home cards, album & artist headers, Now Playing)     | ❌                                          | ✅                       | Layouts and motion artwork |
| Listening history origin (which album or playlist a song plays from) | Partly: guessed from the page last opened   | ✅                       | Where a song plays from    |
| Per-song library status & adding one song to the library             | Partly: not shown; favoriting adds it       | ✅                       | What's in the library      |
| Lyrics without any timing                                            | Partly: shown, but staying on the last line | ✅ readable from the top | Lyrics                     |

<a id="limits"></a>

### What the plugin can't do

MyGo Music is a player for many sources, and its plugin interface asks a source for songs, pages and audio. These aren't
things the plugin left out, but things the interface doesn't give it yet:

- **Where a song plays from**: MyGo Music asks the plugin to play a song by its ID only, without saying which album or
  playlist it's played from. The plugin takes the album or playlist page last opened that has the song as where it's
  played from; played afterwards from somewhere that doesn't say, such as a search or an artist's page, it's counted
  to that album or playlist. Pausing, seeking and playing out are known to the plugin's own player, and reported at
  the real position.
- **Layouts and motion artwork**: a page's sections have no layout of their own, MyGo Music lays them out by what they
  hold; albums and playlists have no field for a video cover, and an album has nowhere for sections besides its songs.
- **What's in the library**: a song has no field saying whether it's in the library, and there's no call to add one
  song to it (only to save albums and playlists), so favoriting a song also adds it to the library.
- **Settings have no lists**: from MyGo Music 0.1.23 a setting can be a switch or a menu (the lossless levels are
  one), but a menu's choices are written into the plugin ahead of time: there is no list that could show the accounts
  a wrapper holds, so switching accounts still means typing an Apple ID.
- **Showing the quality**: MyGo Music's remote playback state has no sample rate or bit depth to say, and there's
  nowhere in the interface to show a quality.
- **Lyrics**: of lyrics without any timing, MyGo Music drops LRC lines without a time, and lines all at 0 stay on the
  last one.
- **Autoplay**: once the queue ends, the app asks the plugin for nothing more (only stations do), so there's no
  Autoplay.

Others come from what a plugin is:

- **It hands over data, and draws nothing**: how a page looks, where its buttons are and the words on them are MyGo
  Music's; the plugin only names what it hands over (from MyGo Music 0.1.24 that includes the titles of the Favorite Songs
  and Library Albums pages), not words like "Save" or "Like" on buttons and notices, and is asked for a page only as it's opened.
- **Where it runs**: in MyGo Music's JavaScript runtime, 30 seconds a call at most, in at most 256 MB, without Node's
  APIs. Decrypting, fetching and playing songs is done in `amhelper`, which comes with the plugin.
- **The helper needs allowing**: `amhelper` is a program of its own, which you allow the plugin to start in Plugins >
  Apple Music. On a platform without `amhelper`, nothing plays.

<a id="lossless"></a>

## Other sign-in options & remote wrapper

### Audio quality tiers

**Audio Quality** in plugin settings supports **Hi-Res Lossless** (default, up to 24-bit/192 kHz ALAC), **Lossless** (up
to 24-bit/48 kHz ALAC), **Dolby Atmos (Headphones / Speakers)**, **High Efficiency** (HE-AAC), and **High Quality**
(256 kbps AAC, no wrapper needed), falling back to AAC whenever a tier or wrapper isn't available.

<a id="media-user-token"></a>

### Web sign-in & media-user-token

If you only want 256 kbps AAC, or your platform lacks a built-in wrapper, set **Sign-in Source** to **Apple Music web
sign-in**. For accounts using passkeys or security keys, paste a browser token instead:

1. On [music.apple.com](https://music.apple.com) (signed in), open developer tools (F12) and copy `media-user-token`
   under Application (Storage) > Cookies > `https://music.apple.com`.
2. Paste it into **Plugins > Apple Music > Media User Token** (a full Cookie header also works). Filling it signs in and
   clearing it signs out; it is ignored when using the built-in local wrapper.

<a id="wrapper-account"></a>

### Remote wrapper (optional)

To host multiple accounts on a server or get lossless on platforms without a built-in wrapper (Intel Mac, Windows arm64,
Linux arm64):

1. Deploy `wrapper-manager` (see below) and sign in to your Apple Music account.
2. Under **Plugins > Apple Music**, set **Sign-in Source** to **Wrapper (lossless)** and enter **Wrapper Address** (and
   **Wrapper Key** if required).
3. Set **Wrapper Account** to the account's Apple ID or instance ID (never a region; empty uses the first ready account).
   If **Media User Token** is also filled, that token is used as the account while the remote wrapper only decrypts.

| You have                                                           | Run                                                                                                                                                                                                  |
| ------------------------------------------------------------------ | ---------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| [AMDL](https://github.com/AMDL-Web/apple-music-downloader) already | Reuse AMDL's wrapper (address is in AMDL settings)                                                                                                                                                   |
| Linux x86_64 machine or server                                     | [wrapper-manager](https://github.com/AMDL-Web/wrapper/tree/amdl/manager) natively or in Docker (default port 8080)                                                                                   |
| macOS, Windows, Linux arm64, Synology…                             | wrapper-manager's [QEMU variant](https://github.com/AMDL-Web/wrapper/tree/amdl/manager#run-on-any-os-via-qemu-wrapper-manager-qemu) (requires hardware virtualization)                               |
| Cloudflare                                                         | [One-click deploy](https://github.com/AMDL-Web/wrapper/tree/amdl/cloudflare) to Cloudflare Containers (Workers paid plan); put `API_KEY` in **Wrapper Key** (custom domain needed in mainland China) |

> One `wrapper-manager` holds up to 10 accounts and matches songs by region; never expose an unauthenticated wrapper to
> the public internet.

## Keeping up with MyGo Music

When MyGo Music releases, an automated workflow reviews upstream changes, runs tests, posts its verdict on the
[tracking issue](https://github.com/LYJW131/mygo-music-apple-music/issues/2), and checks [What the plugin can't
do](#limits) to propose newly unlocked features.

## Privacy

- `media-user-token` is stored unencrypted locally in the plugin's data/settings and sent only to Apple; signing out
  clears it locally.
- With **Use Listening History** enabled (default), `amhelper` reports real playback positions to Apple just like the
  web player.
- `amhelper` listens only on loopback under a random path; it caches keys, track metadata, played songs (2 GB default),
  and the last 20 played uploads locally. Wrapper keys are sent only to your configured wrapper address.

## License

[AGPL-3.0](LICENSE). Shares [amcore-go](https://github.com/AMDL-Web/amcore-go) and
[native-lite](https://github.com/AMDL-Web/native-lite), building on
[apple-music-downloader](https://github.com/AMDL-Web/apple-music-downloader),
[wrapper](https://github.com/WorldObservationLog/wrapper), and [Temari](https://github.com/WorldObservationLog/Temari).
For personal listening with an Apple Music subscription; not affiliated with Apple.
