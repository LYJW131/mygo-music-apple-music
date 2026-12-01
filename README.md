# Apple Music for MyGo Music

[![在 MyGo Music 中安装](docs/install-badge.svg)](https://lyjw131.github.io/mygo-music-apple-music/install.html)

在 [MyGo Music](https://github.com/egoist/mygo-music) 里搜索和播放 Apple Music。插件内置原生 wrapper（[native-lite](https://github.com/AMDL-Web/native-lite)），在支持平台（macOS Apple 芯片、Windows x64、Linux x64）直接登录 Apple 账户即可播放至高 24-bit/192 kHz 的 ALAC 高解析度无损、杜比全景声和 HE-AAC，无需虚拟机或额外部署；也支持网页登录（256 kbps AAC）和远程 wrapper。

[English](README.en.md)

## 安装和使用

1. 点上面的徽章，MyGo Music 会问是否安装；或者在侧边栏的「插件 → `+`」里粘贴 `https://github.com/LYJW131/mygo-music-apple-music`。MyGo Music 0.1.25 及更早的版本里，「插件」在「设置」里，下同。
2. 来源选择 **Apple Music**。
3. 在「插件 → Apple Music」里允许启动程序。插件自带的 `amhelper` 在本机解密歌曲并直接出声，不经过 MyGo Music 的播放器，所以不受它 48 kHz 输出的限制，也不用另装 ffmpeg。没有 `amhelper` 的平台（如 Windows arm64）无法播放。
4. 登录账户（推荐直接用内置本地 wrapper 播放无损）：
   - **登录来源**选择 **Wrapper（无损）**，**Wrapper 地址**保持留空。
   - 点登录，在弹出的登录窗口里输入有效订阅的 Apple ID、密码，按提示输入双重认证验证码即可。
   - 内置 wrapper 基于 [native-lite](https://github.com/AMDL-Web/native-lite) 原生运行，不需要虚拟机或 Docker；只在播放或登录时按需启动（一两秒），空闲 5 分钟自动关闭，不常驻内存。

如果只需要 256 kbps AAC，或者所在平台暂不支持内置 wrapper，也可以在**登录来源**里选择网页登录，或改用下方的令牌 / 远程 wrapper 方式。

<a id="media-user-token"></a>

### 其他登录方式：media-user-token

Media User Token 可代替网页登录（播放 AAC）；选择 **Wrapper（无损）** 且填了 **Wrapper 地址** 时，它就是登录账户，远程 wrapper 只负责解密。使用内置本地 wrapper 时会忽略这一项。若账户启用了通行密钥或安全密钥，可在自己的浏览器里登录后把令牌交给插件：

1. 在已经登录的 [music.apple.com](https://music.apple.com) 打开开发者工具（F12），「Application / 存储 → Cookies → `https://music.apple.com`」里复制 `media-user-token` 的值。
2. 粘贴到「插件 → Apple Music → **Media User Token**」。也可以直接粘贴整段 Cookie。

填好即登录，清空这一项即退出登录。令牌失效后（一般几个月）重新复制一个粘贴进去。

<a id="wrapper-account"></a>

### 其他登录方式：远程 wrapper 里的账户

如果希望复用已部署的远程 `wrapper-manager`，选择 **Wrapper（无损）** 并填好 **Wrapper 地址**（需要时填 **Wrapper 密钥**）后，**Wrapper 账户** 填写远程 wrapper 里账户的 Apple ID 或实例 ID（不能填地区代码），留空则使用第一个可用账户。插件向远程 wrapper 获取并刷新这个账户的令牌；此时若同时填了 **Media User Token**，则以令牌账户为准，远程 wrapper 只负责解密。

## 功能

- 首页推荐、最近播放、电台、资料库专辑、资料库歌单、最近添加。
- 把歌曲添加到个人收藏。
- 添加内容到资料库、从资料库中移除。
- 新建、重命名、删除歌单，在歌单中添加、移除曲目和调整顺序。
- 播放你上传到资料库的歌曲（需要 `amhelper`）。
- 完整歌词支持，有逐字时间的按字显示，显示翻译。账户显示你的 Apple Music 名称和头像。
- 可选无损、高解析度无损、杜比全景声（耳机版、扬声器版）和 HE-AAC，没有 wrapper 或获取失败时自动回退到 AAC。
- 插件设置里的**音量平衡**（默认开）按 Apple 测得的单曲和专辑响度，让每首歌一样响。
- 在 MyGo Music 里播放的歌曲会像在 Apple 自己的 App 里一样计入收听历史记录：暂停、继续、拖动、播完都按实际播放位置上报，从专辑或歌单页播放的会出现在「最近播放」里。可在插件设置的「使用收听历史记录」里选「关」。

<a id="lossless"></a>

## 无损、高解析度无损与音质设置

### 内置本地 wrapper（默认推荐，原生运行）

插件默认通过内置的 [native-lite](https://github.com/AMDL-Web/native-lite) 在本机原生运行 Apple Music 解密服务（支持 macOS Apple 芯片、Windows x64 与 Linux x64，无需虚拟机或 Docker）。`amhelper` 拿到密钥模板后在本机边下载边解密并直接出声：

1. **登录来源**选 **Wrapper（无损）**，**Wrapper 地址**保持留空。
2. 登录 Apple 账户并完成双重认证。
3. 在**音质**里选要播的档位（默认**高解析度无损**）。

本地 wrapper 按需启动（一两秒），空闲 5 分钟自动关闭，不常驻内存。

### 远程 wrapper（可选）

如果希望在服务器或另一台机器上统一托管多账户，或当前设备架构没有内置 wrapper，可以填远程 wrapper：

1. 部署一个 wrapper-manager（见下表）并登录你的 Apple Music 账户（不一定要与应用中的账户一致，但地区不同时有可能无法获取对应音轨流和密钥）。
2. 在「插件 → Apple Music」里把**登录来源**设为 **Wrapper（无损）**，填 **Wrapper 地址**；wrapper 检查密钥时再填 **Wrapper 密钥**。
3. 在**音质**里选要播的档位。

| 你的情况                                                            | 怎么部署                                                                                                                                                                                                  |
| ------------------------------------------------------------------- | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| 已经在用 [AMDL](https://github.com/AMDL-Web/apple-music-downloader) | 直接用 AMDL 运行的 wrapper（`amdl wrapper install` 或桌面版设置引导装的那个），地址在 AMDL 的设置里                                                                                                       |
| Linux x86_64 电脑或服务器                                           | [wrapper-manager](https://github.com/AMDL-Web/wrapper/tree/amdl/manager) 原生运行或用 Docker，默认端口 8080                                                                                               |
| macOS、Windows、Linux arm64、群晖等                                 | wrapper-manager 的 [QEMU 版本](https://github.com/AMDL-Web/wrapper/tree/amdl/manager#run-on-any-os-via-qemu-wrapper-manager-qemu)，需要硬件虚拟化                                                         |
| 部署在 Cloudflare                                                   | [一键部署](https://github.com/AMDL-Web/wrapper/tree/amdl/cloudflare)到 Cloudflare Containers（需要 Workers 付费计划），部署时设置的 `API_KEY` 填进 **Wrapper 密钥**；中国大陆需要给 Worker 绑定自己的域名 |

- 一个 wrapper-manager 最多登录 10 个账户，按歌曲所在的国家或地区选账户。
- 能访问 wrapper 端口的人都能使用你的账户，不要把没有密钥保护的 wrapper 暴露到公网。
- 插件设置里的**音质**：**高解析度无损**（默认）按每首歌的最高规格，最高 24 位/192 kHz；**无损**不超过 24 位/48 kHz；**杜比全景声（耳机）**、**杜比全景声（扬声器）** 是 Apple 的双耳版和缩混版；**高效**是 HE-AAC；**高质量**是 256 kbps AAC，不用 wrapper。旧版**无损音质**设置填了 `lossless` 的，沿用为**无损**。
- **歌曲缓存**保存播过的歌，重播更快；选「关」可停用。
- `amhelper` 按每首歌自己的采样率输出。macOS 上**匹配硬件采样率**（默认开）还会把输出设备切到歌曲的采样率，退出时改回去。

<a id="ringo"></a>

## 与 Ringo 对照

[Ringo](https://github.com/LYJW131/ringo) 是同一作者的另一个项目：一个独立的 Apple Music 客户端，从 MyGo Music 分支出来，把这个插件的 Apple Music 代码用 Go 重写后直接编了进去。

现在两边的底层播放已经基本统一：向 Apple 请求的内容相同，音频解密、直出播放、音量平衡、收听历史和本地/远程 wrapper 管理都共用 [amcore-go](https://github.com/AMDL-Web/amcore-go) 与 [native-lite](https://github.com/AMDL-Web/native-lite) 的同一套实现。核心差别集中在上层界面：插件只能通过 MyGo Music 的插件接口交出数据，Ringo 可以直接改应用本身。

### 界面差异对比（左：MyGo Music + 插件，右：Ringo）

**主页与侧边栏**（Apple Music 3:4 竖版推荐卡片、置顶项目、播放栏音质标识）

![主页与侧边栏对比：左 MyGo Music + 插件，右 Ringo](docs/compare/home.jpg)

**专辑页**（封面取色背景、编辑介绍、音质标识、资料库状态与下方推荐）

![专辑页对比：左 MyGo Music + 插件，右 Ringo](docs/compare/album.jpg)

**艺人页**（全宽页头大图、艺人简介与 Apple Music 版式的热门歌曲）

![艺人页对比：左 MyGo Music + 插件，右 Ringo](docs/compare/artist.jpg)

**资料库**（排序、只看喜爱、页内查找与侧边栏置顶）

![资料库对比：左 MyGo Music + 插件，右 Ringo](docs/compare/library.jpg)

下面每行是一项功能。✅ 是有，❌ 是没有，「部分」后面写差在哪。最后一列是插件缺它的原因，名字对应后面[插件方案的限制](#limits)里的各条。

**播放与音质**

| 功能                               | MyGo Music + 本插件                       | Ringo                                     | 插件缺它的原因 |
| ---------------------------------- | ----------------------------------------- | ----------------------------------------- | -------------- |
| 256 kbps AAC                       | ✅                                        | ✅                                        |                |
| 无损、高解析度无损（配 wrapper）   | ✅ 两档分开，在插件设置里选               | ✅ 两档分开                               |                |
| 高效（HE-AAC，64 kbps）            | ✅                                        | ✅                                        |                |
| 杜比全景声的耳机版、扬声器版       | ✅                                        | ✅                                        |                |
| 播放你上传的歌曲                   | ✅                                        | ✅                                        |                |
| 音量平衡                           | ✅                                        | ✅                                        |                |
| 播放栏显示当前音质                 | ❌                                        | ✅                                        | 音质显示       |
| 按歌曲自己的采样率输出             | ✅ macOS 上还可把输出设备设为歌曲的采样率 | ✅ macOS 上还可把输出设备设为歌曲的采样率 |                |
| 自动播放（队列放完接着播相似的歌） | ❌                                        | ✅                                        | 自动播放       |

**播放上报**（开启「使用收听历史记录」时）

| 功能                         | MyGo Music + 本插件        | Ringo         | 插件缺它的原因 |
| ---------------------------- | -------------------------- | ------------- | -------------- |
| 歌曲开始                     | ✅                         | ✅            |                |
| 暂停、继续、拖动、播完、退出 | ✅ 按实际位置              | ✅ 按实际位置 |                |
| 从哪个专辑或歌单播放         | 部分：按最近打开的页面推测 | ✅            | 播放来源       |

**页面**

| 功能                                       | MyGo Music + 本插件 | Ringo | 插件缺它的原因 |
| ------------------------------------------ | ------------------- | ----- | -------------- |
| 首页、排行榜、专辑、艺人、歌单、电台、搜索 | ✅                  | ✅    |                |
| 3:4 竖卡片、大图这类版式                   | ❌                  | ✅    | 版式和动态封面 |
| 动态封面                                   | ❌                  | ✅    | 版式和动态封面 |
| 专辑页下方的推荐区块、唱片公司页           | ❌                  | ✅    | 版式和动态封面 |

**资料库**

| 功能                                           | MyGo Music + 本插件  | Ringo | 插件缺它的原因     |
| ---------------------------------------------- | -------------------- | ----- | ------------------ |
| 喜爱歌曲、专辑、歌单、最近添加                 | ✅                   | ✅    |                    |
| 新建、重命名、删除歌单                         | ✅                   | ✅    |                    |
| 往歌单里添加、移除歌曲，调整顺序               | ✅                   | ✅    |                    |
| 把专辑、歌单添加到资料库或移除                 | ✅                   | ✅    |                    |
| 单独把一首歌添加到资料库                       | 部分：喜爱时一并添加 | ✅    | 资料库状态         |
| 显示每首歌是否在资料库                         | ❌                   | ✅    | 资料库状态         |
| 专辑和歌曲的排序、查找                         | ❌                   | ✅    | 只交数据，不画界面 |
| 置顶内容：侧边栏显示，置顶、取消置顶、拖动排序 | ❌                   | ✅    | 只交数据，不画界面 |

**账户、歌词、界面**

| 功能                                      | MyGo Music + 本插件                                      | Ringo                                     | 插件缺它的原因     |
| ----------------------------------------- | -------------------------------------------------------- | ----------------------------------------- | ------------------ |
| 网页登录、填令牌、用远程 wrapper 里的账户 | ✅                                                       | ✅                                        |                    |
| 内置本地 wrapper（原生运行，无需虚拟机）  | ✅ macOS Apple 芯片 / Win x64 / Linux x64                | ✅ macOS Apple 芯片 / Win x64 / Linux x64 |                    |
| 多个账户                                  | 部分：一次一个，远程 wrapper 换账户要在设置里填 Apple ID | ✅ 点选切换                               | 设置没有列表       |
| 逐字歌词、翻译                            | ✅                                                       | ✅                                        |                    |
| 没有时间轴的歌词                          | 部分：能显示，但停在最后一行                             | ✅ 从头阅读                               | 歌词               |
| 界面和文案                                | MyGo Music 自己的                                        | 按 Apple Music 重排，用它的词             | 只交数据，不画界面 |

<a id="limits"></a>

### 插件方案的限制

MyGo Music 是支持多种音源的通用播放器，插件接口只要求音源交出歌曲、页面和音频。下面这些不是插件没做，而是这个接口目前没有给：

- **播放来源**：MyGo Music 让插件播放一首歌时只给歌曲 ID，不告诉是从哪个专辑或歌单播放的。插件把最近打开的、含有这首歌的专辑或歌单页当作来源；之后又从搜索、艺人页这类不说来源的地方播放时，会记到之前那张专辑或那个歌单名下。暂停、拖动、播完由插件自己的播放引擎掌握，按实际位置上报。
- **版式和动态封面**：页面区块没有版式字段，由 MyGo Music 按内容类型决定怎么排；专辑、歌单没有视频封面字段；专辑除了曲目也没有放其他区块的地方。
- **资料库状态**：歌曲没有「是否在资料库」字段，也没有把单曲添加到资料库的接口（只有收藏专辑和歌单），所以插件把喜爱一首歌做成同时添加到资料库。
- **设置没有列表**：MyGo Music 0.1.23 起设置有了开关和下拉菜单（无损分档用的就是它），但下拉菜单的选项要事先写在插件里，没有能列出 wrapper 上各个账户的列表，换账户仍要手填 Apple ID。
- **音质显示**：MyGo Music 的远程播放状态没有采样率、位深字段，界面上也没有显示音质的位置。
- **歌词**：整篇没有时间轴的歌词，MyGo Music 会把不带时间的 LRC 行丢掉，按每行 0 秒给又会停在最后一行。
- **自动播放**：队列放完后不会向插件要歌（只有电台会），所以没有自动播放。

另一些来自插件这种架构本身：

- **只交数据，不画界面**：页面长什么样、按钮放在哪、界面上的文字，都由 MyGo Music 决定，插件只能改自己交出去的标题（MyGo Music 0.1.24 起也包括「喜爱歌曲」「资料库专辑」两页的页面标题），「收藏」「喜欢」这类按钮和提示的说法改不了；页面也只在你点开时才向插件要。
- **运行环境**：插件跑在 MyGo Music 的 JavaScript 运行时里，每次调用最多 30 秒，内存上限 256 MB，没有 Node 接口。解密、下载和出声都放在随插件附带的 `amhelper` 里。
- **helper 要授权**：`amhelper` 是一个独立程序，要你在「插件」页里允许插件启动程序。没有 `amhelper` 的平台（如 Windows arm64）无法播放。

## 跟随 MyGo Music 更新

MyGo Music 发新版本后，会有一个自动化流程检查这个版本是否影响插件：Claude 阅读上游改动、实际运行测试，然后在[跟踪 issue](https://github.com/LYJW131/mygo-music-apple-music/issues/2) 里写下结论（无需更新、可选更新、需要更新或已失效）。它也对照上面的[插件方案的限制](#limits)，看这个版本的插件接口有没有补上其中某一条，有就把对应的功能做出来，和兼容性修复分开各提一个草稿 PR，并改掉这份清单。需要改的会尽快跟进并发布插件新版本，MyGo 会提示你更新。

## 隐私

- media-user-token 以**明文形式**保存在插件数据目录里，只发给 Apple，退出登录只删本机。在设置里填写的令牌也以明文保存在插件设置里。用 wrapper 里的账户登录时，令牌由 `amhelper` 从 wrapper 取来，同样保存在插件数据目录里。
- 开启「使用收听历史记录」时（默认开启），`amhelper` 按暂停、拖动和播完的实际位置，把播放行为和插件推测的来源专辑或歌单发给 Apple（`universal-activity-service.itunes.apple.com`），和 Apple Music 网页版上报的一样。
- Wrapper 密钥保存在插件设置里，只发给设置的 wrapper 地址。`amhelper` 只监听本机，要带随机路径才能访问；它在插件数据目录里缓存解密密钥、歌曲信息和播放过的歌（最多 2 GB，最久没播的先删），以及最近播放的 20 首你上传的歌曲。

## 许可证

[AGPL-3.0](LICENSE)，播放与无损底层共用 [amcore-go](https://github.com/AMDL-Web/amcore-go) 与 [native-lite](https://github.com/AMDL-Web/native-lite)，无损部分实现基于 [apple-music-downloader](https://github.com/AMDL-Web/apple-music-downloader)、[wrapper](https://github.com/WorldObservationLog/wrapper) 和 [Temari](https://github.com/WorldObservationLog/Temari)。仅供有 Apple Music 订阅的个人收听，与 Apple 无关；使用 music.apple.com 网页播放器接口，Apple 改接口时可能失效。
