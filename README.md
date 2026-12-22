# Remote

自托管的远程桌面。照着 **Tailscale + Sunshine + Moonlight** 这套组合的原理，把三样东西做进了一个程序里：

| 角色 | 对应的开源项目 | 干什么 |
|---|---|---|
| `remote coord` | Tailscale 协调服务器 + DERP 中继 | 管组网：设备登记、分发公钥和地址、帮忙打洞，打不通时转发加密包 |
| `remote host` | Sunshine | 装在**被连的电脑**上：抓屏、硬件/软件编码、打包发出去，声音一起走；收到的键鼠手柄注入系统 |
| `remote client` | Moonlight | 装在**你手边这台**上：收画面、解码显示，把键盘鼠标手柄传回去 |

一个 Go 写的可执行文件，没有 cgo，Windows / macOS / Linux 直接交叉编译。客户端界面在浏览器里，用 WebCodecs 硬件解码。

```
         你手边的电脑                                   家里的电脑
 ┌────────────────────────┐                   ┌──────────────────────────────┐
 │ 浏览器 (WebCodecs 解码) │                   │ ffmpeg 抓屏 + H.264 编码       │
 │        ▲  │ 键鼠/手柄    │                   │   │                 ▲ 注入键鼠 │
 │  视频帧 │  ▼             │                   │   ▼                 │ (uinput/  │
 │ remote client ─────────┼── QUIC（TLS 1.3，──┼─► remote host ───────┘ SendInput)│
 │   FEC 重组、请求关键帧   │   密钥钉死）       │   分片 + Reed-Solomon FEC      │
 └───────────┬────────────┘                   └──────────────┬───────────────┘
             │      优先：UDP 打洞直连 ◄──────────────────────► │
             │      备用：经中继转发（中继只看到密文）            │
             └──────────────────► remote coord ◄───────────────┘
                          登记 / 网络图 / 地址发现 / 中继
```

## 获取程序

**下载**：每次推送后 GitHub Actions 都会编出 6 个平台带内置程序的发布版。到仓库的 Actions → CI → 最近一次成功的运行 → Artifacts 里下载 `remote-binaries`（需要登录 GitHub，保留 14 天），解压后按系统挑一个，改名成 `remote`（Windows 是 `remote.exe`）放进 PATH：

| 文件 | 系统 |
|---|---|
| `remote-windows-amd64.exe` / `remote-windows-arm64.exe` | Windows 10 / 11 |
| `remote-darwin-arm64` / `remote-darwin-amd64` | Apple 芯片 / Intel 的 Mac |
| `remote-linux-amd64` / `remote-linux-arm64` | Linux |

**自己编**：需要 Go 1.24+、bash、curl、tar（带 xz）、unzip、gzip，然后 `./scripts/build.sh`，结果在 `dist/`。

**第一次运行被系统拦住**（程序没有代码签名）：

- **macOS**：终端里先去掉"从网上下载"的标记并加上执行权限，否则会提示"无法打开，因为无法验证开发者"：
  ```bash
  chmod +x remote-darwin-arm64
  xattr -d com.apple.quarantine remote-darwin-arm64
  ```
- **Windows**：SmartScreen 弹出"Windows 已保护你的电脑"时，点"更多信息"→"仍要运行"。第一次联网时防火墙会询问，要允许（至少"专用网络"），否则只能走中继。
- **Linux**：`chmod +x remote-linux-amd64`。

## 快速开始

需要一台**两边都能访问到的机器**跑协调服务器（一台便宜的云服务器即可；如果两台电脑在同一个局域网，随便哪台都行）。

**1. 协调服务器**（开放 TCP 和 UDP 的 7470 端口）

```bash
remote coord -listen :7470
```

第一次启动会生成并打印 auth key，保存在状态目录里，之后不变。

**2. 被连的电脑**

发布版（`scripts/build.sh` 编出来的）已经内置了 ffmpeg 和需要的驱动安装包，什么都不用另外装。第一次在这台电脑前运行一次 `remote setup`：它会解压内置的 ffmpeg，并安装驱动（Windows 的手柄驱动、Mac 的回环声卡、Linux 的键鼠权限），过程中会弹出管理员确认。

```bash
remote setup
remote host -control http://<协调服务器IP>:7470 -authkey <key> -name home-pc
```

（用 `go build` 自己编、没有内置的版本，需要自己装 [ffmpeg](https://ffmpeg.org/download.html) 并放进 PATH；没有 ffmpeg 时只能用 JPEG 兼容模式，Mac 上则完全不能抓屏。）

**3. 你手边的电脑**

```bash
remote client -control http://<协调服务器IP>:7470 -authkey <key> -name laptop
```

浏览器会打开 `http://127.0.0.1:47989`，列出网络里的主机，点一下就连。

**4. 第一次连接要配对**：主机会生成一个 4 位 PIN，显示在主机的终端日志里，也显示在主机的管理页 `http://127.0.0.1:47990`。把它输进客户端弹出的对话框，以后就不用再输了。这和 Moonlight 第一次连 Sunshine 要输 PIN 是一回事：证明两台电脑都在你手上。

串流中的快捷键（跟 Moonlight 一样的组合）：

| 快捷键 | 作用 |
|---|---|
| `Ctrl+Alt+Shift+Q` | 断开 |
| `Ctrl+Alt+Shift+S` | 显示/隐藏统计（路径、延迟、码率、FEC 修复数…） |
| `Ctrl+Alt+Shift+M` | 切换鼠标模式：绝对（办公）/ 锁定指针的相对模式（游戏） |
| `Ctrl+Alt+Shift+X` | 全屏（全屏时 Chrome/Edge 会锁定键盘，Win 键、Esc 也能传过去） |

## 三样东西各自怎么实现的

### 组网（Tailscale 的思路）

- **身份就是公钥。** 每台设备第一次运行时生成 ed25519 密钥（存在状态目录的 `node.key`）。协调服务器按公钥登记设备，分配名字和 `100.64.x.y` 的虚拟地址。
- **网络图。** 每台设备向协调服务器长轮询"网络图"：所有设备的公钥、在线状态、候选 UDP 地址（本机网卡地址 + 协调服务器看到的公网地址）。
- **打洞（disco）。** 要连某台设备时，同时做两件事：向它的每个候选地址发签名的 ping；通过中继给它发 "call me maybe"，让它同时 ping 回来。双方 NAT 都被"出站包"打开，第一个回来的 pong 就确定了直连路径。之后每 2 秒心跳，路径断了自动回落到中继，每 15 秒再找更好的路径（比如从公网地址换到局域网地址）。
- **magicsock。** QUIC 看到的对端地址是"某个公钥"，而不是 `ip:port`。底下走直连还是中继、NAT 映射有没有变，由 `internal/mesh/magicsock.go` 决定，上层连接不会断。这正是 Tailscale magicsock 的做法。
- **中继（DERP 的思路）。** 打不通时，包经协调服务器的 `/relay` 转发。中继只按公钥路由，看到的是 QUIC 密文。
- **端到端加密。** 设备之间全是 QUIC（TLS 1.3），证书由设备公钥自签，双方都校验对方证书里的公钥必须等于网络图里的那个（相当于 WireGuard 的静态公钥）。协调服务器和中继都解不开内容。

和 Tailscale 的区别：这里组的是**应用层**的网（像 Tailscale 的 `tsnet` 库），只给本程序用，不创建虚拟网卡，所以不需要管理员权限。

### 串流（Sunshine 的思路）

- **抓屏 + 编码**交给 ffmpeg 子进程：Linux 用 `x11grab`，Windows 用 DXGI 桌面复制（`ddagrab`），macOS 用 `avfoundation`；编码器 `-encoder auto` 时依次试 NVENC / QSV / AMF / VAAPI / VideoToolbox，都不行就用 libx264（`ultrafast` + `zerolatency`，无 B 帧）。
- **零额外延迟的分帧**：让 ffmpeg 输出 FLV 而不是裸 H.264。FLV 每帧带长度，编码器吐出一帧就能立刻发出去；裸流要等下一帧开头才知道上一帧结束，会多一帧延迟。
- **前向纠错**：每帧切成 1088 字节的分片，再加 Reed-Solomon 冗余分片（默认 20%，至少 2 片），用 QUIC 不可靠数据报发送。丢几个包也能当场恢复，不用重传。这和 Moonlight/Sunshine 的视频传输方式一样。
- **关键帧**：一帧实在恢复不了时，客户端不解码后面的残缺画面，而是要一个关键帧。ffmpeg 子进程没法被"命令"出关键帧，所以主机会重启编码器（有频率限制）；另外每 `-gop`（默认 4 秒）也有一个定期关键帧。
- **声音**：抓系统正在播放的声音，编码成 Opus（10 ms 一包），从 Ogg 里拆出来单独发。Windows 用 WASAPI 回环，Linux 用 PulseAudio/PipeWire 的监视源，macOS 用回环声卡。
- **键鼠手柄注入**：
  - Linux：`/dev/uinput` 虚拟设备，X11、Wayland、控制台都能用，手柄模拟成 Xbox 360。
  - Windows：`SendInput` 发扫描码（游戏里也认），手柄通过 ViGEmBus 驱动模拟。
  - macOS：Quartz 事件（`CGEventPost`），会自己算双击次数、按住拖动，带上修饰键状态。
  - 连接断开时自动松开所有按着的键，避免卡键。
- **没装 ffmpeg 时**：用纯 Go 抓屏 + JPEG，每帧都是独立图片，带宽大一些但什么都不用装。macOS 上纯 Go 抓屏需要 cgo，发布版没有，所以 Mac 的 JPEG 模式也由 ffmpeg 抓屏、编码成 JPEG。
- **网速跟不上时丢帧**：主机只缓冲两帧，发不出去就丢帧并要关键帧，而不是让画面排队、延迟越积越大。

### 客户端（Moonlight 的思路）

- Go 部分负责加入网络、连主机、收数据报、FEC 重组、丢帧时要关键帧，然后通过本机 WebSocket 把完整的帧交给浏览器。
- 浏览器用 **WebCodecs** 解码 H.264 / Opus（通常是硬件解码），画到 canvas 上；采集键盘（`KeyboardEvent.code` → 统一键码）、鼠标（绝对坐标或锁定指针的相对位移）、滚轮、触屏、手柄（Gamepad API，标准映射）。
- 本地网页只接受 `127.0.0.1`/`localhost` 的访问，WebSocket 校验 Origin，别的网站没法借你的浏览器连到主机上。

## 串流时能做什么

除了看画面、用键鼠手柄控制，串流页面顶部的工具栏（鼠标移到最上面出现）还有这些常见远控软件都有的功能：

| 功能 | 怎么用 | 说明 |
|---|---|---|
| **剪贴板同步** | 自动 | 两边复制的文字会同步到对方。Chrome / Edge 第一次会问是否允许读取剪贴板，允许后双向自动同步；Safari / Firefox 不允许网页在后台读剪贴板，主机→本机仍是自动的，本机→主机要点一下工具栏的"剪贴板"。只同步文字，最大 512 KB。 |
| **文件传输** | 工具栏"文件"，或直接把文件拖到画面上 | 浏览主机上的文件夹（Windows 从"此电脑"的各个盘开始），点文件即下载到本机；"上传到此文件夹"或拖进文件列表，上传到正在看的文件夹；拖到画面上，上传到主机的"下载"文件夹。同名文件不会被覆盖，会自动改名。 |
| **多显示器** | 工具栏的显示器下拉框（主机有多块屏时出现） | 随时切换要看的屏幕，鼠标位置自动对应到那块屏；每台主机记住上次的选择。 |
| **快捷键** | 工具栏"快捷键 ▾" | 按主机系统列出浏览器里按不出来的组合键：Windows 的 Win、Alt+Tab、Win+D、Ctrl+Shift+Esc、Alt+F4、Win+Shift+S 等；Mac 的 ⌘空格、⌘Tab、调度中心、强制退出、截图等；Linux 的 Super、Alt+Tab、Ctrl+Alt+T 等。 |
| **锁定主机** | 快捷键菜单里的"锁定主机屏幕" | Win+L 这类系统保留的组合键没法远程按，所以由主机直接调用系统锁屏（Windows `LockWorkStation`、Mac ⌃⌘Q、Linux `loginctl`）。 |
| **输入文本** | 快捷键菜单里的"输入文本…" | 把一段文字按字符发过去，不受主机的键盘布局和输入法影响，适合输密码、输中文。 |
| **媒体键** | 直接按 | 音量、静音、播放/暂停、上一首/下一首在 Windows、Mac、Linux 主机上都能用（Mac 上走系统的媒体键事件）。 |

## 命令参数

所有子命令的 `-control`、`-authkey` 也可以用环境变量 `REMOTE_CONTROL`、`REMOTE_AUTHKEY` 提供。`remote <子命令> -h` 看完整列表。

**`remote coord`**

| 参数 | 默认 | 说明 |
|---|---|---|
| `-listen` | `:7470` | TCP（API + 中继）和 UDP（地址发现）用同一个端口号 |
| `-authkey` | 自动生成 | 设备加入网络要用的密钥 |
| `-tls-cert` / `-tls-key` | 无 | 证书。**放公网上时强烈建议开**，见下面"安全" |
| `-state` | 用户配置目录 | 存 auth key 和设备名单 |

**`remote host`**

| 参数 | 默认 | 说明 |
|---|---|---|
| `-name` | 主机名 | 在网络里显示的名字 |
| `-ffmpeg` | `auto` | `auto` 用内置的 ffmpeg，没有内置时用 PATH 里的；也可以写一个 ffmpeg 的路径 |
| `-capture` | `auto` | `auto` 本机主屏幕；`test` 测试图案；或自定义 ffmpeg 输入参数，比如 `-capture "-f x11grab -framerate {fps} -i :1"`、Windows 上用 `-capture "-f lavfi -i ddagrab=framerate={fps},hwdownload,format=bgra"` |
| `-encoder` | `auto` | `libx264`、`h264_nvenc`、`h264_qsv`、`h264_amf`、`h264_vaapi`、`h264_videotoolbox` |
| `-audio` | `auto` | `auto`（抓系统正在播放的声音，见下面各平台说明）、`off`、`test`，或自定义 ffmpeg 输入参数 |
| `-gop` | `4s` | 定期关键帧间隔 |
| `-fec` | `20` | FEC 冗余百分比；网络差就调大 |
| `-admin` | `127.0.0.1:47990` | 本地管理页（配对 PIN、已配对设备、取消配对） |
| `-no-input` | 关 | 只给看，不接受控制 |
| `-no-clipboard` | 关 | 关闭剪贴板同步 |
| `-no-files` | 关 | 关闭文件传输（浏览、下载、上传） |
| `-files-dir` | 用户的"下载"文件夹 | 拖到画面上的文件存到哪里 |
| `-port` | `41641` | 本地 UDP 端口；路由器能做端口映射的话，映射这个端口直连更稳 |
| `-pointer-region` | `screen` | Windows：绝对鼠标坐标对应主屏幕；如果用 `-capture` 抓了整个虚拟桌面，就设成 `desktop` |

**`remote client`**

| 参数 | 默认 | 说明 |
|---|---|---|
| `-ui` | `127.0.0.1:47989` | 本地网页地址 |
| `-connect` | 无 | 打开后直接连这台主机 |
| `-open` | `true` | 自动打开浏览器 |

**`remote setup`**：在被控电脑上运行一次，准备主机需要的组件，见下面"内置的第三方程序"。`remote install host` 也会先做这一步。

**`remote licenses`**：显示内置第三方程序的许可证和源码地址。

**`remote peers -control ... -authkey ...`**：列出网络里的设备、在线状态、候选地址。它只向协调服务器查询，不加入网络，所以不会影响本机正在运行的客户端或主机；本机客户端在运行时，还会显示到每台设备走的是直连还是中继。

调试用：`-force-relay`（不打洞，只走中继）、`-debug-loss 0.05`（随机丢 5% 收到的包，用来看 FEC 的效果）。

## 各平台说明

| | 抓屏 | 编码 | 声音 | 键鼠 | 手柄 | 开机自启 |
|---|---|---|---|---|---|---|
| Windows | ✅ DXGI 桌面复制（ddagrab），旧版 ffmpeg 退回 gdigrab | ✅ NVENC / QSV / AMF / x264 | ✅ WASAPI 回环，什么都不用装 | ✅ SendInput（扫描码） | ✅ 虚拟 Xbox 360（需装 ViGEmBus 驱动） | ✅ 登录时的计划任务 |
| macOS | ✅ AVFoundation | ✅ VideoToolbox / x264 | ✅ 需要回环声卡（BlackHole 等，自动识别） | ✅ Quartz 事件（CGEvent） | ❌ 系统不允许（见下） | ✅ LaunchAgent |
| Linux (X11) | ✅ x11grab | ✅ NVENC / VAAPI / QSV / x264 | ✅ PulseAudio / PipeWire | ✅ uinput | ✅ uinput（模拟 Xbox 360） | ✅ systemd 用户服务 |
| Linux (Wayland) | 需自定义 `-capture`（kmsgrab / pipewire） | ✅ | ✅ | ✅ uinput | ✅ | ✅ |

| | 剪贴板 | 文件传输 | 选择显示器 | 锁定屏幕 |
|---|---|---|---|---|
| Windows | ✅ 系统剪贴板 API | ✅ | ✅ 按 DXGI 输出编号（第二块显卡上的屏幕用 gdigrab） | ✅ |
| macOS | ✅ pbcopy / pbpaste | ✅ | ✅ | ✅ |
| Linux (X11) | ✅ 需装 `xclip` 或 `xsel` | ✅ | ✅ | ✅ |
| Linux (Wayland) | ✅ 需装 `wl-clipboard` | ✅ | 需自定义 `-capture` | ✅ |

客户端（`remote client`）三个平台都一样：在 Chrome / Edge / Safari 里打开本地网页。

### Windows 主机

- **抓屏**：ffmpeg 6.0 以上自带 `ddagrab`（DXGI 桌面复制，Sunshine 用的也是这个），能抓全屏游戏，CPU 占用低，会自动选用；旧版 ffmpeg 用 `gdigrab`。默认抓**主显示器**，多块屏可以在串流页面里切换。
- **声音**：直接用 WASAPI 回环抓"默认播放设备正在播的声音"，不用开"立体声混音"或装虚拟声卡。
- **手柄**：需要 [ViGEmBus 驱动](https://github.com/nefarius/ViGEmBus)（Sunshine 也要求装它）。发布版内置了它的安装程序，`remote setup` 会弹出管理员确认和安装向导。客户端插上手柄后，主机会出现一个虚拟 Xbox 360 手柄。程序直接跟驱动通信，不需要额外的 DLL。
- **权限和运行方式**：主机以**当前登录用户**的身份运行（`remote install host` 装的是"登录时运行"的计划任务，不是系统服务）。这意味着：
  - **管理员窗口**：Windows 不允许普通权限的程序操作管理员窗口（任务管理器、安装程序、注册表编辑器等）。想操作它们，要用管理员身份运行主机：在"以管理员身份运行"的终端里执行 `remote install host ...`，计划任务就会以最高权限启动（不会每次登录都弹 UAC）。
  - **UAC 提示**：默认 UAC 的"是/否"对话框显示在单独的**安全桌面**上，远程既看不到也点不了，画面会像卡住一样，要在主机前点掉。如果主机已经用管理员身份运行，又经常要远程确认 UAC，可以把 UAC 提示改到普通桌面显示（会降低一点安全性）：`secpol.msc` → 本地策略 → 安全选项 →"用户帐户控制: 提示提升时切换到安全桌面"设为"已禁用"（家庭版没有 secpol，可设注册表 `HKLM\SOFTWARE\Microsoft\Windows\CurrentVersion\Policies\System` 的 `PromptOnSecureDesktop` 为 0）。
  - **登录界面 / 锁屏**：Windows 的登录界面只有以 SYSTEM 身份运行的系统服务才能抓屏和操作（Sunshine 装成系统服务就是为了这个）。本程序目前不支持系统服务方式，所以**主机需要保持登录状态**：远程"锁定主机屏幕"之后就没法远程解锁了（页面上会先确认）；重启后也要有人登录一次，或者设置自动登录（`netplwiz` 里取消"要使用本计算机，用户必须输入用户名和密码"）。
- **高分屏**：程序按物理像素工作，缩放 150% 之类的显示器上鼠标位置也是准的。

### macOS 主机

- **ffmpeg**：抓屏（H.264 和 JPEG 模式都是）由 ffmpeg 的 `avfoundation` 完成。发布版内置；自己编的版本要 `brew install ffmpeg`。
- **权限**：主机需要两项隐私权限，`remote setup` 会直接打开这两个设置页：
  - **屏幕录制**（系统设置 → 隐私与安全性 → 屏幕与系统录音）：没有它只能抓到桌面壁纸、看不到窗口内容。
  - **辅助功能**（系统设置 → 隐私与安全性 → 辅助功能）：没有它系统会悄悄丢掉键鼠事件（主机日志里会有提示），快捷键菜单里的"锁定主机屏幕"、媒体键也靠它。
  - 授权给谁：在终端里手动运行时，授权给**终端**（Terminal / iTerm）；用 `remote install host` 开机自启时没有终端，要授权给 **`remote` 程序本身**——在设置页里点"+"，按 `⌘⇧G` 输入程序的完整路径添加。授权后要重启主机（`remote uninstall host && remote install host ...`，或注销再登录）。
  - **替换成新版本后要重新授权**：程序没有签名，系统按文件识别它，换了文件就要在两个列表里把旧条目删掉、重新添加。
  - macOS 15 起，系统会定期（约每月）再问一次是否继续允许屏幕录制，需要在主机前点"允许"。
  - 如果弹出"允许查找本地网络上的设备"，请允许，否则同一局域网里的直连会失败，只能走中继。
- **锁屏**：锁定后能不能远程解锁取决于系统版本（锁屏界面上抓屏和输入可能被系统拦住），不确定时别远程锁定。
- **声音**：macOS 没有抓系统声音的公开接口，需要装回环声卡 [BlackHole](https://github.com/ExistentialAudio/BlackHole)。发布版内置了它的安装包，`remote setup` 会安装（要输入登录密码），然后打开"音频 MIDI 设置"：在里面建一个"多输出设备"（扬声器 + BlackHole）并设为系统输出，这一步需要手动点。主机会自动找到 BlackHole / Loopback / Soundflower 等设备。Sunshine 在 Mac 上也是这样要求的。
- **手柄**：macOS 不允许普通程序创建虚拟手柄（需要苹果签发的 DriverKit 驱动），所以 Mac 主机不支持手柄。Sunshine 在 Mac 上也不支持。
- 这些功能直接调用系统框架（通过 purego），不需要 cgo，可以从任何平台交叉编译。

### Linux 主机

- **剪贴板**：需要装 `xclip` 或 `xsel`（X11），或 `wl-clipboard`（Wayland），比如 `sudo apt install xclip`。
- **输入文本**（快捷键菜单里）：需要装 `xdotool`；没装时菜单里不显示这一项。
- **多显示器**：默认像以前一样抓整个 X 屏幕（所有显示器拼在一起），也可以在串流页面里只看其中一块。
- **uinput 权限**：运行主机的用户要能写 `/dev/uinput`。`remote setup` 会加一条 udev 规则（`TAG+="uaccess"`，让当前在本机图形界面登录的用户可用，和 Steam 的做法一样），需要 sudo 密码。也可以手动 `sudo setfacl -m u:$USER:rw /dev/uinput`。

### 开机自启

```bash
remote install host -control http://<协调服务器IP>:7470 -authkey <key> -name home-pc
remote uninstall host
```

参数和 `remote host` 一样。`install` 会先检查参数，然后按系统设置自启：

- **Linux**：图形会话里的 systemd 用户服务
- **macOS**：LaunchAgent
- **Windows**：登录时运行的计划任务，日志写在状态目录的 `remote.log`。任务用电池时也运行、不会被 72 小时限时停掉；程序出错退出（比如登录时还没联网）会自己隔几秒重试。后台运行时调用 ffmpeg 不会弹出控制台窗口。

`remote install client ...` 也可以用，自启时默认不弹浏览器。

自启的主机在**用户登录后**才运行（Windows 计划任务、macOS LaunchAgent、Linux 图形会话里的用户服务都是这样），所以重启后要有人登录一次，或者打开系统的自动登录。

### 其他

- 浏览器：最新版 Chrome / Edge / Safari 都支持 WebCodecs H.264；不支持时客户端会自动退回 JPEG 模式。
- Windows 防火墙第一次运行会弹窗，允许即可，否则只能走中继。
- 更新版本：停掉旧的（`remote uninstall host`，或关掉运行中的窗口），替换文件，再 `remote install host ...`。macOS 换文件后要重新授权，见上面。

## 内置的第三方程序

`scripts/build.sh` 编每个平台时，会下载这个平台需要的程序，压缩后嵌进可执行文件（`internal/bundle`）：

| 程序 | 平台 | 用途 | 许可证 | 来源 |
|---|---|---|---|---|
| FFmpeg（GPL 版，含 x264） | 全部 | 抓屏、编码、声音编码 | GPL v3 | Windows / Linux：[BtbN/FFmpeg-Builds](https://github.com/BtbN/FFmpeg-Builds)；macOS：[eugeneware/ffmpeg-static](https://github.com/eugeneware/ffmpeg-static) |
| ViGEmBus 1.22 | Windows | 虚拟 Xbox 360 手柄驱动 | BSD 3-Clause | [nefarius/ViGEmBus](https://github.com/nefarius/ViGEmBus)（校验 SHA-256） |
| BlackHole 2ch | macOS | 回环声卡驱动 | GPL v3 | [existential.audio](https://existential.audio/blackhole/) |

- 程序因此会变大：Windows / Linux 约 60–80 MB，macOS 约 30–40 MB。第一次用到时解压到用户缓存目录（按 SHA-256 校验），以后直接用。
- 它们都是独立的程序（ffmpeg 作为子进程调用，驱动只运行安装程序），你自己的代码不受 GPL 影响。但**分发发布版时**要附上它们的许可证（`dist/THIRD_PARTY_NOTICES-*.txt`，也可以用 `remote licenses` 查看），并按 GPL 让拿到程序的人能获得对应的 FFmpeg / BlackHole 源码。
- 下载缓存在 `.cache/deps`，删掉它就会取最新的 ffmpeg。`BUNDLE=0 ./scripts/build.sh` 编不带内置程序的小版本；各个下载地址都可以用环境变量换掉（见 `scripts/deps.sh`）。
- 驱动需要管理员同意才能装，所以不会在后台偷偷安装，而是在 `remote setup`（或 `remote install host`）时由坐在电脑前的人确认。

## 安全

- 设备之间的内容（画面、声音、键鼠）是端到端加密的，协调服务器和中继看不到。
- 但网络图（谁的公钥是什么）是协调服务器下发的。**如果协调服务器用明文 HTTP 放在公网上，中间人可以偷看 auth key、伪造网络图。** 公网部署请用 `-tls-cert/-tls-key`（比如 Let's Encrypt 证书），客户端用 `https://` 地址。
- 加入网络只是"能连"，**能不能看和控制，取决于主机上的配对**。PIN 每个只能试 3 次、2 分钟过期；同一设备 30 秒内重复申请拿到的是同一个 PIN，每小时最多 5 个；所有设备加起来一小时输错 10 次就暂停配对一小时，累计输错 30 次就锁定配对，直到重启主机。
- 已配对设备可以在主机管理页取消；取消后它正在进行的串流会立刻断开。
- **配对过的设备能浏览、下载主机用户能读的所有文件，也能往主机上传文件**（和它能用键鼠做的事一样多）。不需要的话用 `-no-files` 关掉；上传只会新建文件，不会覆盖已有的。主机日志会记下每一次上传和下载。
- 本机客户端的文件接口是普通 HTTP，为了不让别的网站借你的浏览器调用，每个请求都要带一个只有本地网页能读到的随机令牌，并且拒绝跨站请求。
- 设备注册时，名字、地址、系统和"是否主机"都在签名范围内，别人截到一次注册请求也改不了这些信息。
- 主机的管理页和客户端网页只监听本机回环地址。

## 开发

```bash
go test ./...                 # 单元测试 + 端到端测试（装了 ffmpeg 会测 H.264 + 声音）
go run ./cmd/remote coord ... # 本地跑
./scripts/build.sh            # 交叉编译到 dist/，带内置的 ffmpeg 和驱动（BUNDLE=0 不带）
```

端到端测试（`internal/e2e`）在一个进程里起协调服务器、主机、客户端，通过客户端的网页接口完整走一遍：先输错 PIN、再输对、开始串流、收视频帧和声音包、发键鼠事件并在主机侧核对。分别覆盖了 JPEG、H.264 直连、H.264 纯中继、H.264 + 10% 丢包。另有测试检查：取消配对会立刻断开正在进行的串流并通知网页，别的设备连上又断开不会松开正在操作的那台按住的键；剪贴板双向同步；文件上传（含路径穿越、重名）、列目录、下载，以及没令牌、跨站、未配对时被拒绝；串流中途切换显示器后画面马上恢复。

代码结构：

```
cmd/remote          命令行入口
internal/key        设备身份密钥
internal/disco      打洞用的签名小消息（ping / pong / call-me-maybe / 地址发现）
internal/coord      协调服务器：登记、网络图、地址发现、中继
internal/mesh       节点：magicsock（选路）、中继客户端、钉死公钥的 TLS、QUIC
internal/stream     串流协议：控制消息、视频分片 + Reed-Solomon FEC、输入事件
internal/host       主机：ffmpeg 抓屏编码、FLV/Ogg 拆包、JPEG 兜底、配对、键鼠注入、管理页
internal/client     客户端：会话桥接 + 网页（web/）
internal/bundle     发布版内置的 ffmpeg / 驱动安装包，用到时解压并校验
internal/e2e        端到端测试
```

## 还没做的

- HEVC / AV1、HDR。
- 剪贴板里的图片和文件（现在只同步文字）。
- 远程发送 Ctrl+Alt+Del（Windows 只允许以系统服务运行的程序模拟它）。
- 手柄震动回传。
- 路由器端口映射（UPnP / NAT-PMP）和多中继选择；两边都是对称型 NAT 时只能走中继。
- Windows 锁屏、UAC 安全桌面上的抓屏和操作（要像 Sunshine 那样装成系统服务）。
