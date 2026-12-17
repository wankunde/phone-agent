# Phone Agent

[![CI](https://github.com/wankunde/phone-agent/actions/workflows/ci.yml/badge.svg)](https://github.com/wankunde/phone-agent/actions/workflows/ci.yml)
[![Release](https://github.com/wankunde/phone-agent/actions/workflows/release.yml/badge.svg)](https://github.com/wankunde/phone-agent/actions/workflows/release.yml)

在电脑上运行一个长期存在的 Go Runtime，用手机 PWA 远程查看和操作 Codex、Claude Code，以及等待输入的原始终端程序。

这个项目不是终端画面转发器。Codex 和 Claude 使用各自的结构化协议；终端程序使用独立的 PTY 会话。Runtime 持有会话、审批、控制权和事件顺序，手机断线不会终止正在执行的任务。

## 当前能力

- Codex：通过 `codex app-server` 的 JSON-RPC 建立线程、发送回合、取消、接收消息增量和服务端审批请求。
- Claude Code：通过 `--input-format stream-json --output-format stream-json` 通讯，并用 `--permission-prompts host` 接收结构化工具权限请求。
- 通用终端：通过 PTY 运行 `$SHELL`，支持实时输出、输入和窗口调整。结构化会话与 PTY 会话不能互相切换。
- 手机控制：一次配对产生一个 10 分钟有效的一次性二维码链接。每个浏览器拥有独立、可撤销的 HttpOnly 会话。
- 并发规则：一个会话同时只有一个控制设备；电脑本地管理命令可以立即收回控制权。手机控制权在 25 秒续期，断线后一分钟左右失效，但已经开始的任务继续运行。
- 可靠恢复：事件按会话递增编号并写入 SQLite。手机重连时取得快照并补齐事件；命令 ID 只派发一次，已经发出但未确认的 PTY 输入不会自动重发。
- 显式续聊：保存了 Provider 会话 ID 的中断会话可以由用户点击恢复；Codex 使用 `thread/resume`，Claude 使用 `--resume`。Runtime 重启本身不会自动重放任何回合。
- 审批与差异：待审批请求必须先落盘，再交给 Provider；同一请求只能决定一次。Git 工作区的差异由 Runtime 直接运行 `git diff` 得到。
- PWA：会话列表、流式聊天、精确审批卡片、Git 差异、控制权状态和 xterm.js 终端。已构建资源内嵌在 Go 二进制中。

## 一键启动 Runtime

macOS 和 Linux 可以直接下载最新 GitHub Release 中匹配当前系统架构的 Runtime，校验 SHA-256，安装到 `~/.local/bin/phone-agent`，然后以可信局域网测试模式启动：

```sh
curl -fsSL \
  https://raw.githubusercontent.com/wankunde/phone-agent/main/scripts/run-runtime.sh \
  | bash
```

脚本默认把状态保存在 `~/.local/share/phone-agent`，运行：

```sh
phone-agent serve --dev-lan --data-dir "$HOME/.local/share/phone-agent"
```

这里的 `--dev-lan` 使用明文 HTTP，只适用于本人控制的局域网和临时测试，不能在不可信 Wi-Fi 或公网上使用。Runtime 保持前台运行。打开另一个终端，用已经安装的同一个二进制生成一次性配对二维码：

```sh
~/.local/bin/phone-agent pair \
  --socket "$HOME/.local/share/phone-agent/control.sock" \
  --name "iPhone"
```

需要固定版本时可以覆盖安装器版本；支持的版本号与 GitHub Release 标签一致：

```sh
curl -fsSL \
  https://raw.githubusercontent.com/wankunde/phone-agent/main/scripts/run-runtime.sh \
  | PHONE_AGENT_VERSION=v0.1.0 bash
```

安装脚本会校验对应 Release 中的 `SHA256SUMS`。可以设置标准的 `HTTPS_PROXY` 环境变量访问 GitHub；脚本不会修改系统代理。

## 获取 iPhone 测试版

在 Pull Request 上添加名为 `release` 的标签后，GitHub Actions 才会运行测试并构建未签名的 Debug IPA。没有该标签时，构建任务直接跳过；标签保留期间继续推送提交会重新构建。仓库内分支的构建结果会发布到可重复下载的 [ios-test Release](https://github.com/wankunde/phone-agent/releases/tag/ios-test)：

```text
https://github.com/wankunde/phone-agent/releases/download/ios-test/PhoneAgent-ios-debug-unsigned.ipa
```

这个测试包不包含 Apple 签名，不能直接安装。苹果不允许 CI 在不提供开发者凭据的情况下生成可安装的真机包，因此需要在电脑上使用 **Sideloadly** 或 **AltStore** 完成本机签名：

1. 在电脑上完成上面的 [一键启动 Runtime](#一键启动-runtime)，并保持 Runtime 运行。
2. 从 `ios-test` Release 下载 `PhoneAgent-ios-debug-unsigned.ipa`。
3. 用 Sideloadly 打开 IPA，选择自己的 Apple ID 作为签名账号，然后安装到通过数据线连接的 iPhone。
4. iOS 可能要求开启“设置 → 隐私与安全性 → 开发者模式”，并在“设置 → 通用 → VPN 与设备管理”中信任对应的开发者证书。
5. 让 iPhone 与电脑处于同一局域网，打开 App 后扫描电脑生成的配对二维码，选择电脑上已经存在的目录并启动会话。

免费 Apple ID 的真机开发签名通常 7 天后过期，过期后需要用同一苹果账号重新侧载。CI 构建的 Debug 包允许局域网 HTTP，只用于测试；它不代表可以发布到 App Store 或通过公网安全使用。TestFlight 需要付费 Apple Developer Program 账号、Distribution 证书、描述文件和 App Store Connect API 密钥，这些凭据不能提交到仓库。

## 自动化构建与发布

- [CI](https://github.com/wankunde/phone-agent/actions/workflows/ci.yml) 只在 Pull Request 带有 `release` 标签时运行 Web 类型检查与构建、Go race 测试、Swift Package 测试和 iOS 真机 Debug 编译。添加其他标签、不带标签的 PR、普通分支推送都不会启动构建。
- 同仓库分支的 `release` 标签 PR 构建成功后，会更新 `ios-test` 预发布包。部署流程会先删除并重建这个滚动测试 Tag，因此其下载 URL 保持不变。Fork PR 的结果只保留在该次 Actions 运行中，不写入仓库 Release。
- 推送 `v*` 标签会触发 [Release](https://github.com/wankunde/phone-agent/actions/workflows/release.yml)，构建 `darwin-arm64`、`darwin-amd64`、`linux-amd64`、`linux-arm64` 四个 Runtime 二进制、未签名 iOS Debug 包和统一的 `SHA256SUMS`。

## 构建

要求 Go 1.24 或更新版本。只有修改 Web 客户端时才需要 Node.js。

```sh
cd web
npm ci
npm run build
cd ..
go build -o bin/phone-agent ./cmd/phone-agent
```

Web 构建输出到 `internal/webdist/dist`，然后由 Go 的 `embed` 打包。项目的 Rollup 使用 WASM 包，避免开发机上的原生二进制签名差异，代价是构建稍慢。

运行检查：

```sh
go test -race ./...
cd web && npm run check
```

## 快速开始

### 可信局域网测试

手机和电脑在同一可信局域网时，可以用显式测试模式直接连接，不需要 Tailscale：

```sh
./bin/phone-agent serve \
  --dev-lan \
  --data-dir /tmp/phone-agent-lan
```

`--dev-lan` 会选择电脑的一个私网 IPv4 地址并监听 `8787`。电脑有多个网卡时可以明确指定：

```sh
./bin/phone-agent serve \
  --dev-lan \
  --address 192.168.1.20:8787 \
  --data-dir /tmp/phone-agent-lan
```

这个模式只接受 `10.0.0.0/8`、`172.16.0.0/12` 或 `192.168.0.0/16` 等私网地址。它使用明文 HTTP，只应在本人控制的局域网临时测试，不能用于不可信 Wi-Fi 或公网。明文测试页也不能注册 Service Worker，因此不能验证关闭页面后的离线壳；会话和实时控制功能不受影响。

在另一个终端配对：

```sh
./bin/phone-agent pair \
  --socket /tmp/phone-agent-lan/control.sock \
  --name "My phone"
```

手机浏览器打开终端给出的 `http://局域网IP:8787/#pair=...` 链接即可。

### iPhone 原生客户端（局域网测试）

`ios/PhoneAgent.xcodeproj` 是原生 SwiftUI 客户端，同样连接电脑上的 Runtime，不改变 Runtime 的任何安全规则。要求 Xcode 16 或更新版本（部署目标 iOS 17）、一台 iPhone，以及 Apple 开发团队用于真机签名。

不想安装完整 Xcode 时，可以直接使用上一节 GitHub Actions 生成的未签名 IPA；以下步骤适用于已经安装 Xcode、希望本地调试客户端的开发者。

1. 在电脑上用局域网测试模式启动 Runtime，并生成一次性配对链接：

   ```sh
   ./bin/phone-agent serve --dev-lan --data-dir /tmp/phone-agent-lan
   ./bin/phone-agent pair \
     --socket /tmp/phone-agent-lan/control.sock \
     --name "iPhone"
   ```

2. 用 Xcode 打开 `ios/PhoneAgent.xcodeproj`，在 `PhoneAgent` Target 的 Signing & Capabilities 里选择自己的 Team；如果 Bundle ID `com.kunwan.phoneagent` 与账号冲突，改成自己的唯一标识。
3. 用数据线连接 iPhone，在手机上信任电脑并打开开发者模式；在 Xcode 顶部选择该 iPhone，运行 `PhoneAgent` scheme。
4. 手机和电脑需在同一可信局域网。首次启动时允许相机和本地网络权限。
5. 用 App 扫描电脑终端里的二维码，或直接粘贴完整配对链接，然后选择电脑上已注册的目录启动会话。

Debug 配置的 `Info-Debug.plist` 允许访问局域网明文 HTTP，仅用于本地测试；Release 配置不包含 ATS 明文例外，只应连接 HTTPS 地址。模拟器没有可用相机，可以粘贴配对链接测试；模拟器与电脑共享网络，可直接访问电脑的局域网地址。

客户端能力与 PWA 对齐：配对、目录注册、Codex/Claude/PTY/Mock 会话、结构化消息与工具事件、逐项审批、控制权与续期、显式恢复会话、只读 Git 差异、设备撤销，以及基于内置 xterm.js 的 PTY 终端（不依赖 CDN）。核心协议模型和 API 客户端位于 `ios/PhoneAgentCore`，可独立运行 `swift build`。

### HTTPS 远程访问

不用测试模式时，Runtime 只监听本机回环地址。远程访问需要由受信任反向代理终止 HTTPS，例如 Tailscale Serve。`public-url` 必须与手机看到的 HTTPS origin 完全一致，否则同源检查会拒绝写入。

以 Tailscale Serve 为例，先让当前机身出现在 tailnet，并取得它的 MagicDNS 地址，例如 `laptop.tailnet-name.ts.net`。把入口指向 Runtime：

```sh
tailscale serve --bg http://127.0.0.1:8787
```

启动 Runtime。`public-url` 必须与手机看到的 HTTPS origin 完全一致，否则同源检查会拒绝写入：

```sh
./bin/phone-agent serve \
  --data-dir "$HOME/.local/share/phone-agent" \
  --public-url https://laptop.tailnet-name.ts.net
```

在电脑的另一个终端生成配对码：

```sh
./bin/phone-agent pair --name "My phone"
```

终端会输出一次性链接和二维码。手机打开 HTTPS 链接并确认配对后，可以安装为 PWA。

其他本地管理命令：

```sh
./bin/phone-agent devices
./bin/phone-agent revoke DEVICE_ID
./bin/phone-agent reclaim SESSION_ID
```

本地命令通过数据目录下的 `control.sock` 通讯，套接字权限为 `0600`。配对链接中的秘密位于 URL fragment，不会出现在 HTTP 请求、访问日志或 Referer 中。

## 使用

1. 在手机里注册电脑上的工作区，路径必须是电脑上已经存在的绝对目录。
2. 选择 Codex、Claude、PTY 或 Mock。Mock 用于验证配对、流式消息、审批和控制权，不调用模型。
3. 选择会话要运行的工作目录，取得控制权后发送消息。Codex/Claude 的权限请求会显示准确命令或工具参数，必须由手机明确允许或拒绝。
4. Git 工作区可以打开 `Changes` 查看文件列表和 Runtime 计算的差异；非 Git 目录不会生成猜测性的差异。

Provider 没有可用版本或缺少结构化权限能力时，会拒绝创建相应会话。它不会退回屏幕解析，也不会把终端快捷键伪装成审批。PTY 会话直接运行 shell 或显式命令，适用于 Codex/Claude 的交互式 TUI，但该会话中的确认属于终端输入，不属于 Runtime 审批。

## 架构

```text
Phone PWA
  │ commands + ordered WebSocket events
  ▼
HTTPS reverse proxy (or explicit --dev-lan test mode)
  │
  ▼
Go Runtime ── SQLite: sessions, events, approvals, commands, credentials hashes
  ├── Codex adapter ── codex app-server (JSON-RPC/JSONL)
  ├── Claude adapter ─ claude stream-json + host permission responses
  └── PTY adapter ──── pseudo-terminal + canonical writer ownership
```

Runtime 是状态的唯一权威。Provider 只产生标准化事件并执行命令，不了解设备、配对或手机连接。HTTP 处理命令和一次性决定，WebSocket 提供快照与有序事件；客户端按序号去重，慢客户端被断开后从快照恢复，不会堵塞 Agent 输出或丢掉审批状态。

Runtime 只代理远程操作：注册已经存在的工作目录、在该目录启动会话，并读取 Git 状态作为只读检查信息。它不创建分支、worktree 或任务容器，也不替 Agent 决定任务如何隔离和并行。

服务重启后不会假装重新连接到旧子进程。未结束会话变为 `interrupted`，待审批变为 `canceled`，历史仍可查看。只有存在 Provider 会话 ID、Provider 声明支持恢复且用户点击 `Resume` 时才会续聊。

## 安全边界

- 配对设备能够指示本机 Agent 执行电脑账号有权执行的操作，包括终端命令。首版只应配对本人控制的设备，不提供多人共享权限。
- 应用配对控制“哪个浏览器已获授权”。生产式远程访问还必须有 TLS 和网络访问控制；`--dev-lan` 只接受私网 IPv4 并显式开启明文 HTTP，不得用于公网、通配地址或不可信网络。
- 会话凭据只以 SHA-256 摘要存入 SQLite；浏览器保存 HttpOnly、SameSite=Strict Cookie。HTTPS 下 Cookie 带 Secure。
- Codex、Claude 和 Git 的凭据留在电脑环境中，不进入手机 API、事件或 PWA 存储。
- SQLite 和工作日志没有应用层加密，可能包含对话、命令输出和终端内容。依赖操作系统账户权限和全盘加密，并应控制数据目录的备份与保留期限。
- Runtime 不提供额外的操作系统沙箱。隔离能力来自 Agent 自带沙箱、工作区策略和逐项审批；批准一个动作意味着授权该动作所显示的目标与参数。

## 首版边界

- 支持 macOS 和 Linux。Windows 进程组和 ConPTY 适配尚未实现。
- 没有公网 Relay，也没有页面关闭后的可靠推送。
- PWA 离线时只显示上次界面，不排队命令。断线重连后以 Runtime 快照为准。
- Claude 集成通过当前 CLI 的公开流式与 host 权限协议完成，契约测试使用模拟进程；使用真实账号前应在自己的 Claude Code 版本上验证允许、拒绝和取消三个路径。
- 尚未实现日志保留期限和端到端加密 Relay。这些功能可以在不改变 Runtime 权威模型的前提下增加。
