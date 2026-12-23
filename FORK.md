# Fork 说明（`cacdcaecawae/magpie`）

本仓库是 `yetone/magpie` 的轻量单 commit fork，用于配合 Phase 科研管理平台部署。

## 与上游的唯一差异

- **按上游 ChatGPT/Codex 账号绑定固定安装 UUID**（`internal/provider/codex_installation.go`）：
  - 在请求发往 ChatGPT/Codex 上游前（`internal/gateway/gateway.go` 与 `internal/gateway/codex_backend.go` 的 `provider.CodexCompressed` 之前），按最终命中的上游账号标识（`codex\x00<user>\x00<chatgpt-account-id>`）稳定派生标准小写 RFC 4122 UUIDv4。
  - 仅替换请求头（`X-Codex-Installation-Id`、`X-Codex-Turn-Metadata`）与请求体 `client_metadata`（`x-codex-installation-id`、`installation_id`、`x-codex-turn-metadata.installation_id`）中**已存在且非空**的安装编号；非 Codex 请求保持原样，不凭空注入字段。
  - 覆盖 `/v1/responses`（HTTP、入站/出站 WebSocket）、`/backend-api/codex/responses` 以及 429/529 自动切号重试（failover）。
  - 默认开启；如需临时关闭，在运行环境设置 `MAGPIE_CODEX_ACCOUNT_UUID=0`。

## 升级到上游新版本（给运维与后续 Agent）

**不要直接切回官方 `yetone/magpie` 镜像**（除非上游已原生支持按账号绑定安装 UUID），升级请按以下步骤把本 fork 的单 commit 变基到最新上游：

```bash
git remote add upstream https://github.com/yetone/magpie.git 2>/dev/null || true
git fetch upstream main
git checkout -B feat/sync-upstream main
git rebase upstream/main
# 推分支提 PR 跑完 GitHub Actions Test 后，再合入本 fork 的 main；
# 合入 main 后 .github/workflows/docker.yml 会自动构建并发布 ghcr.io/cacdcaecawae/magpie
```
