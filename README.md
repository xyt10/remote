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

## 快速开始

需要一台**两边都能访问到的机器**跑协调服务器（一台便宜的云服务器即可；如果两台电脑在同一个局域网，随便哪台都行）。

**1. 协调服务器**（开放 TCP 和 UDP 的 7470 端口）

```bash
remote coord -listen :7470
```

第一次启动会生成并打印 auth key，保存在状态目录里，之后不变。

**2. 被连的电脑**

需要装 [ffmpeg](https://ffmpeg.org/download.html)（放进 PATH）。没有 ffmpeg 也能跑，只是只能用 JPEG 兼容模式。

```bash
remote host -control http://<协调服务器IP>:7470 -authkey <key> -name home-pc
```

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

- **抓屏 + 编码**交给 ffmpeg 子进程：Linux 用 `x11grab`，Windows 用 `gdigrab`，macOS 用 `avfoundation`；编码器 `-encoder auto` 时依次试 NVENC / QSV / AMF / VAAPI / VideoToolbox，都不行就用 libx264（`ultrafast` + `zerolatency`，无 B 帧）。
- **零额外延迟的分帧**：让 ffmpeg 输出 FLV 而不是裸 H.264。FLV 每帧带长度，编码器吐出一帧就能立刻发出去；裸流要等下一帧开头才知道上一帧结束，会多一帧延迟。
- **前向纠错**：每帧切成 1100 字节的分片，再加 Reed-Solomon 冗余分片（默认 20%，至少 2 片），用 QUIC 不可靠数据报发送。丢几个包也能当场恢复，不用重传。这和 Moonlight/Sunshine 的视频传输方式一样。
- **关键帧**：一帧实在恢复不了时，客户端不解码后面的残缺画面，而是要一个关键帧。ffmpeg 子进程没法被"命令"出关键帧，所以主机会重启编码器（有频率限制）；另外每 `-gop`（默认 4 秒）也有一个定期关键帧。
- **声音**：ffmpeg 抓系统声音编码成 Opus（10 ms 一包），从 Ogg 里拆出来单独发。Linux 默认抓 PulseAudio/PipeWire 的默认输出监视器。
- **键鼠手柄注入**：Linux 用 `/dev/uinput` 虚拟设备（X11、Wayland、控制台都能用，手柄模拟成 Xbox 360）；Windows 用 `SendInput` 发扫描码（游戏里也认）。连接断开时自动松开所有按着的键，避免卡键。
- **没装 ffmpeg 时**：用纯 Go 抓屏 + JPEG，每帧都是独立图片，带宽大一些但什么都不用装。

### 客户端（Moonlight 的思路）

- Go 部分负责加入网络、连主机、收数据报、FEC 重组、丢帧时要关键帧，然后通过本机 WebSocket 把完整的帧交给浏览器。
- 浏览器用 **WebCodecs** 解码 H.264 / Opus（通常是硬件解码），画到 canvas 上；采集键盘（`KeyboardEvent.code` → 统一键码）、鼠标（绝对坐标或锁定指针的相对位移）、滚轮、触屏、手柄（Gamepad API，标准映射）。
- 本地网页只接受 `127.0.0.1`/`localhost` 的访问，WebSocket 校验 Origin，别的网站没法借你的浏览器连到主机上。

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
| `-capture` | `auto` | `auto` 本机屏幕；`test` 测试图案；或自定义 ffmpeg 输入参数，比如 `-capture "-f x11grab -framerate {fps} -i :1"`、Windows 上用 `-capture "-f lavfi -i ddagrab=framerate={fps},hwdownload,format=bgra"` |
| `-encoder` | `auto` | `libx264`、`h264_nvenc`、`h264_qsv`、`h264_amf`、`h264_vaapi`、`h264_videotoolbox` |
| `-audio` | `auto` | `auto`（Linux 抓默认输出）、`off`、`test`，或 ffmpeg 输入参数。Windows 例：`-audio "-f dshow -i audio=\"立体声混音 (Realtek(R) Audio)\""` |
| `-gop` | `4s` | 定期关键帧间隔 |
| `-fec` | `20` | FEC 冗余百分比；网络差就调大 |
| `-admin` | `127.0.0.1:47990` | 本地管理页（配对 PIN、已配对设备、取消配对） |
| `-no-input` | 关 | 只给看，不接受控制 |
| `-port` | `41641` | 本地 UDP 端口；路由器能做端口映射的话，映射这个端口直连更稳 |

**`remote client`**

| 参数 | 默认 | 说明 |
|---|---|---|
| `-ui` | `127.0.0.1:47989` | 本地网页地址 |
| `-connect` | 无 | 打开后直接连这台主机 |
| `-open` | `true` | 自动打开浏览器 |

**`remote peers`**：列出网络里的设备、在线状态、候选地址。

调试用：`-force-relay`（不打洞，只走中继）、`-debug-loss 0.05`（随机丢 5% 收到的包，用来看 FEC 的效果）。

## 各平台说明

| | 抓屏 | 编码 | 声音 | 键鼠 | 手柄 |
|---|---|---|---|---|---|
| Linux (X11) | ✅ x11grab | ✅ | ✅ PulseAudio/PipeWire | ✅ uinput | ✅ uinput |
| Linux (Wayland) | 需自定义 `-capture`（kmsgrab / pipewire） | ✅ | ✅ | ✅ uinput | ✅ |
| Windows | ✅ gdigrab（或 ddagrab） | ✅ | 需指定 `-audio` 设备 | ✅ SendInput | ❌（需要 ViGEmBus 驱动，未实现） |
| macOS | ✅ avfoundation（需屏幕录制权限） | ✅ | 需虚拟声卡（如 BlackHole） | ❌ 只能看 | ❌ |

- **Linux 的 uinput 权限**：运行主机的用户要能写 `/dev/uinput`，例如 `sudo setfacl -m u:$USER:rw /dev/uinput`，或者加一条 udev 规则 `KERNEL=="uinput", GROUP="input", MODE="0660"` 并把自己加进 `input` 组。
- **浏览器**：最新版 Chrome / Edge / Safari 都支持 WebCodecs H.264；不支持时客户端会自动退回 JPEG 模式。
- **Windows 防火墙**第一次运行会弹窗，允许即可（否则只能走中继）。

## 安全

- 设备之间的内容（画面、声音、键鼠）是端到端加密的，协调服务器和中继看不到。
- 但网络图（谁的公钥是什么）是协调服务器下发的。**如果协调服务器用明文 HTTP 放在公网上，中间人可以偷看 auth key、伪造网络图。** 公网部署请用 `-tls-cert/-tls-key`（比如 Let's Encrypt 证书），客户端用 `https://` 地址。
- 加入网络只是"能连"，**能不能看和控制，取决于主机上的配对**。PIN 每个只能试 3 次、2 分钟过期。已配对设备可以在主机管理页取消。
- 主机的管理页和客户端网页只监听本机回环地址。

## 开发

```bash
go test ./...                 # 单元测试 + 端到端测试（装了 ffmpeg 会测 H.264 + 声音）
go run ./cmd/remote coord ... # 本地跑
./scripts/build.sh            # 交叉编译到 dist/
```

端到端测试（`internal/e2e`）在一个进程里起协调服务器、主机、客户端，通过客户端的网页接口完整走一遍：先输错 PIN、再输对、开始串流、收视频帧和声音包、发键鼠事件并在主机侧核对。分别覆盖了 JPEG、H.264 直连、H.264 纯中继、H.264 + 10% 丢包。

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
internal/e2e        端到端测试
```

## 还没做的

- macOS 的键鼠注入（需要 cgo 调 CGEvent）、Windows 的手柄（需要 ViGEmBus）。
- HEVC / AV1、HDR、多显示器选择、剪贴板同步、文件传输。
- 路由器端口映射（UPnP / NAT-PMP）和多中继选择；对称型 NAT 两边都有时只能走中继。
- 主机作为系统服务运行时，Windows 的 UAC 安全桌面上无法注入输入（Sunshine 需要以 SYSTEM 服务运行才行）。
