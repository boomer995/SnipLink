# SnipLink

SnipLink 在 [SnipLite 2.0](https://github.com/MrTangLuyao/sniplite/tree/6f20f64e8d06820bb2db0777b24eafe1b4ea7dae) 的截图、标注、贴图、离线识字、长截图和录屏功能上，增加了局域网双向共享和可选的本机剪贴板历史。配对后，在 Mac 上复制的文字、图片或文件可以直接在 Windows 上粘贴，反过来也一样。单独使用历史记录无需配对。

## 下载最新版

| 平台 | 安装包 | 系统要求 |
| --- | --- | --- |
| Windows | **[下载 Windows x64 版](https://github.com/boomer995/SnipLink/releases/latest/download/SnipLink-Windows-x64.zip)** | Windows 10 2004 或更高版本 |
| Mac | **[下载 macOS Apple 芯片版](https://github.com/boomer995/SnipLink/releases/latest/download/SnipLink-macOS-arm64.zip)** | macOS 14 或更高版本，M 系列芯片 |

下载后请完整解压。同一台电脑上升级时，先从菜单退出旧版。Windows 请同时替换两个 `.exe`，保留已有的 `sniplite.ini`。Mac 请替换整个 `SnipLink.app`。

[快速开始](快速开始.md) · [历次发布](https://github.com/boomer995/SnipLink/releases) · [最新版 SHA-256 校验值](https://github.com/boomer995/SnipLink/releases/latest/download/SHA256SUMS.txt) · [上游中文功能说明](docs/README.zh-CN.md) · [上游原始 README](UPSTREAM.md) · [MIT 许可证](LICENSE)

## 安装与升级

Mac 应用使用临时签名，未经 Apple 公证。Windows 程序未做发布者签名。完整便携版包含离线 OCR 模型，未启用上游安装版的自动更新。

首次使用时，将 Mac 应用放入「应用程序」后打开，或在 Windows 解压目录中启动 `SnipLink.exe`。在 Mac 菜单栏或 Windows 系统托盘中选择「共享剪贴板…」即可开始配对。

| 默认操作 | Mac | Windows |
| --- | --- | --- |
| 框选截图 | Option+W | Alt+W |
| 回看更早 / 更新的屏幕 | 逗号 / 句号 | 逗号 / 句号 |
| 选区内画箭头 | ⌘4 | Ctrl+4 |
| 选区内画直线 | ⌘3 | Ctrl+3 |
| 框选识字 | Option+C | Alt+C |
| 剪贴板历史 | Option+Shift+V | Alt+Shift+V |
| 贴图 | F3 | F3 |

「首选项 → 快捷键」可修改或禁用上述绑定。2.0.2 将旧版默认识字键 Shift+C 改为 Option+C 或 Alt+C，避免拦截大写 C。首次从 2.0 升级会同时迁移默认的 F1 和 F4。已迁移后改回的 F1、F4 及其他自定义或禁用设置会保留。若新组合在 SnipLink 内已被占用，截图和识字分别尝试 F1 和 F4。备用键也被占用时该项留空。历史快捷键发生冲突时直接留空，仍可用菜单打开。请留意与原版 SnipLite 或其他应用的全局快捷键冲突。

## 在截图界面回看历史屏幕

1. 更新后先完成一次截图，再按 **Option+W**（Mac）或 **Alt+W**（Windows）。
2. 按 **逗号（,）** 回到上一次截图时的完整屏幕。继续按可查看更早的画面。按 **句号（.）** 向前翻，直到回到本次截图。放大镜下方显示历史位置。
3. 预览会显示当时的选区和标注。按 **Enter**、**⌘C**（Mac）或 **Ctrl+C**（Windows）直接复制原选区。也可以在画面上任意位置拖动，重新框选原始屏幕，新选区不带旧标注。

完整屏幕包含选区外的内容和标注遮盖前的原图，仅保留在本次运行的内存中，最多 8 张，合计不超过 192 MiB。只显示与当前显示器和分辨率匹配的记录。取消的截图不会加入历史。退出软件后清空，升级前的截图无法补回完整屏幕。

在「首选项 → 贴图 → 截图历史」可关闭内存记录或清空历史。即使打开退出时保存，完整屏幕也不会写入历史文件。回看不会自动共享画面，主动复制的选区仍按现有剪贴板共享和历史设置处理。

## Windows 退出截图

默认按 **Esc** 直接退出截图。旧版的「仅 Esc 确认」会在升级时重置一次。要恢复询问，请在「首选项 → 截图 → 退出截图时确认」中重新选择。开启确认后，勾选「下次按 Esc 直接退出」并点「退出」才会关闭询问，点「取消」不会改设置。

## 截图标注

框选区域并松开鼠标后，点击标注工具栏从左数第三个 **箭头 ↗**，从箭尾拖到要指向的位置，按 Enter 复制截图。第二个按钮是直线，两者可以直接切换。选中箭头后，使用下方的样式和颜色控件调整线型、粗细和颜色。

![框选后标注工具栏，左起第三个蓝色按钮是箭头](docs/arrow-toolbar.png)

## 两台电脑间复制文件

1. 两边都升级到 **2.1.0 或更高版本**。打开「共享剪贴板」，等两端显示「已连接」。保留原配对即可。旧版仍可同步文字和图片。
2. 在 Mac 访达选中一个或多个文件，按 **⌘C**。共享页显示「文件已送达」后，在 Windows 资源管理器打开目标文件夹，按 **Ctrl+V**。反向传输时，在 Windows 按 **Ctrl+C**，到 Mac 访达按 **⌘V**。
3. **自动互传文件默认开启**，包括升级前已配对的设备。复制后就会向对方发送文件内容，无需等到粘贴。任一端关闭「自动互传文件」即可停止两个方向的文件传输。切换时两端会短暂重连，随后仍可共享文字和图片。暂停共享会同时停止文件、图片和文字传输。
4. 每次最多 **256 个普通本地文件，合计 512 MiB**。不支持文件夹、符号链接、网络共享路径或 Windows 剪切。文件夹请先压缩，云盘文件请先下载到本机。遇到不兼容的名称，请重命名后重新复制。一个批次中有不支持的项目时整批跳过。传输过程中重新复制可能中止上一批，请等接收完成后再复制其他内容。

接收端临时存放文件副本，文件内容和路径均不写入剪贴板历史。请尽快粘贴到目标文件夹。共享页可以查看传输进度和结果，收到文件不会自动打开。只与信任的设备配对，复制敏感文件前请关闭文件互传。

## 共享与历史

- **共享剪贴板…**　两台电脑在同一可信局域网打开共享页。一端点「连接」，输入对方的 8 位配对码并点「确认连接」。另一端核对名称、地址后点「允许配对」。每台电脑只能绑定一台对端。连接期间，新复制的文字、图片或开启互传后的文件会替换对方当前的剪贴板。重连不会补发离线或暂停期间的内容。
- **剪贴板历史…**　默认关闭，每台电脑独立选择「开启历史记录」。仅保存开启后检测到的、符合格式和大小限制的本机新复制内容，以及连接期间成功写入本机剪贴板的新接收内容。不会补录开启前的剪贴板，也不会同步整个历史列表。可以搜索文字、筛选图片、预览、收藏和置顶。
- **取用一条记录**　列表中的「本机复制」和预览中的「仅复制到本机」只写本机剪贴板，即使已连接也不会自动转发。若要共享旧记录，在已连接时选择「发送到另一台电脑」。这会同时复制到本机并发送这一条，发送提示无法确认对方是否收到。
- **容量与清理**　「历史设置 → 最多保留」提供 20、50、100、200 或 500 条，默认 100 条，内容总量上限 64 MiB。内容字节完全相同的重复项更新为最新记录，保留收藏与置顶。超限时优先移除既未收藏也未置顶的最旧记录。如果收藏和置顶项占满容量，可能无法录入新内容。调低上限也可能移除较早的收藏和置顶项。「清空全部记录 → 确认删除」会删除本机全部历史，无法撤销。系统剪贴板、另一端的历史和本机记录开关不受影响。

两种功能均支持 UTF-8 纯文字（最多 1 MiB）和图片（PNG 最多 24 MiB、3200 万像素、单边最多 65535 像素）。文件仅在共享时传输，不保存富文本排版。快速连续复制时，轮询可能漏掉中间项。

**复制密码、验证码或密钥前，请暂停共享并关闭「记录新内容」。** 两个开关独立。「暂停共享」期间仍可记录本机内容，关闭「记录新内容」会保留已有历史且不影响共享。关闭网页不会停用任一功能。敏感标记只能过滤部分内容，对方也可能保存你发出的内容。

![剪贴板历史面板，示例使用两块测试剪贴板](docs/history-example.png)

![设备发现页的早期示例，所示两台设备均为模拟数据](docs/discovery-example.png)

设备发现列表会显示同一网段中已打开共享页、尚未配对的 SnipLink 电脑，最多显示 64 台。发现期间其他设备也可能看到你的电脑名称和系统类型。列表只提供候选地址，请在允许配对前核对对方身份。找不到对方时可用「手动输入 IP 地址」。请勿将端口映射到公网。

## 实现与本机存储

| 模块 | 作用 |
| --- | --- |
| `src/` 和 `include/` | Zig 截图引擎、原生菜单和快捷键。Mac 使用独立默认配置目录和命令行套接字，Windows 使用独立的进程互斥量和窗口标识。 |
| `src/core/ini.zig` | 在 `[sniplite]` 下按 `sniplink_hotkeys=2` 迁移快捷键。历史快捷键配置项为 `clipboard_history_hotkey`。 |
| `link/main.go`、`link/web/` | 助手跟随主程序退出。管理页仅监听 `127.0.0.1` 的随机端口，校验 Host 和请求中提供的 Origin。API 另校验随机会话令牌。 |
| `link/discovery.go` | 约每 2 秒向直连的私有 IPv4 网段发送 UDP 47322 发现包，按设备去重。关闭未配对的共享页后约 25 秒停止发现。 |
| `link/controller.go`、`link/transport.go` | 通过 TCP 47321 建立 TLS 1.3 连接。首次配对使用一次性码和对端确认，重连时双方核验已保存的公钥指纹。 |
| `link/clipboard.go` | 连接时仅记录剪贴板版本，约每 120 毫秒检查变化。会话内使用逻辑时钟处理同时复制，避免将收到的内容发回去。 |
| `link/clipboard_darwin.go`、`link/pasteboard_darwin.m` | 通过 NSPasteboard 读写文件 URL、文字和图片，支持将 TIFF、JPEG、HEIC 转为 PNG。 |
| `link/clipboard_windows.go` | 支持 Unicode 文件列表 CF_HDROP、文字、PNG、DIB 和常见 DIBV5。接收图片时同时提供 PNG 和 DIB。 |
| `link/fileclip.go`、`link/filewire.go`、`link/filetransfer.go` | 双方协商支持后，按 256 KiB 分块传输。传输文件名和内容，不发送源目录。整批就绪后才发布本机文件列表，写入成功才确认送达。 |
| `link/history.go`、`link/history_http.go` | 管理本机历史、容量、搜索、预览和单条复制或发送。 |
| `link/historykey_darwin.go`、`link/historykey_windows.go` | 用本机登录钥匙串或 Windows DPAPI 保护历史密钥。 |
| `scripts/build-sniplink.sh` | 生成含截图主程序、助手、OCR 资源、使用说明和许可文件的两份 ZIP 包。 |

助手的配置目录是 macOS 的 `~/Library/Application Support/SnipLink` 或 Windows 的 `%APPDATA%\SnipLink`。

- 接收的副本以普通文件临时存放在 Mac 的 `~/Library/Caches/SnipLink/ReceivedFiles` 或 Windows 的 `%LOCALAPPDATA%\SnipLink\ReceivedFiles`。缓存最多保留最近 32 批、合计 1 GiB。接收后、启动时和运行中每小时清理过期 24 小时的副本。中断的临时批次会被丢弃，异常退出留下的半成品在下次启动时清理。粘贴到其他文件夹的副本不受影响。
- `history/` 下的索引 `index.bin` 和每条记录的内容文件分别使用 AES-256-GCM 加密。开启标记和单独保存的容量选项不含剪贴板内容。历史加密不保护当前系统剪贴板，也不阻止已获授权的本机页面显示内容。
- Mac 密钥保存在登录钥匙串的 `local.sniplink.desktop.history` 项中。升级或重新构建可能改变临时签名，使新版助手不再符合旧密钥的访问控制列表（ACL）。若显示「原有历史等待授权」，请确认登录钥匙串已解锁，在「剪贴板历史」中点「开启历史记录」，按系统提示授权新版助手读取原密钥。后台启动不会弹出钥匙串授权窗口。请保留原密钥与历史目录，避免向所有应用开放权限。
- Windows 将历史密钥经当前用户的 DPAPI 保护后写入 `history\history.key`。请保留原账户和密钥文件。
- 配对文件 `pairing.dat` 含本机身份和对端信息。Mac 通过用户私有文件权限限制访问，Windows 由当前用户的 DPAPI 保护。请勿将配对文件复制到另一台设备，也不要公开管理页地址或 `local-session.json`。此实现未经独立安全审计。

## 从源码构建

在 Apple 芯片 Mac 上准备 Xcode 命令行工具、Zig 0.17.1、Go 1.25 或以上及 Python 3。首次构建需要联网获取按哈希校验的 OCR 资源。在仓库根目录执行以下命令，两个参数均使用绝对路径。不同版本使用独立的构建目录。

```bash
mkdir -p "$PWD/build/2.1.1" "$PWD/build/packages"
./scripts/build-sniplink.sh "$PWD/build/2.1.1" "$PWD/build/packages"
```

本地签名应用在 `build/2.1.1/mac/SnipLink.app`。两份分发包为 `build/packages/SnipLink-macOS-arm64.zip` 和 `build/packages/SnipLink-Windows-x64.zip`。单独执行上游的 `zig build` 只生成截图主程序，运行共享与历史功能需要同一可执行目录中的助手。

## 验证

```bash
zig build test -Dedition=portable_full --summary all
mkdir -p build
cd link
go test -race -v ./...
go vet ./...
GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go vet ./...
GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go test -c -o ../build/sniplink-windows.test.exe .
```

测试覆盖工具栏与标注、命名剪贴板上的加密双向文件传输、文件名与大小校验、中断清理、传输时复制新内容、同名文件、开关持久化以及与旧协议的协商。历史测试采用模拟密钥，Windows 的测试程序在 Mac 上交叉编译。两台电脑上的操作步骤见[快速开始](快速开始.md)。

上游源码基线为 `6f20f64e8d06820bb2db0777b24eafe1b4ea7dae`。原作者署名和授权见 [LICENSE](LICENSE)。二进制包含 Go 运行时及上游 OCR 依赖的许可文件。
