# Apple Music for MyGo Music

[![Install in MyGo Music](docs/install-badge.en.svg)](https://lyjw131.github.io/mygo-music-apple-music/install.html)

Search and play Apple Music in [MyGo Music](https://github.com/egoist/mygo-music). Ships with a pure-Go
(`CGO_ENABLED=0`) in-process native lossless engine supporting up to 24-bit/192 kHz Hi-Res Lossless ALAC, Dolby Atmos,
HE-AAC, and 256 kbps AAC across all 6 desktop platforms.

[中文](README.md)

> [!NOTE]
> **What changed in 1.0.0 & upgrade notes**
>
> - **Pure-Go native engine across all 6 desktop platforms**: powered in-process by
>   [amcore-hiro-go](https://github.com/SyngUp/amcore-hiro-go) with zero external wrapper server, zero `native-lite`
>   runtime downloads, and zero VMs—out-of-the-box Hi-Res Lossless and Dolby Atmos on macOS (Apple silicon / Intel),
>   Windows (x64 / arm64), and Linux (x64 / arm64).
> - **Zero loopback audio listener & direct playback**: decryption and decoding run entirely in-process inside
>   `amhelper` with no ffmpeg required. You **must** allow the plugin to start programs under **Plugins > Apple Music**.
> - **Cleaner settings & smooth upgrade**: deprecated **Wrapper Address / Key / Account** and **Sign-in Source**
>   settings have been removed (old values are safely ignored). Click Sign In with your Apple ID for lossless, or
>   optionally paste a **Media User Token** for 256 kbps AAC playback.
> - **Minimum app version**: requires MyGo Music `0.1.23` or later.

## Install and use

1. Click the badge above to install, or paste `https://github.com/LYJW131/mygo-music-apple-music` in **Plugins > `+`**
   in the sidebar (in MyGo Music 0.1.25 and earlier, Plugins is in Settings, here and below).
2. Switch the source to **Apple Music** and allow it to start programs under **Plugins > Apple Music**.
3. Click **Sign In** and enter your Apple ID, password, and two-factor verification code in the native sign-in window.
4. Pick your desired tier under **Audio Quality** (**Hi-Res Lossless** by default).

## Features & technical highlights

- **Full catalog & library**: Home recommendations, charts, stations, search, recently added, library albums and
  playlists, favorites, library management, playlist creation/editing/reordering, uploaded tracks, and word-by-word
  lyrics with translations.
- **Zero-setup pure-Go native lossless**: handles Apple ID authentication, device provisioning, and hardware-accelerated
  AES-128-CBC decryption in-process via [amcore-hiro-go](https://github.com/SyngUp/amcore-hiro-go) across all 6 desktop
  platforms—no VM, Docker, external wrapper, or extra runtime downloads.
- **Native sample-rate playback**: shares the pure-Go `amcore-hiro-go/player` core with
  [Ringo](https://github.com/LYJW131/ringo). `amhelper` outputs audio directly, bypassing MyGo Music's fixed 48 kHz
  resampling (with macOS **Match Hardware Sample Rate** enabled by default and restored on quit).
- **Playback polish**: **Sound Check** using Apple's track/album loudness data, a **Song Cache** (2 GB default) for
  instant replays, and accurate **Use Listening History** reporting (optional in plugin settings).

<a id="ringo"></a>

## Compared with Ringo

[Ringo](https://github.com/LYJW131/ringo) is a standalone Apple Music desktop client by the same author, sharing the
same pure-Go `amcore-hiro-go` playback and native decryption core. Playback capabilities, audio tiers, word-by-word
lyrics, playlist editing, and all-platform built-in lossless are aligned; the real difference is the UI layer (the
plugin only hands MyGo Music data, whereas Ringo controls the app itself).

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

- **Accounts & settings**: Ringo keeps multiple accounts across regions with one-click switching plus in-app
  subscription badges and authorized-device management; the plugin signs in to one account at a time.

  ![Accounts & settings comparison: left MyGo Music + plugin, right Ringo](docs/compare/accounts.jpg)

Both apps offer quality preferences, equalizer presets and device selection.

**Other differences not shown above** (last column names an entry under [What the plugin can't do](#limits)):

| Difference                                                           | MyGo Music + this plugin                    | Ringo                    | Why the plugin lacks it    |
| -------------------------------------------------------------------- | ------------------------------------------- | ------------------------ | -------------------------- |
| Signal path                                                          | Helper API                                  | Playback settings        | Audio formats              |
| Gapless playback and crossfade                                       | Optional for Apple Music queues             | Built in                 | Song transitions           |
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
- **Settings have no lists**: from MyGo Music 0.1.23 a setting can be a switch or a menu (the audio quality tiers use
  one), but a menu's choices are written into the plugin ahead of time: there is no dynamic list view to manage multiple
  signed-in accounts or authorized device slots.
- **Showing the quality**: MyGo Music's remote playback state has no sample rate or bit depth to say, and there's
  nowhere in the interface to show a quality.
- **Lyrics**: of lyrics without any timing, MyGo Music drops LRC lines without a time, and lines all at 0 stay on the
  last one.
- **Audio formats** are available through the helper’s `signalPath` RPC. MyGo Music’s remote player has no settings view for the source, decoder and output rates.
- **Song transitions** use a snapshot of this source’s tracks. The plugin cannot see other sources, Repeat One or later queue edits. Keep Follow MyGo Music for mixed queues, Repeat One or frequent reordering. The host also handles the next song when its ID occurs more than once.
- **Autoplay**: once the queue ends, the app asks the plugin for nothing more (only stations do), so there's no
  Autoplay.

Others come from what a plugin is:

- **It hands over data, and draws nothing**: how a page looks, where its buttons are and the words on them are MyGo
  Music's; the plugin only names what it hands over (from MyGo Music 0.1.24 that includes the titles of the Favorite Songs
  and Library Albums pages), not words like "Save" or "Like" on buttons and notices, and is asked for a page only as it's opened.
- **Where it runs**: in MyGo Music's JavaScript runtime, 30 seconds a call at most, in at most 256 MB, without Node's
  APIs. Authentication, decryption, fetching and playing songs run in the pure-Go `amhelper` bundled with the plugin.
- **The helper needs allowing**: `amhelper` is a program of its own, which you allow the plugin to start in Plugins >
  Apple Music. On a platform without `amhelper`, sign-in and playback are unavailable.

## Audio quality tiers

**Audio Quality** in plugin settings supports **Hi-Res Lossless** (default, up to 24-bit/192 kHz ALAC), **Lossless** (up
to 24-bit/48 kHz ALAC), **Dolby Atmos (Headphones / Speakers)**, **High Efficiency** (HE-AAC), and **High Quality**
(256 kbps AAC). **Quality Preference** defaults to trying your selected tier first, with a fallback if it is missing.
The default policy can reuse a higher-quality cached copy. Prefer Stability tries AAC and then HE-AAC ahead of lossless
or Atmos, regardless of network speed. With Exact Quality Only, manual tokens and uploaded tracks require High Quality. The equalizer offers Bass Boost and Vocal Boost and defaults to off.

For Apple Music queues, set **Song Transitions** to Gapless or choose a 3, 6 or 9 second crossfade. The overlap shortens
when the next track arrives late. Switch outputs in the MyGo Music device menu and select the system output to follow
the default again. AAC padding can remain when reliable timing or edit information is unavailable.

If automatic recovery fails, the interrupted song stays selected. Press Play to retry from the last position.
Live radio reconnects at the live edge.

<a id="media-user-token"></a>

## Optional: sign in with Media User Token only (256 kbps AAC)

If your account uses passkeys/security keys, you prefer not to enter your Apple ID password, or you only need 256 kbps
AAC, you can sign in with a browser `media-user-token` (handled purely in-process by the plugin):

1. On [music.apple.com](https://music.apple.com) (signed in), open developer tools (F12) and copy `media-user-token`
   under Application (Storage) > Cookies > `https://music.apple.com`.
2. Paste it into **Plugins > Apple Music > Media User Token** (a full Cookie header also works). Filling it signs in
   for 256 kbps AAC and uploaded songs; clearing it signs out and returns to native Apple ID lossless sign-in.

## Keeping up with MyGo Music

When MyGo Music releases, an automated workflow reviews upstream changes, runs tests, posts its verdict on the
[tracking issue](https://github.com/LYJW131/mygo-music-apple-music/issues/2), and checks [What the plugin can't
do](#limits) to propose newly unlocked features.

## Privacy

- Apple ID credentials are sent only to Apple and passwords are never stored locally; session state and
  `media-user-token` stay on disk in the plugin's data directory and signing out clears active playback state.
- With **Use Listening History** enabled (default), `amhelper` reports real playback positions to Apple just like the
  web player.
- Audio streams stay strictly in-process inside `amhelper` with zero loopback audio port; ephemeral randomized loopback
  endpoints are opened lazily only for uploaded private playlist covers or while the sign-in window is active. Local
  caches store keys, track metadata, played songs (2 GB default), and the last 20 played uploads.

## Credits & License

[AGPL-3.0](LICENSE). For personal listening with an Apple Music subscription; not affiliated with Apple.

- Playback, native protocol, and lossless decryption are powered by [amcore-hiro-go](https://github.com/SyngUp/amcore-hiro-go), whose original implementation comes from [Hiro](https://github.com/SyngUp/Hiro) (named after [Hiro Shinosawa (篠澤広)](https://bangumi.tv/character/153582)).
