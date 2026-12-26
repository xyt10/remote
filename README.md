# Remote

自托管的远程桌面。照着 **Tailscale + Sunshine + Moonlight** 这套组合的原理，把三样东西做进了一个程序里：

| 角色 | 对应的开源项目 | 干什么 |
|---|---|---|
| `remote coord` | Tailscale 协调服务器 + DERP 中继 | 管组网：设备登记、分发公钥和地址、帮忙打洞，打不通时转发加密包 |
| `remote host` | Sunshine | 装在**被连的电脑**上：抓屏、硬件/软件编码、打包发出去，声音一起走；收到的键鼠手柄注入系统 |
| `remote client` | Moonlight | 装在**你手边这台**上：收画面、解码显示，把键盘鼠标手柄传回去 |

一个 Go 写的可执行文件，没有 cgo，Windows / macOS / Linux 直接交叉编译。窗口、设置、串流都是程序自己画的原生界面，没有网页，也不需要浏览器；画面用系统的硬件解码（Windows 的 Media Foundation、macOS 的 VideoToolbox）。

```
         你手边的电脑                                   家里的电脑
 ┌────────────────────────┐                   ┌──────────────────────────────┐
 │ 窗口（系统硬件解码）     │                   │ ffmpeg 抓屏 + H.264 编码       │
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

**下载**（[所有版本](https://github.com/xyt10/remote/releases)，不用登录）：

| 系统 | 文件 |
|---|---|
| Windows 10 / 11 | [remote-windows-amd64.exe](https://github.com/xyt10/remote/releases/latest/download/remote-windows-amd64.exe)，ARM 处理器用 [remote-windows-arm64.exe](https://github.com/xyt10/remote/releases/latest/download/remote-windows-arm64.exe) |
| Mac，Apple 芯片 | [Remote-mac-apple-silicon.zip](https://github.com/xyt10/remote/releases/latest/download/Remote-mac-apple-silicon.zip)，解压出 `Remote.app` |
| Mac，Intel 芯片 | [Remote-mac-intel.zip](https://github.com/xyt10/remote/releases/latest/download/Remote-mac-intel.zip)，解压出 `Remote.app` |
| Linux 桌面（带窗口） | [remote-linux-amd64-desktop](https://github.com/xyt10/remote/releases/latest/download/remote-linux-amd64-desktop)，ARM 用 [remote-linux-arm64-desktop](https://github.com/xyt10/remote/releases/latest/download/remote-linux-arm64-desktop) |
| Linux 服务器（没有窗口，跑协调服务器或被控端） | [remote-linux-amd64](https://github.com/xyt10/remote/releases/latest/download/remote-linux-amd64)，ARM 用 [remote-linux-arm64](https://github.com/xyt10/remote/releases/latest/download/remote-linux-arm64) |

同样的文件也在仓库的 [Packages](https://github.com/xyt10/remote/packages) 里，点开版本，在 Assets 一栏下载。下文命令里的 `remote` 指你下载的那个文件；用 `Remote.app` 的话，命令行程序是 `Remote.app/Contents/MacOS/remote`。

想试还没发布的改动：Actions → CI → 最近一次成功的运行 → Artifacts（需要登录 GitHub，保留 14 天）。

**自己编**：需要 Go 1.25+、bash、curl、tar（带 xz）、unzip、gzip，然后 `./scripts/build.sh`，结果在 `dist/`。直接用 `go build` 的话，Linux 上要加 `-tags desktop` 才有窗口。

**第一次运行被系统拦住**（程序没有代码签名）：

- **macOS**：第一次打开会提示无法验证开发者。到 系统设置 → 隐私与安全性，拉到下面点"仍要打开"；或者在终端里去掉"从网上下载"的标记：
  ```bash
  xattr -dr com.apple.quarantine Remote.app
  ```
- **Windows**：SmartScreen 弹出"Windows 已保护你的电脑"时，点"更多信息"→"仍要运行"。装成系统服务时会自动加好防火墙规则；手动运行时防火墙会询问，要允许（至少"专用网络"），否则只能走中继。
- **Linux**：`chmod +x remote-linux-amd64`。

## 快速开始

需要一台**两边都能访问到的机器**跑协调服务器（一台便宜的云服务器即可；如果两台电脑在同一个局域网，随便哪台都行）。

**1. 协调服务器**（开放 TCP 和 UDP 的 7470 端口）

```bash
remote coord
```

它会显示一个**加入码**，样子是 `http://1.2.3.4:7470#密钥`。密钥存在状态目录里，以后不变。加入码等于进入你网络的钥匙，别公开。

**2. 每台电脑：双击程序**

把加入码填进去（每台只需要一次），就会看到网络里的电脑。然后：

- 在**被连的电脑**上，点左边"让这台电脑能被控制"下面的"安装"。
  - Windows 会请你确认管理员权限。之后开机就能连，锁屏、登录界面、管理员确认框都能远程操作。
  - Mac 会请你输入一次管理员密码（登录界面也要能连，点"取消"就只在登录后能连），再在系统设置里打开「屏幕录制」和「辅助功能」，打开后自动生效。
- 在**你手边的电脑**上，点一下要连的那台。用完关掉窗口，程序就退出了；装好的主机在后台继续运行，不受影响。

**3. 第一次连接要配对**，两种办法选一种，以后就不用再输了：

- **PIN**：主机的屏幕上会弹出一个 4 位 PIN，把它输进客户端的对话框。PIN 也显示在主机的 Remote 窗口里。
- **访问密码**：先在主机的 Remote 窗口里设一个，之后第一次连接时输它，主机那边不用有人。

这和 Moonlight 第一次连 Sunshine 要输 PIN 是一回事：证明两台电脑都在你手上。

**用命令行**也一样，`-control` 填加入码，或者分开写 `-control http://地址:7470 -authkey 密钥`；在窗口里加入过的电脑可以省略：

```bash
remote install host -control 'http://1.2.3.4:7470#密钥' -name home-pc
```

```bash
remote client -control 'http://1.2.3.4:7470#密钥'
```

不想装、只临时用一次，就把 `install host` 换成 `host`。发布版已经内置了 ffmpeg 和驱动安装包，`install host` 会顺便准备好（也可以单独运行 `remote setup`）。用 `go build` 自己编的版本没有内置，需要自己装 [ffmpeg](https://ffmpeg.org/download.html) 并放进 PATH；没有 ffmpeg 时只能用 JPEG 兼容模式，Mac 上则完全不能抓屏。

串流中的快捷键（跟 Moonlight 一样的组合）：

| 快捷键 | 作用 |
|---|---|
| `Ctrl+Alt+Shift+Q` | 断开 |
| `Ctrl+Alt+Shift+S` | 显示/隐藏统计（路径、延迟、码率、FEC 修复数…） |
| `Ctrl+Alt+Shift+M` | 切换普通鼠标（办公）和锁定指针的游戏鼠标 |
| `Ctrl+Alt+Shift+X` | 全屏 |

全屏或锁定指针时，Win 键、Alt+Tab、⌘Tab、⌘空格这些会传给主机，不会被你手边的电脑拦下；其他时候它们归你手边的电脑，可以从“操作”菜单里发送。Linux 上总是归手边的电脑。

连接断开（网络切换、主机重启）时画面会停在最后一帧，并在两分钟内自动重连。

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

- **抓屏 + 编码**交给 ffmpeg 子进程：Linux 用 `x11grab`，Windows 用 DXGI 桌面复制（`ddagrab`），用不了时（没有显卡的虚拟机、远程桌面会话）自动改用 GDI，macOS 用 `avfoundation`；编码器 `-encoder auto` 时依次试 NVENC / QSV / AMF / VAAPI / VideoToolbox，都不行就用 libx264（`ultrafast` + `zerolatency`，无 B 帧）。
- **HEVC 和 AV1**：同样码率下画面更清楚。主机的显卡能编码、看的这台电脑的显卡能解码时自动使用（先 AV1，后 HEVC），否则用 H.264，不用自己选。也可以在设置的"编码"里指定一种；主机不支持指定的那种，或者用起来出错，会自动退回 H.264。实际在用哪一种，看"统计"里的"解码器"。Windows 上系统的 HEVC / AV1 解码器来自微软商店（"HEVC 视频扩展"、"AV1 Video Extension"），很多电脑出厂就有；没有时"自动"会用 H.264，手动指定的话由内置的 ffmpeg 解码。Mac 主机只有 HEVC。浏览器里只有 H.264 和 JPEG。
- **零额外延迟的分帧**：让 ffmpeg 输出 FLV 而不是裸 H.264（HEVC 和 AV1 用 AVI，道理一样）。FLV 每帧带长度，编码器吐出一帧就能立刻发出去；裸流要等下一帧开头才知道上一帧结束，会多一帧延迟。
- **前向纠错**：每帧切成 1088 字节的分片，再加 Reed-Solomon 冗余分片（默认 20%，至少 2 片），用 QUIC 不可靠数据报发送。丢几个包也能当场恢复，不用重传。这和 Moonlight/Sunshine 的视频传输方式一样。
- **关键帧**：一帧实在恢复不了时，客户端不解码后面的残缺画面，而是要一个关键帧。ffmpeg 子进程没法被"命令"出关键帧，所以主机会重启编码器（有频率限制）；另外每 `-gop`（默认 4 秒）也有一个定期关键帧。
- **声音**：抓系统正在播放的声音，编码成 Opus（10 ms 一包），从 Ogg 里拆出来单独发。Windows 用 WASAPI 回环，Linux 用 PulseAudio/PipeWire 的监视源，macOS 13 起用 ScreenCaptureKit，更早的版本用回环声卡。
- **键鼠手柄注入**：
  - Linux：`/dev/uinput` 虚拟设备，X11、Wayland、控制台都能用，手柄模拟成 Xbox 360。
  - Windows：`SendInput` 发扫描码（游戏里也认），手柄通过 ViGEmBus 驱动模拟。
  - macOS：Quartz 事件（`CGEventPost`），会自己算双击次数、按住拖动，带上修饰键状态。
  - 连接断开时自动松开所有按着的键，避免卡键。
- **没装 ffmpeg 时**：用纯 Go 抓屏 + JPEG，每帧都是独立图片，带宽大一些但什么都不用装。macOS 上纯 Go 抓屏需要 cgo，发布版没有，所以 Mac 的 JPEG 模式也由 ffmpeg 抓屏、编码成 JPEG。
- **网速跟不上时丢帧**：主机只缓冲两帧，发不出去就丢帧并要关键帧，而不是让画面排队、延迟越积越大。

### 客户端（Moonlight 的思路）

- `internal/client` 负责加入网络、连主机、收数据报、FEC 重组、丢帧时要关键帧。
- `internal/decode` 解码 H.264：Windows 用 Media Foundation，macOS 用 VideoToolbox，直接调用系统接口，通常是硬件解码；用不了时，以及在 Linux 上，交给 ffmpeg 子进程。声音（Opus）用纯 Go 解码。
- `internal/app` 是窗口：用 [Ebitengine](https://ebitengine.org) 通过显卡（DirectX / Metal / OpenGL）画出界面和画面，解码出来的 YUV 直接交给着色器转成颜色。键盘、鼠标（绝对坐标或锁定指针的相对位移）、滚轮、手柄都从窗口直接采集。没有动静时不重画，不占 CPU。

## 串流时能做什么

除了看画面、用键鼠手柄控制，窗口顶部的工具栏（鼠标移到最上面出现）还有这些常见远控软件都有的功能：

| 功能 | 怎么用 | 说明 |
|---|---|---|
| **画质** | 工具栏"画质" | 流畅 / 均衡 / 清晰 / 游戏四档，或者在"全部设置"里自己定分辨率、帧率（最高 144）和码率。网络不好时自动降低码率，稳定后再升回来，也可以关掉。 |
| **鼠标** | 工具栏"普通鼠标" | 普通鼠标、锁定指针的游戏鼠标，或者只看不控。 |
| **隐私屏** | "操作"菜单，或在设置里打开"连接后让它的显示器变黑" | 主机的显示器变黑，坐在它跟前的人看不到你在做什么，它自己的键盘鼠标也不起作用；你看到的画面不变。Windows 10 2004 以上和 Mac 主机支持，限制见[下面](#隐私屏)。 |
| **睡眠、重启、关机** | "操作"菜单 | 会先请你确认。主机上有没保存的内容时，程序可能会弹出询问，在画面里处理。配合[远程开机](#远程开机)使用。 |
| **断开后锁屏** | 设置里的"断开后锁定它的屏幕" | 你断开时，主机马上锁屏；因为网络中断的，等 30 秒，重新连上就不锁。 |
| **截图** | "操作"菜单里的"保存截图" | 把现在的画面存成 PNG，放在本机的"下载"文件夹。 |
| **剪贴板同步** | 自动 | 两边复制的文字、图片（截图也行）、文件和文件夹会同步到对方，直接粘贴就行。文字最大 512 KB，图片最大 64 MB；图片和文件超过 50 MB 时不自动传，在“操作”菜单里点一下再传。一次最多 3000 个文件。浏览器里只同步文字。 |
| **文件传输** | 工具栏"文件"，或直接把文件拖到画面上；不串流时，在主页的电脑上点右键，选"传文件" | 浏览主机上的文件夹（Windows 从"此电脑"的各个盘开始），点文件即下载到本机的"下载"文件夹；"上传到此文件夹"或拖进文件列表，上传到正在看的文件夹；拖到画面上，上传到主机的"下载"文件夹。同名文件不会被覆盖，会自动改名。 |
| **多显示器** | 工具栏的显示器菜单（主机有多块屏时出现） | 随时切换要看的屏幕，鼠标位置自动对应到那块屏；每台主机记住上次的选择。 |
| **快捷键** | 工具栏"操作" | 按主机系统列出不方便直接按的组合键：Windows 的 Win、Alt+Tab、Win+D、Ctrl+Shift+Esc、Alt+F4、Win+Shift+S 等；Mac 的 ⌘空格、⌘Tab、调度中心、强制退出、截图等；Linux 的 Super、Alt+Tab、Ctrl+Alt+T 等。 |
| **锁定主机** | "操作"菜单里的"锁定主机屏幕" | Win+L 这类系统保留的组合键没法远程按，所以由主机直接调用系统锁屏（Windows `LockWorkStation`、Mac ⌃⌘Q、Linux `loginctl`）。 |
| **Ctrl+Alt+Del** | "操作"菜单（Windows 主机装成服务时出现） | 普通程序没法模拟这个组合键，由系统服务发送。 |
| **输入文字** | "操作"菜单里的"输入文字…" | 把一段文字按字符发过去，不受主机的键盘布局和输入法影响，适合输密码、输中文。 |
| **媒体键** | 直接按 | 音量、静音、播放/暂停、上一首/下一首在 Windows、Mac、Linux 主机上都能用（Mac 上走系统的媒体键事件）。 |

主页上，在一台电脑上点右键（或者点它右下角的"⋯"）还可以给它改名（只在本机这样显示）、只看不控地连接、传文件、唤醒、更新，也能看到上次连接的时间。

### 更新

设置里点"检查更新"（或者主页上某台电脑的"⋯" → "更新…"），会列出这台电脑和网络里在线的电脑各是什么版本。可以一台一台更新，也可以点"全部更新"：别的电脑先更新，这台最后。每台电脑自己从 GitHub 下载最新的发布版、核对校验值、确认能运行，再换掉旧程序（包括后台的主机），然后重新启动，几秒后重新上线。

- 点了"检查更新"才会联系 GitHub，平时不会。下载走系统设置里的代理（Windows 和 Mac）；后台的主机以系统身份运行时用不到你的代理设置，更新这台电脑时窗口会把下好的文件直接交给它。
- 要更新别的电脑，得先和它配对过；对方用了 `-no-input` 时不接受。0.3.0 和更早的版本不会自己更新，要最后手动装一次。
- 没有窗口的电脑（比如跑协调服务器的）用 `remote update`；更新完要重新启动 `remote coord`。
- Mac 登录界面的那份程序只有管理员能改，它会在下一次显示登录界面时自己更新。

### 隐私屏

- **Windows**：盖上一层黑色窗口，抓屏时系统会跳过它。它每半秒回到最前面一次，所以开始菜单、通知这类系统界面打开的瞬间可能会露出来。登录界面、锁屏和管理员确认框在另一个桌面上，盖不住。
- **Mac**：把显示器的颜色表设成全黑，抓屏不受影响。
- 断开连接就会恢复。它防的是旁边的人随便看一眼，不能当成安全措施：对方可以按电源键，也可以拔网线。

## 远程开机

主机睡着或关机以后，在主页上显示为离线，可以唤醒。点一下就会发出网络唤醒信号（Wake-on-LAN），上线后会提示。命令行是：

```bash
remote wake home-pc
```

**原理**：主机在线时会把网卡的 MAC 地址告诉协调服务器。它关机后，网卡仍在听一种特殊的广播包（魔术包）。广播包出不了局域网，所以要由**同一个局域网里的另一台设备**发出：客户端、协调服务器，以及网络里所有和它在同一网段、正在线的设备都会帮忙发。

**需要什么**

1. **家里要有一台一直开着的设备加入了网络**（你人在外面时）。协调服务器就跑在家里的话，它自己就行；否则可以用 NAS、树莓派或一台旧电脑，装上客户端让它常驻：

   ```bash
   remote install client -control 'http://1.2.3.4:7470#密钥' -name nas
   ```

   你和主机在同一个局域网时不需要这样的设备。
2. **主机用这个版本上线过一次**，协调服务器才知道它的网卡地址。
3. **主机允许网络唤醒**：

| 主机 | 从睡眠中唤醒 | 关机后开机 | 要做什么 |
|---|---|---|---|
| Windows | ✅ | ✅ 要主板支持 | 安装时自动打开网卡的唤醒功能，只对魔术包有反应，并关闭"快速启动"（它会让关机后的网卡断电；开机因此慢几秒）。关机后也要能开机，还要在主板 BIOS 里打开 Wake on LAN（也叫"PCI-E 唤醒"，如果有 ErP / 深度节能要关掉）。 |
| macOS | ✅ 接电源时 | ❌ Mac 没有这个功能 | 安装时（输过管理员密码）自动打开"唤醒以供网络访问"。想随时能连，就让 Mac 睡眠而不是关机。 |
| Linux | ✅ | ✅ 要主板支持 | 自己打开，比如 `sudo ethtool -s eth0 wol g`，或者用 NetworkManager：`nmcli connection modify <连接名> 802-3-ethernet.wake-on-lan magic`。 |

- 安装时不想改这些设置：去掉窗口里"允许远程开机"的勾，或者 `remote install host -no-wake ...`。`remote uninstall host` 会把改过的设置还原。`-as-user` 方式安装时没有管理员权限，不会改这些设置。
- **用网线最可靠**。无线网卡大多只能从睡眠中唤醒，有些完全不行。
- 被远程唤醒的主机会保持 5 分钟不睡，等你连上来（插着电源时；`-awake off` 时不管）。
- 主机睡着或断电后，要过大约 45 秒才显示为离线。
- 能加入你网络的设备都能发出唤醒信号；开机后能不能看和控制，仍然取决于配对。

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
| `-encoder` | `auto` | `libx264`、`h264_nvenc`、`h264_qsv`、`h264_amf`、`h264_vaapi`、`h264_videotoolbox`。自己指定时，HEVC 和 AV1 也要写上才有，用逗号隔开，比如 `h264_nvenc,hevc_nvenc,av1_nvenc` |
| `-audio` | `auto` | `auto`（抓系统正在播放的声音，见下面各平台说明）、`off`、`test`，或自定义 ffmpeg 输入参数 |
| `-gop` | `4s` | 定期关键帧间隔 |
| `-fec` | `20` | FEC 冗余百分比；网络差就调大 |
| `-admin` | `127.0.0.1:47990` | 本机的管理接口，Remote 窗口用它显示状态、管理配对；没有窗口的机器上，也可以用浏览器打开看 PIN |
| `-no-input` | 关 | 只给看，不接受控制 |
| `-no-clipboard` | 关 | 关闭剪贴板同步（`-no-files` 只关掉其中的文件） |
| `-no-files` | 关 | 关闭文件传输（浏览、下载、上传） |
| `-files-dir` | 用户的"下载"文件夹 | 拖到画面上的文件存到哪里 |
| `-awake` | `stream` | 不让主机睡着：`stream` 串流时、`always` 一直（插电常开的主机可以用）、`off` 不管 |
| `-port` | `41641` | 本地 UDP 端口；路由器能做端口映射的话，映射这个端口直连更稳 |
| `-pointer-region` | `screen` | Windows：绝对鼠标坐标对应主屏幕；如果用 `-capture` 抓了整个虚拟桌面，就设成 `desktop` |

**`remote client`**

| 参数 | 默认 | 说明 |
|---|---|---|
| `-connect` | 无 | 打开后直接连这台主机 |
| `-browser` | `false` | 不用窗口，改在浏览器里用。给没有窗口的 Linux 版本准备的备用办法 |
| `-ui` / `-open` | `127.0.0.1:47989` / `true` | `-browser` 时的本地网页地址；是否自动打开浏览器 |

**`remote start`**：打开窗口，和双击程序一样。

**`remote setup`**：在被控电脑上运行一次，准备主机需要的组件，见下面"内置的第三方程序"。`remote install host` 也会先做这一步。

**`remote update`**：更新到最新的发布版，包括这台电脑上在后台运行的主机。加 `-check` 只看有没有新版本。

**`remote licenses`**：显示内置第三方程序的许可证和源码地址。

**`remote wake <主机名>`**：远程开机，见上面。`-wait` 是最多等它上线多久，默认 `3m`，`0` 表示不等。

**`remote peers -control ... -authkey ...`**：列出网络里的设备、在线状态、候选地址。它只向协调服务器查询，不加入网络，所以不会影响本机正在运行的客户端或主机；本机客户端在运行时，还会显示到每台设备走的是直连还是中继。

调试用：`-force-relay`（不打洞，只走中继）、`-debug-loss 0.05`（随机丢 5% 收到的包，用来看 FEC 的效果）。

## 各平台说明

| | 抓屏 | 编码 | 声音 | 键鼠 | 手柄 | 开机自启 |
|---|---|---|---|---|---|---|
| Windows | ✅ DXGI 桌面复制（ddagrab），旧版 ffmpeg 退回 gdigrab | ✅ NVENC / QSV / AMF / x264 | ✅ WASAPI 回环，什么都不用装 | ✅ SendInput（扫描码） | ✅ 虚拟 Xbox 360（需装 ViGEmBus 驱动） | ✅ 系统服务（开机即可，不用登录） |
| macOS | ✅ AVFoundation | ✅ VideoToolbox / x264 | ✅ macOS 13 起直接采集；更早的需要回环声卡 BlackHole | ✅ Quartz 事件（CGEvent） | ❌ 系统不允许（见下） | ✅ LaunchAgent（登录后，以及登录界面） |
| Linux (X11) | ✅ x11grab | ✅ NVENC / VAAPI / QSV / x264 | ✅ PulseAudio / PipeWire | ✅ uinput | ✅ uinput（模拟 Xbox 360） | ✅ systemd 用户服务 |
| Linux (Wayland) | 需自定义 `-capture`（kmsgrab / pipewire） | ✅ | ✅ | ✅ uinput | ✅ | ✅ |

| | 剪贴板 | 文件传输 | 选择显示器 | 锁定屏幕 | 隐私屏 | 睡眠、重启、关机 |
|---|---|---|---|---|---|---|
| Windows | ✅ 系统剪贴板 API | ✅ | ✅ 按 DXGI 输出编号（第二块显卡上的屏幕用 gdigrab） | ✅ | ✅ Windows 10 2004 起 | ✅ |
| macOS | ✅ 系统剪贴板 API | ✅ | ✅ | ✅ | ✅ | ✅ 重启和关机第一次要在屏幕上允许 |
| Linux (X11) | ✅ 需装 `xclip` 或 `xsel` | ✅ | ✅ | ✅ | ❌ | ✅ systemd |
| Linux (Wayland) | ✅ 需装 `wl-clipboard` | ✅ | 需自定义 `-capture` | ✅ | ❌ | ✅ systemd |

窗口在三个平台上功能一样，Windows 10 / 11 和 macOS 不用另外装东西。Linux 用名字带 `desktop` 的版本，需要 X11（或 XWayland）和 OpenGL 驱动，桌面系统一般都有；选择要上传的文件用 `zenity`，没有的话可以直接拖进窗口。

### Windows 主机

- **抓屏**：ffmpeg 6.0 以上自带 `ddagrab`（DXGI 桌面复制，Sunshine 用的也是这个），能抓全屏游戏，CPU 占用低，会自动选用；旧版 ffmpeg 用 `gdigrab`。默认抓**主显示器**，多块屏可以在串流时切换。
- **声音**：直接用 WASAPI 回环抓"默认播放设备正在播的声音"，不用开"立体声混音"或装虚拟声卡。中途插拔耳机、换了默认设备会自动跟过去；没有播放设备时会一直等着，出现了就开始。
- **手柄**：需要 [ViGEmBus 驱动](https://github.com/nefarius/ViGEmBus)（Sunshine 也要求装它）。发布版内置了它的安装程序，`remote install host` 和 `remote setup` 会静默安装它（要管理员确认）。客户端插上手柄后，主机会出现一个虚拟 Xbox 360 手柄；第一次要等几秒，Windows 在给它装驱动。Windows Server 不带这个手柄的系统驱动，所以用不了手柄。程序直接跟驱动通信，不需要额外的 DLL。
- **运行方式**：`remote install host`（或窗口里的"安装"）把主机装成**系统服务** `RemoteHost`，和 Sunshine 一样。开机就运行，不用登录；登录界面、锁屏、UAC 确认框、管理员窗口都能看到并操作，也能发 Ctrl+Alt+Del。
  - 程序复制到 `C:\Program Files\Remote`，密钥、配对记录和日志在它下面的 `host` 文件夹，只有管理员和系统能读。
  - 文件浏览、上传、下载用的是**当前登录用户**的权限，不是系统权限；没人登录时不能传文件。
  - 安装时会为发送 Ctrl+Alt+Del 打开系统策略 `SoftwareSASGeneration`，并加一条防火墙规则；`remote uninstall host` 会都还原。
  - 安装时还会打开网卡的唤醒功能并关闭"快速启动"，用来[远程开机](#远程开机)；卸载时还原，`-no-wake` 不改。
  - 不想用服务（或没有管理员权限）：`remote install host -as-user ...`，或者在管理员确认里点"否"，会改成登录时运行的计划任务。这样看不到锁屏、登录界面和 UAC 确认框（画面上会说明原因，处理完自动恢复），也操作不了管理员窗口。直接运行 `remote host` 也是这样。
- **高分屏**：程序按物理像素工作，缩放 150% 之类的显示器上鼠标位置也是准的。

### macOS 主机

- **ffmpeg**：抓屏（H.264 和 JPEG 模式都是）由 ffmpeg 的 `avfoundation` 完成。发布版内置；自己编的版本要 `brew install ffmpeg`。
- **权限**：主机需要两项隐私权限，第一次启动时系统会请你打开，打开后主机自己重新启动以生效；还没打开时，窗口里会说明缺哪一项。
  - **屏幕录制**（系统设置 → 隐私与安全性 → 录屏与系统录音）：没有它看不到画面，也没有声音。
  - **辅助功能**（系统设置 → 隐私与安全性 → 辅助功能）：没有它系统会悄悄丢掉键鼠事件。
  - 授权给谁：用 `remote install host` 或在窗口里安装时，程序会装成 `~/Applications/Remote.app`，列表里就叫 **Remote**；在终端里直接运行 `remote host` 时是你的**终端**。
  - **从 0.3.0 或更早的版本更新后要重新授权一次**，以后的更新不用。程序没有苹果的开发者证书，以前系统按内容识别它，每个版本都算另一个程序；现在按名字（`io.github.xyt10.remote`）识别。
  - macOS 15 起，系统会定期（约每月）再问一次是否继续允许屏幕录制，点"允许"即可，远程点也行；第一次连到登录界面时也会问一次。
  - 如果弹出"允许查找本地网络上的设备"，请允许，否则同一局域网里的直连会失败，只能走中继。
- **登录界面**：没人登录时（开机后、注销后、选了"登录窗口…"）也能连，远程输入密码登录。安装时要输一次管理员密码，因为这部分以 root 身份运行（`/Library/LaunchAgents/com.remote.host.login.plist`，程序放在 `/Library/Application Support/Remote`）；加 `-as-user`，或者在管理员确认里点"取消"，就不装这部分。
  - 它和登录后的主机是同一个名字、同一份密钥和配对，两份轮流上线。登录的那一刻连接会断开，几秒后重新连上。用 PIN 配对要在登录后做；登录界面只接受已经配对的设备，或者输入访问密码（登录以后要再输一次）。
  - 登录界面上没有声音、文件传输和剪贴板同步；"输入文字"只支持美式键盘上的字符。
  - Mac 正被**另一个用户**使用时连不上，那个用户自己装了主机才行。
  - **打开了 FileVault 的 Mac 重启后**，要先有人在电脑前输一次密码：这时磁盘还没解锁，系统和网络都没启动，任何远程软件都连不上。这是系统的限制。之后的注销、锁屏不受影响。自己远程重启时，可以在终端里用系统自带的 `sudo fdesetup authrestart`，它会跳过这一步（`fdesetup supportsauthrestart` 能查这台 Mac 支不支持；这一条没有自动测试）。
- **锁屏**：锁定后仍然能看到锁屏画面，并往密码框里输入、回车提交就解锁了（在 macOS 15 的 Intel 机器和 macOS 26 的 Apple 芯片机器上试过，更早的版本没试过）。
- **声音**：macOS 13 起通过 ScreenCaptureKit 直接采集，用的是同一个「屏幕录制」权限，不用装任何东西。更早的版本没有这个接口，需要回环声卡 [BlackHole](https://github.com/ExistentialAudio/BlackHole)：`remote setup` 会安装内置的安装包，然后打开"音频 MIDI 设置"，在里面建一个"多输出设备"（扬声器 + BlackHole）并设为系统输出。
- **手柄**：macOS 不允许普通程序创建虚拟手柄（需要苹果签发的 DriverKit 驱动），所以 Mac 主机不支持手柄。Sunshine 在 Mac 上也不支持。
- 这些功能直接调用系统框架（通过 purego），不需要 cgo，可以从任何平台交叉编译。

### Linux 主机

- **剪贴板**：需要装 `xclip` 或 `xsel`（X11），或 `wl-clipboard`（Wayland），比如 `sudo apt install xclip`。`xsel` 只支持文字。
- **输入文字**（"操作"菜单里）：需要装 `xdotool`；没装时菜单里不显示这一项。
- **多显示器**：默认像以前一样抓整个 X 屏幕（所有显示器拼在一起），也可以在串流时只看其中一块。
- **uinput 权限**：运行主机的用户要能写 `/dev/uinput`。`remote setup` 会加一条 udev 规则（`TAG+="uaccess"`，让当前在本机图形界面登录的用户可用，和 Steam 的做法一样），需要 sudo 密码。也可以手动 `sudo setfacl -m u:$USER:rw /dev/uinput`。

### 开机自启

```bash
remote install host -control http://<协调服务器IP>:7470 -authkey <key> -name home-pc
remote uninstall host
```

参数和 `remote host` 一样。`install` 会先检查参数，然后按系统设置自启：

- **Windows**：系统服务（见上面"Windows 主机"）；`-as-user` 时是登录时运行的计划任务
- **macOS**：LaunchAgent，登录后运行，日志在 `~/Library/Logs/remote-host.log`；另有一份在登录界面运行（见上面"macOS 主机"），日志在 `/Library/Logs/remote-host-login.log`；`-as-user` 时没有后一份
- **Linux**：图形会话里的 systemd 用户服务，登录后运行

`remote install client ...` 也可以用，自启时不弹窗口。

### 其他

- H.264 解码用系统自带的解码器，不行时用内置的 ffmpeg，都不行才退回 JPEG 模式。统计里能看到正在用哪一个。
- 更新版本：见上面"更新"。也可以手动来：用新程序再运行一次 `remote install host`。密钥和配对都会保留。

## 内置的第三方程序

`scripts/build.sh` 编每个平台时，会下载这个平台需要的程序，压缩后嵌进可执行文件（`internal/bundle`）：

| 程序 | 平台 | 用途 | 许可证 | 来源 |
|---|---|---|---|---|
| FFmpeg（GPL 版，含 x264） | 全部 | 抓屏、编码、声音编码 | GPL v3 | Windows / Linux：[BtbN/FFmpeg-Builds](https://github.com/BtbN/FFmpeg-Builds)；macOS：[eugeneware/ffmpeg-static](https://github.com/eugeneware/ffmpeg-static) |
| ViGEmBus 1.22 | Windows | 虚拟 Xbox 360 手柄驱动 | BSD 3-Clause | [nefarius/ViGEmBus](https://github.com/nefarius/ViGEmBus)（校验 SHA-256） |
| BlackHole 2ch | macOS | 回环声卡驱动（只有 macOS 12 及更早需要） | GPL v3 | [existential.audio](https://existential.audio/blackhole/) |

- 界面用的英文字体 [Archivo](https://github.com/Omnibus-Type/Archivo)（SIL OFL 1.1）直接放在仓库里（`internal/ui/files`、`internal/app/files`）；中文用系统自带的字体。
- 编进程序的 Go 库（Ebitengine、quic-go、pion/opus 等）和字体的许可证也在 `remote licenses` 里。
- 程序因此会变大：Windows / Linux 约 60–80 MB，macOS 约 30–40 MB。第一次用到时解压到用户缓存目录（按 SHA-256 校验），以后直接用。
- 上表里的都是独立的程序（ffmpeg 作为子进程调用，驱动只运行安装程序），你自己的代码不受 GPL 影响。但**分发发布版时**要附上它们的许可证（`dist/THIRD_PARTY_NOTICES-*.txt`，也可以用 `remote licenses` 查看），并按 GPL 让拿到程序的人能获得对应的 FFmpeg / BlackHole 源码。
- 下载缓存在 `.cache/deps`，删掉它就会取最新的 ffmpeg。`BUNDLE=0 ./scripts/build.sh` 编不带内置程序的小版本；各个下载地址都可以用环境变量换掉（见 `scripts/deps.sh`）。
- 驱动需要管理员同意才能装，所以不会在后台偷偷安装，而是在 `remote setup`（或 `remote install host`）时由坐在电脑前的人确认。

## 安全

- 设备之间的内容（画面、声音、键鼠）是端到端加密的，协调服务器和中继看不到。
- 但网络图（谁的公钥是什么）是协调服务器下发的。**如果协调服务器用明文 HTTP 放在公网上，中间人可以偷看 auth key、伪造网络图。** 公网部署请用 `-tls-cert/-tls-key`（比如 Let's Encrypt 证书），客户端用 `https://` 地址。
- 加入网络只是"能连"，**能不能看和控制，取决于主机上的配对**。PIN 每个只能试 3 次、2 分钟过期；同一设备 30 秒内重复申请拿到的是同一个 PIN，每小时最多 5 个；访问密码也算在内，至少 6 个字，主机只保存它算出来的密钥（PBKDF2），不保存密码本身；所有设备加起来一小时输错 10 次就暂停配对一小时，累计输错 30 次就锁定配对，直到重启主机。
- 已配对设备可以在主机的 Remote 窗口里取消；取消后它正在进行的串流会立刻断开。
- **配对过的设备能浏览、下载主机用户能读的所有文件，也能往主机上传文件**（和它能用键鼠做的事一样多）。不需要的话用 `-no-files` 关掉；上传只会新建文件，不会覆盖已有的。主机日志会记下每一次上传和下载。
- **更新**：已配对的设备（和这台电脑上的程序）只能请主机"更新到最新的发布版"，不能指定版本，也不能塞别的程序进来。主机自己从本仓库的 GitHub Releases 取，走 HTTPS，并核对同一处发布的校验值。发布没有另外签名，所以能在这个仓库发布版本的人，就能决定你的电脑更新成什么。
- **Mac 的权限按程序名识别**：没有开发者证书，要让更新后不丢权限只能这样。代价是同一个用户下别的程序可以冒用这个名字拿到"屏幕录制"和"辅助功能"；不过这样的程序本来就能读到配对 PIN，从而看到屏幕。
- 用 `-browser` 时，本机客户端的文件接口是普通 HTTP，为了不让别的网站借你的浏览器调用，每个请求都要带一个只有本地网页能读到的随机令牌，并且拒绝跨站请求。
- 设备注册时，名字、地址、系统和"是否主机"都在签名范围内，别人截到一次注册请求也改不了这些信息。
- 主机的管理接口（以及 `-browser` 的网页）只监听本机回环地址。

## 开发

```bash
go test ./...                 # 单元测试 + 端到端测试（装了 ffmpeg 会测 H.264 + 声音）
go run ./cmd/remote coord ... # 本地跑
./scripts/build.sh            # 交叉编译到 dist/，带内置的 ffmpeg 和驱动（BUNDLE=0 不带）
```

端到端测试（`internal/e2e`）在一个进程里起协调服务器、主机、客户端，通过客户端的网页接口完整走一遍：先输错 PIN、再输对、开始串流、收视频帧和声音包、发键鼠事件并在主机侧核对。分别覆盖了 JPEG、H.264 直连、H.264 纯中继、H.264 + 10% 丢包。另有测试检查：取消配对会立刻断开正在进行的串流并通知网页，别的设备连上又断开不会松开正在操作的那台按住的键；剪贴板双向同步；文件上传（含路径穿越、重名）、列目录、下载，以及没令牌、跨站、未配对时被拒绝；串流中途切换显示器后画面马上恢复。

CI（`.github/workflows/ci.yml`）还会在 Windows Server 2025、Windows 11（ARM）、Apple 芯片和 Intel 的 Mac 的真实桌面上跑：`TestDesktop*` 抓真实屏幕、移动鼠标、按键、往记事本 / 文本编辑里打字、录系统声音，打开隐私屏后检查抓到的画面和远程输入都正常；`TestWindow` 打开程序自己的窗口，从填加入码开始点一遍：设置、配对、看画面、用真实的键盘鼠标操作、菜单、传文件、改名、设密码；`scripts/ci-installed-host.sh` 像用户那样安装主机，再从另一个节点连进去看画面、听声音、传文件、锁屏。Windows 上还会读回虚拟手柄的按键（只在 Windows 11 上）、点出管理员确认框并输入密码批准、输入密码解锁，以及断开当前用户后从登录界面登录。Mac 上也会切到登录界面、远程输入用户名和密码登录，再锁屏、用密码解锁。安装和卸载时还会检查远程开机的系统设置有没有改对、还原。这些机器没有显卡，所以硬件编码没有自动测试；它们是虚拟机，也没法真的睡眠、关机再用网络唤醒，这几个操作只测到把命令交给系统之前。这些测试会动键盘鼠标，平时不运行，要设 `REMOTE_DESKTOP_TEST=1`。Linux 上在虚拟屏幕里跑窗口测试：`xvfb-run -a -s "-screen 0 1280x800x24" env REMOTE_TEST_WINDOW=图片文件夹 go test -tags desktop ./internal/app`。

代码结构：

```
cmd/remote          命令行入口
internal/key        设备身份密钥
internal/disco      打洞用的签名小消息（ping / pong / call-me-maybe / 地址发现）
internal/coord      协调服务器：登记、网络图、地址发现、中继
internal/mesh       节点：magicsock（选路）、中继客户端、钉死公钥的 TLS、QUIC
internal/stream     串流协议：控制消息、视频分片 + Reed-Solomon FEC、输入事件
internal/app        程序的窗口：主页、设置、配对、串流、文件（Ebitengine）
internal/decode     解码：Media Foundation / VideoToolbox / ffmpeg、JPEG、Opus
internal/ui         主机管理页和 -browser 网页共用的样式、图标和字体
internal/host       主机：ffmpeg 抓屏编码、FLV/Ogg 拆包、JPEG 兜底、配对、键鼠注入、隐私屏、电源、管理接口
internal/wol        远程开机：魔术包、网卡地址
internal/client     客户端：会话、文件传输；-browser 用的网页（web/）
internal/bundle     发布版内置的 ffmpeg / 驱动安装包，用到时解压并校验
internal/e2e        端到端测试
```

### 发布新版本

Actions → Release → Run workflow，在 `main` 上填版本号（如 `0.2.0`）。它会编好每个平台的程序，发布到 Releases 和 Packages。同一个版本号不能发两次。

## 还没做的

- HDR、4:4:4 色彩。
- 手柄震动回传。
- 路由器端口映射（UPnP / NAT-PMP）和多中继选择；两边都是对称型 NAT 时只能走中继。
- 手机和平板上的 App。
