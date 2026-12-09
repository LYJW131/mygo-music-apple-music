# Apple Music for MyGo Music

[![在 MyGo Music 中安装](docs/install-badge.svg)](https://lyjw131.github.io/mygo-music-apple-music/install.html)

在 [MyGo Music](https://github.com/egoist/mygo-music) 里搜索和播放 Apple Music。内置纯 Go（`CGO_ENABLED=0`）进程内原生无损引擎，支持至高 24-bit/192 kHz ALAC 高解析度无损、杜比全景声、HE-AAC 与 256 kbps AAC，覆盖全部 6 个桌面平台。

[English](README.en.md)

> [!NOTE]
> **1.0.0 纯 Go 原生引擎主要变化与升级说明**
>
> - **全 6 平台开箱即用纯 Go 原生引擎**：底层切换为进程内纯 Go [amcore-hiro-go](https://github.com/SyngUp/amcore-hiro-go)，不再需要外部 wrapper 服务器、`native-lite` 运行时下载或虚拟机；macOS（Apple 芯片 / Intel）、Windows（x64 / arm64）与 Linux（x64 / arm64）全部开箱即播高解析度无损与杜比全景声。
> - **零回环音频监听与直接出声**：音频解密与播放全部在 `amhelper` 进程内直通完成，不占用本地 TCP 回环端口、无需 ffmpeg；**必须**在「插件 → Apple Music」里允许启动程序。
> - **精简设置与平滑升级**：移除已废弃的 **Wrapper 地址 / 密钥 / 账户** 与 **登录来源** 设置项（旧版本遗留配置自动忽略不报错）；默认直接用 Apple ID 登录畅享无损，同时额外保留可选的 **Media User Token** 登录（仅播放 256 kbps AAC）。
> - **最低版本**：需要 MyGo Music `0.1.23` 及以上。

## 安装和使用

1. 点上方徽章安装，或在侧边栏「插件 → `+`」粘贴 `https://github.com/LYJW131/mygo-music-apple-music`（MyGo Music 0.1.25 及更早版本里，「插件」在「设置」里，下同）。
2. 音源切到 **Apple Music**，在「插件 → Apple Music」里允许启动程序。
3. 点击登录，在弹出的原生登录窗口中输入 Apple ID、密码与双重认证验证码即可。
4. 按需在插件设置里选择**音质**（默认**高解析度无损**）。

## 功能与技术亮点

- **完整目录与资料库**：首页推荐、排行榜、电台、搜索、最近添加、资料库专辑与歌单、收藏与资料库管理、新建/重命名/删除/编辑歌单、播放上传歌曲、逐字歌词与翻译。
- **纯 Go 进程内原生无损**：基于 [amcore-hiro-go](https://github.com/SyngUp/amcore-hiro-go) 在进程内完成 Apple ID 认证、设备注册与硬件加速 AES-128-CBC 解密，全 6 个桌面平台零外部依赖、零运行时下载、零空闲常驻容器。
- **原采样率直出播放**：底层与 [Ringo](https://github.com/LYJW131/ringo) 共用纯 Go 的 `amcore-hiro-go/player` 引擎，由 `amhelper` 直接输出音频，绕过 MyGo Music 固定 48 kHz 重采样（macOS 默认支持**匹配硬件采样率**，退出自动恢复）。
- **播放体验细节**：内置**音量平衡**（按 Apple 单曲/专辑响度拉齐）、**歌曲缓存**（默认 2 GB，重播秒开）以及按真实播放位置上报的**收听历史记录**（可在插件设置里关闭）。

<a id="ringo"></a>

## 与 Ringo 对照

[Ringo](https://github.com/LYJW131/ringo) 是同一作者的独立 Apple Music 客户端，底层播放与原生解密和本插件共用同一套纯 Go `amcore-hiro-go` 实现。两边播放能力、音质档位、逐字歌词、歌单编辑与全平台内置无损已基本一致，核心差别在上层界面（插件只能交数据，Ringo 直接改应用本身）。

### 界面与功能差异（左：MyGo Music + 插件，右：Ringo）

下面只列有差异的地方：图上能直接看出的写在对照图旁边，图上看不出的列在下方表格里。

- **主页与侧边栏**：Ringo 采用 Apple Music 3:4 竖版推荐卡片与大图版式，侧边栏支持置顶内容（置顶、取消置顶与拖动排序），底部播放栏显示当前音质，界面和文案也按 Apple Music 习惯重排；插件只能交出数据，版式、播放栏与文案都由 MyGo Music 决定。

  ![主页与侧边栏对比：左 MyGo Music + 插件，右 Ringo](docs/compare/home.jpg)

- **搜索**：Ringo 按「最佳结果」「艺人」「专辑」等区块聚合展示全部结果；插件受限于 MyGo Music 搜索页，只能按歌曲、歌手、专辑、歌单分标签切换。

  ![搜索对比：左 MyGo Music + 插件，右 Ringo](docs/compare/search.jpg)

- **艺人页**：Ringo 提供全宽艺人页头、艺人简介（`i`）、最新发行与横向多列「歌曲排行」；插件页头是圆头像加纯歌曲列表。

  ![艺人页对比：左 MyGo Music + 插件，右 Ringo](docs/compare/artist.jpg)

- **专辑页**：Ringo 有封面取色渐变背景、音质标识（如「高解析度无损」）、版权与唱片公司跳转页，以及下方的「更多作品」「其他版本」推荐区块；插件页头不取色，也没有音质标识、唱片公司页和专辑下方推荐。

  ![专辑页对比：左 MyGo Music + 插件，右 Ringo](docs/compare/album.jpg)

- **资料库**：Ringo 支持按标题 / 最近添加与升序 / 降序排序、仅看喜爱筛选以及页内即时查找；插件资料库只能平铺浏览。

  ![资料库对比：左 MyGo Music + 插件，右 Ringo](docs/compare/library.jpg)

- **多账户与设置**：Ringo 支持同时保存多个不同地区账户并一键切换，并内置订阅状态与已授权设备管理界面；插件一次只能登录一个账户。

  ![账户与设置对比：左 MyGo Music + 插件，右 Ringo](docs/compare/accounts.jpg)

**图中未展示的其他差异**（最后一列对应下方[插件方案的限制](#limits)）：

| 差异项                                         | MyGo Music + 本插件              | Ringo       | 插件缺它的原因 |
| ---------------------------------------------- | -------------------------------- | ----------- | -------------- |
| 自动播放（队列放完接着播相似的歌）             | ❌                               | ✅          | 自动播放       |
| 动态封面（主页卡片、专辑与艺人页头、播放视图） | ❌                               | ✅          | 版式和动态封面 |
| 收听历史播放来源（从哪个专辑或歌单播放）       | 部分：按最近打开的页面推测       | ✅          | 播放来源       |
| 单曲资料库状态（显示 / 单独添加单曲到资料库）  | 部分：无状态显示，喜爱时一并添加 | ✅          | 资料库状态     |
| 没有时间轴的歌词                               | 部分：能显示，但停在最后一行     | ✅ 从头阅读 | 歌词           |

<a id="limits"></a>

### 插件方案的限制

MyGo Music 是支持多种音源的通用播放器，插件接口只要求音源交出歌曲、页面和音频。下面这些不是插件没做，而是这个接口目前没有给：

- **播放来源**：MyGo Music 让插件播放一首歌时只给歌曲 ID，不告诉是从哪个专辑或歌单播放的。插件把最近打开的、含有这首歌的专辑或歌单页当作来源；之后又从搜索、艺人页这类不说来源的地方播放时，会记到之前那张专辑或那个歌单名下。暂停、拖动、播完由插件自己的播放引擎掌握，按实际位置上报。
- **版式和动态封面**：页面区块没有版式字段，由 MyGo Music 按内容类型决定怎么排；专辑、歌单没有视频封面字段；专辑除了曲目也没有放其他区块的地方。
- **资料库状态**：歌曲没有「是否在资料库」字段，也没有把单曲添加到资料库的接口（只有收藏专辑和歌单），所以插件把喜爱一首歌做成同时添加到资料库。
- **设置没有列表**：MyGo Music 0.1.23 起设置有了开关和下拉菜单（音质分档用的就是它），但下拉菜单的选项要事先写在插件里，没有能列出已登录多账户或已授权设备的动态列表界面。
- **音质显示**：MyGo Music 的远程播放状态没有采样率、位深字段，界面上也没有显示音质的位置。
- **歌词**：整篇没有时间轴的歌词，MyGo Music 会把不带时间的 LRC 行丢掉，按每行 0 秒给又会停在最后一行。
- **自动播放**：队列放完后不会向插件要歌（只有电台会），所以没有自动播放。

另一些来自插件这种架构本身：

- **只交数据，不画界面**：页面长什么样、按钮放在哪、界面上的文字，都由 MyGo Music 决定，插件只能改自己交出去的标题（MyGo Music 0.1.24 起也包括「喜爱歌曲」「资料库专辑」两页的页面标题），「收藏」「喜欢」这类按钮和提示的说法改不了；页面也只在你点开时才向插件要。
- **运行环境**：插件跑在 MyGo Music 的 JavaScript 运行时里，每次调用最多 30 秒，内存上限 256 MB，没有 Node 接口。认证、解密、下载和出声都放在随插件附带的纯 Go `amhelper` 里。
- **helper 要授权**：`amhelper` 是一个独立程序，要你在「插件」页里允许插件启动程序。没有 `amhelper` 的平台无法登录和播放。

## 音质档位说明

插件设置里的**音质**支持：**高解析度无损**（默认，最高 24-bit/192 kHz ALAC）、**无损**（最高 24-bit/48 kHz ALAC）、**杜比全景声（耳机 / 扬声器）**、**高效**（HE-AAC）与**高质量**（256 kbps AAC）。歌曲无对应规格时自动回退可用音质。

<a id="media-user-token"></a>

## 可选：仅使用 Media User Token 登录（256 kbps AAC）

如果账户启用了通行密钥/安全密钥、不想输入 Apple ID 密码，或只需要 256 kbps AAC，可直接通过浏览器的 `media-user-token` 登录（由插件自身进程内处理，不影响无损模式）：

1. 在浏览器已登录的 [music.apple.com](https://music.apple.com) 打开开发者工具（F12），在「Application / 存储 → Cookies → `https://music.apple.com`」复制 `media-user-token`。
2. 粘贴到「插件 → Apple Music → **Media User Token**」（整段 Cookie 亦可）。填好即登录并播放 256 kbps AAC 与上传歌曲；清空即退出并切回原生 Apple ID 无损登录。

## 跟随 MyGo Music 更新

MyGo Music 发新版本后，自动化流程会检查上游改动并跑实机测试，在[跟踪 issue](https://github.com/LYJW131/mygo-music-apple-music/issues/2) 记录结论，并对照[插件方案的限制](#limits)自动跟进新解锁的能力。

## 隐私

- Apple ID 凭据仅直接发往 Apple，不在本地保存明文密码；会话与 `media-user-token` 仅保存在本机插件数据目录中，退出登录即清除活动状态。
- 开启「使用收听历史记录」（默认开）时，`amhelper` 按真实播放位置向 Apple 上报播放记录，与网页版一致。
- 音频流在 `amhelper` 进程内直接传输，不开放本地回环端口；仅在展示你上传的私人歌单封面或打开登录窗口时按需建立本机回环随机路径。本地缓存密钥、歌曲信息、播过的歌（默认最多 2 GB）与最近 20 首上传曲目。

## 致谢与许可证

[AGPL-3.0](LICENSE)。仅供有 Apple Music 订阅的个人收听，与 Apple 无关。

- 底层播放、原生协议与无损解密由纯 Go 库 [amcore-hiro-go](https://github.com/SyngUp/amcore-hiro-go) 提供，其原始实现来自 [Hiro](https://github.com/SyngUp/Hiro)（项目名来自 [Hiro Shinosawa (篠澤広)](https://bangumi.tv/character/153582)）。
