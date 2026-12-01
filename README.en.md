# Apple Music for MyGo Music

[![Install in MyGo Music](docs/install-badge.en.svg)](https://lyjw131.github.io/mygo-music-apple-music/install.html)

Search and play Apple Music in [MyGo Music](https://github.com/egoist/mygo-music). With the built-in native wrapper
([native-lite](https://github.com/AMDL-Web/native-lite)), signing in with your Apple account plays Hi-Res Lossless ALAC
up to 24-bit/192 kHz, Dolby Atmos and HE-AAC out of the box on macOS Apple silicon, Windows x64 and Linux x64—no VM or
external server required. Web sign-in (256 kbps AAC) and remote wrappers are also supported.

[中文](README.md)

> [!NOTE]
> **What changed in 0.4.0 & upgrade notes**
>
> - **Built-in native lossless wrapper**: works out of the box on macOS Apple silicon, Windows x64, and Linux x64—select
>   **Wrapper (lossless)** with **Wrapper Address** left empty to sign in via Apple ID and play Lossless / Atmos / HE-AAC
>   without a VM or remote server.
> - **Direct playback via `amhelper`**: bypasses MyGo Music's fixed 48 kHz resampling to output at each song's native
>   sample rate (with macOS hardware sample-rate matching on by default) and drops the ffmpeg requirement. `amhelper` ships
>   for all 6 desktop platforms (including Windows arm64); you **must** allow the plugin to start programs under **Plugins
>   > Apple Music** (other platforms without `amhelper` no longer fall back to ffmpeg).
> - **Upgrading from 0.3.x**: existing remote **Wrapper Address** and sign-in state carry over automatically; choose your
>   tier in the plugin's own **Audio Quality** setting (**Hi-Res Lossless** by default) instead of MyGo Music's global
>   quality menu.
> - **Minimum app version**: requires MyGo Music `0.1.23` or later.

## Install and use

1. Click the badge above, and MyGo Music asks to install it; or paste `https://github.com/LYJW131/mygo-music-apple-music` in
   Plugins > `+`, in the sidebar. In MyGo Music 0.1.25 and earlier, Plugins is in Settings, here and below.
2. Choose **Apple Music** as the source.
3. Allow Apple Music to start programs in Plugins > Apple Music. The plugin's own `amhelper` (shipped for x64 and arm64
   on macOS, Windows and Linux) decrypts songs on this machine and plays them itself, not through MyGo Music's player,
   so its 48 kHz output doesn't apply and there's no ffmpeg to install.
4. Sign in (recommended: built-in local wrapper for lossless):
   - Choose **Wrapper (lossless)** as the **Sign-in Source** and leave **Wrapper Address** empty.
   - Click Sign In and enter your Apple ID, password, and two-factor verification code in the sign-in window.
   - The built-in wrapper runs natively via [native-lite](https://github.com/AMDL-Web/native-lite) with no VM or
     Docker; it starts on demand (in a second or two) and shuts down after 5 idle minutes.

If you only need 256 kbps AAC, or are on a platform without a built-in wrapper, you can choose web sign-in instead or
use one of the options below.

<a id="media-user-token"></a>

### Other sign-in options: media-user-token

A Media User Token replaces web sign-in (AAC); with **Wrapper (lossless)** and **Wrapper Address** filled, it is the
account and the remote wrapper only decrypts. It is ignored with the built-in local wrapper. If your account uses a
passkey or security key, sign in in your own browser and paste its token:

1. On [music.apple.com](https://music.apple.com), signed in, open the developer tools (F12) and copy the value of
   `media-user-token` under Application (Storage) > Cookies > `https://music.apple.com`.
2. Paste it in Plugins > Apple Music > **Media User Token**. The whole cookie header works too.

That signs you in; emptying it signs you out. When the token runs out (usually after some months), copy and paste a new
one.

<a id="wrapper-account"></a>

### Other sign-in options: a remote wrapper's account

To reuse an existing remote `wrapper-manager`, choose **Wrapper (lossless)**, fill **Wrapper Address** (and **Wrapper
Key** if required), and set **Wrapper Account** to an account's exact Apple ID or instance ID (never a region; empty
uses the first ready account). The plugin asks the remote wrapper for that account's token and keeps it refreshed. A
**Media User Token** set here takes precedence as the account while the remote wrapper only decrypts.

## Features

- Home recommendations, recently played, stations, library albums, library playlists, recently added.
- Adding songs to Favorite Songs.
- Adding to the library and removing from it.
- Creating, renaming and deleting playlists, and adding, removing and reordering their songs.
- Playing songs you uploaded to your library (through `amhelper`).
- Full lyrics, word by word where Apple has them, with translations. The account shows your Apple Music name and
  picture.
- Optional Lossless, Hi-Res Lossless, Dolby Atmos (for headphones or speakers) and HE-AAC, falling back to AAC without
  a wrapper or when a song can't be had.
- The plugin's **Sound Check** setting (on by default) plays songs as loud as each other, by the track and album
  loudness Apple measured.
- Songs played in MyGo Music count toward your listening history as in Apple's own apps: pausing, resuming, seeking and
  playing out are reported at the real position, and songs played from an album or playlist page show in Recently
  Played. Choose **Off** in the plugin's **Use Listening History** setting to stop it.

<a id="lossless"></a>

## Lossless, Hi-Res Lossless and audio quality

### The built-in local wrapper (recommended, native)

By default, lossless playback uses the bundled [native-lite](https://github.com/AMDL-Web/native-lite) running natively
on macOS Apple silicon, Windows x64, and Linux x64—no VM, Docker, or separate server needed. The plugin's `amhelper`
fetches key templates from it, decrypts audio locally as it streams, and plays directly:

1. Choose **Wrapper (lossless)** as the **Sign-in Source** and leave **Wrapper Address** empty.
2. Sign in with your Apple account and enter the two-factor verification code if asked.
3. Choose a level in **Audio Quality** (**Hi-Res Lossless** by default).

The local wrapper starts on demand (in a second or two) and shuts down after 5 idle minutes, holding no memory in between.

### A remote wrapper (optional)

If you want to host multiple accounts centrally on a server or use a platform without a built-in wrapper:

1. Run a wrapper-manager (see below) and sign in to your Apple Music account in it (it needn't be the account in the
   app, but in a different country or region some songs and their keys may not be available).
2. In Plugins > Apple Music, choose **Wrapper (lossless)** as the **Sign-in Source**, set **Wrapper Address**, and set
   **Wrapper Key** if the wrapper checks one.
3. Choose a level in **Audio Quality**.

| You have                                                           | Run                                                                                                                                                                                                                          |
| ------------------------------------------------------------------ | ---------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| [AMDL](https://github.com/AMDL-Web/apple-music-downloader) already | The wrapper AMDL runs (`amdl wrapper install`, or the desktop app's setup); its address is in AMDL's settings                                                                                                                |
| A Linux x86_64 computer or server                                  | [wrapper-manager](https://github.com/AMDL-Web/wrapper/tree/amdl/manager), natively or in Docker, on port 8080 by default                                                                                                     |
| macOS, Windows, Linux arm64, Synology…                             | wrapper-manager's [QEMU variant](https://github.com/AMDL-Web/wrapper/tree/amdl/manager#run-on-any-os-via-qemu-wrapper-manager-qemu), which needs hardware virtualization                                                     |
| Cloudflare                                                         | [Deploy it](https://github.com/AMDL-Web/wrapper/tree/amdl/cloudflare) to Cloudflare Containers (a Workers paid plan); put the `API_KEY` you set there in **Wrapper Key**. In mainland China, give the Worker your own domain |

- A wrapper-manager holds up to 10 accounts and picks the one for the song's country or region.
- Whoever reaches the wrapper's port can use your account: don't expose a wrapper to the internet without a key.
- The plugin's **Audio Quality** setting: **Hi-Res Lossless** (the default) plays each song at the best it has, up to
  24-bit/192 kHz; **Lossless** keeps to 24-bit/48 kHz; **Dolby Atmos (Headphones)** and **Dolby Atmos (Speakers)** are
  Apple's binaural and downmixed versions; **High Efficiency** is HE-AAC; **High Quality** is 256 kbps AAC, without a
  wrapper. An older **Lossless Quality** setting of `lossless` carries over as **Lossless**.
- **Song Cache** keeps played songs for faster replays; choose **Off** to disable it.
- `amhelper` plays each song at its own sample rate. On macOS, **Match Hardware Sample Rate** (on by default) also
  sets the output device to it, and puts it back on quitting.

<a id="ringo"></a>

## Compared with Ringo

[Ringo](https://github.com/LYJW131/ringo) is another project by the same author: a standalone Apple Music client
forked from MyGo Music, with this plugin's Apple Music code rewritten in Go and built into it.

The underlying playback stack is now largely unified: both ask Apple for the same things, and share decryption, direct
playback, Sound Check, listening history, and local/remote wrapper management through
[amcore-go](https://github.com/AMDL-Web/amcore-go) and [native-lite](https://github.com/AMDL-Web/native-lite). The real
difference is the UI layer: the plugin can only hand MyGo Music data through its plugin interface, while Ringo can
change the app itself.

### Differences (left: MyGo Music + plugin, right: Ringo)

Both share the same playback engine, lossless tiers, word-by-word lyrics, playlist editing and built-in native wrapper,
so only the differences are listed below: visual ones sit beside their screenshots, and the rest follow in a short
table.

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

## Keeping up with MyGo Music

When MyGo Music releases, an automated check looks at what the release means for this plugin: Claude reads the
upstream changes, runs tests, and posts its verdict (nothing to do, optional, needed, or broken) on the
[tracking issue](https://github.com/LYJW131/mygo-music-apple-music/issues/2). It also looks for anything in
[What the plugin can't do](#limits) that the release's plugin interface now gives, and makes that feature, in a draft
pull request apart from any fix, with this list changed to match. What needs changing is followed up in a new plugin
release, which MyGo offers you as an update.

## Privacy

- The media-user-token is kept **unencrypted** in the plugin's data and only sent to Apple. Signing out forgets it on
  this machine only. One given in the settings is kept unencrypted in the plugin's settings too, and one from the
  wrapper, which `amhelper` fetches, in the plugin's data.
- With **Use Listening History** on (the default), `amhelper` tells Apple
  (`universal-activity-service.itunes.apple.com`) what played, at the real pause, seek and end positions, with the
  album or playlist the plugin guessed it played from, as the web player does.
- The wrapper key is kept in the plugin's settings and only sent to the wrapper address set. `amhelper` listens on this
  machine only, under a random path, and keeps the keys, stream information and songs played in the plugin's data
  (up to 2 GB of songs, least recently played dropped first), and the last 20 songs you uploaded that played.

## License

[AGPL-3.0](LICENSE). Playback and lossless share [amcore-go](https://github.com/AMDL-Web/amcore-go) and
[native-lite](https://github.com/AMDL-Web/native-lite), and build on
[apple-music-downloader](https://github.com/AMDL-Web/apple-music-downloader),
[wrapper](https://github.com/WorldObservationLog/wrapper) and [Temari](https://github.com/WorldObservationLog/Temari).
For personal listening with an Apple Music subscription; not affiliated with Apple. It uses the music.apple.com web
player's API and may stop working when that changes.
