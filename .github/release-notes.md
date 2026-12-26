## 下载哪个

| 你的电脑 | 文件 |
|---|---|
| Windows 10 / 11（一般都是这个） | `remote-windows-amd64.exe` |
| Windows，ARM 处理器 | `remote-windows-arm64.exe` |
| Mac，Apple 芯片（M1 及以后） | `Remote-mac-apple-silicon.zip` |
| Mac，Intel 芯片 | `Remote-mac-intel.zip` |
| Linux 桌面（带窗口） | `remote-linux-amd64-desktop`，ARM 用 `remote-linux-arm64-desktop` |
| Linux 服务器（没有窗口，用来跑协调服务器或被控端） | `remote-linux-amd64`，ARM 用 `remote-linux-arm64` |

下载后双击打开，按页面上的提示做。ffmpeg 和需要的驱动都已经在里面。每台电脑都要装同一个版本，协调服务器也是。已经装了 0.4.0 以上的，在设置里点“检查更新”就行，不用在这里下载。

## 第一次打开会被系统拦住

程序没有代码签名。

- **Windows**：点“更多信息”，再点“仍要运行”。
- **Mac**：打开 系统设置 → 隐私与安全性，拉到下面点“仍要打开”。
- **Linux**：先运行 `chmod +x remote-linux-amd64`。

完整说明见 [README](https://github.com/xyt10/remote/blob/v@VERSION@/README.md)。`SHA256SUMS.txt` 用来核对文件是否完整，`THIRD_PARTY_NOTICES.zip` 是内置程序的来源和源码地址，许可证全文用 `remote licenses` 查看。
