# Phase 使用的 Magpie fork

[本仓库](https://github.com/cacdcaecawae/magpie)以 [yetone/magpie](https://github.com/yetone/magpie) 为上游。Phase 需要网关在选号后处理 Codex 安装编号。直接换回上游镜像会丢失这项行为。

## 账号与请求范围

[网关说明](docs/subsystems/gateway-routing.md#codex-installation-ids-in-the-phase-fork)和[实现](internal/provider/codex_installation.go)记录了适用范围。签名后按 `codex\x00<user>\x00<chatgpt-account-id>` 派生固定小写 UUID，使用 v4 版本和变体位。同一工作区的不同用户各有自己的值。标识是确定性的，仅用于请求元数据，不能当成登录凭证。

- HTTP 与 WebSocket 的 Responses 请求在压缩前处理。429 或 529 切换到另一个账号，每次都按实际账号计算。可识别账号的搜索、模型列表和语音握手也处理已有安装编号。
- 只修改非空的安装编号字符串。保留重复请求头、其余 JSON 字节和原始重试输入。`x-codex-turn-metadata` 支持对象和内含 JSON 的字符串。单独的 `client_metadata.installation_id` 缺少 Codex 专属标记时保持原样。
- 单账号直转只处理与本机当前登录一致的请求。同一工作区其他席位的登录不会套用本机编号。无法归属的登录、上游 API key 和 Magpie 退出后的独立本机转发保持原样。设置 `MAGPIE_CODEX_ACCOUNT_UUID=0` 并重建容器可恢复原透传行为。

## 临时查看进出网关的 UUID

本 fork 新增 [`onCodexInstallation` 回调](docs/subsystems/gateway-request-hooks.md#codex-installation-notification-in-the-phase-fork)。只给受信任的 `*.hooks.mjs` 在已保存选项中设置 `"observeCodexInstallation": true`。默认关闭。回调可以单独导出，无需读取对话正文。

```js
export function onCodexInstallation({ inbound, outbound, more }, ctx) {
  // inbound.ids 是入站各字段的 UUID。outbound 中每次写入各有一组 ids。
  // 可在这里按 ctx.key.id 限定需要观察的调用方。
}
```

每个 Responses 请求结束时最多通知一次。HTTP 从最终请求体的副本解压读取，写入成功才记录。WebSocket 读取成功写出的那一帧，复用连接时不重复记握手头。切号重试的各次发送分别列出。写出成功无法证明上游已接收。

- `outbound: []` 表示未观察到写往 Codex Responses 的成功发送。若有发送记录且其中 `ids: []`、没有 `incomplete`，表示该次发送未带非空安装编号。
- `incomplete: true` 表示字段格式异常、超出读取上限或未能读完整。保留前 8 次发送，额外次数见 `more`。
- 插件只在核查期间开启，使用受限的临时存储，结束后撤下并清理数据。安装或撤下该插件无需重建网关。回调开关与 `MAGPIE_CODEX_ACCOUNT_UUID` 互相独立。

## 升级

先确认 `origin` 指向本 fork，`upstream` 指向 `https://github.com/yetone/magpie.git`，使用干净的完整工作树。首次合入本功能时用 squash，保留一个功能提交。后续升级先把当前实际差异整理成一个本地提交，再将它变基到目标上游版本。

```sh
git remote -v
git fetch origin main
git fetch upstream main
base=$(git merge-base origin/main upstream/main)
git diff --stat "$base" origin/main
```

核对差异中有本文件、安装编号改写、进出站观察回调及测试。`go.mod` 和 `go.sum` 还包含网络、压缩、图像和更新签名验证等依赖的安全更新。[SSH 代理](internal/netproxy/ssh.go)兼容新版 `x/crypto` 在打开转发通道时返回的 `io.EOF`，保留原来的错误提示。上游已包含修复时保留上游的兼容新版本，避免降级。若出现其他功能、没有补丁或找不到共同祖先，先查明原因。浅克隆需要先补齐历史。选择新的分支名，以下命令只在新分支整理已有改动。

```sh
branch="sync/phase-$(git rev-parse --short upstream/main)"
git switch -c "$branch" "$base"
git merge --squash origin/main
git diff --cached --stat
git commit -m 'gateway: bind existing Codex installation IDs per account'
git rebase upstream/main
git diff --stat upstream/main HEAD
git diff --check upstream/main HEAD
go mod verify
CGO_ENABLED=0 govulncheck -tags=nogui,grpcnotrace .
go test -tags nogui ./internal/update -run '^TestAttestation'
go test -tags nogui ./internal/netproxy ./internal/gui -run '^Test(Saved)?SSHProxy'
go test -tags nogui -run 'TestGatewayCodexInstallationOptIn|TestCodex(AccountInstallation|InstallationHook|WebRunSearchesOnChatGPTAccount|VoiceJoinsTheCall|PoolForwardsCodexHeaders)' ./internal/provider ./internal/gateway ./internal/plugin
```

核对新上游的签名、重试与压缩顺序。推送新分支到 `origin` 并向本 fork 的 `main` 提交 PR。等待 Test 全部通过。升级 PR 保留上游提交历史，用合并提交，便于下次确定共同祖先。不要强推 `main`。

## 镜像与回退

1. 等待合入提交对应的 [Docker 工作流](.github/workflows/docker.yml) 完成。`main` 生成 `ghcr.io/cacdcaecawae/magpie:edge`。只有不含连字符的正式 `v*` 标签会同时更新 `:latest`。
2. 从该次构建核对镜像摘要。生产 Compose 用 `ghcr.io/cacdcaecawae/magpie@sha256:<摘要>` 固定版本。镜像私有时使用有读取权限的部署凭据。先拉取和试启动，再备份配置及旧镜像引用。
3. 保留 `/config`、网络和别名，只重建 Magpie。检查容器健康、Phase 到网关的访问、授权和模型列表。回退时切换到之前的镜像引用并恢复相应配置，保留故障现场和新增数据。
