# LawQuery 项目协作说明

## 项目与范围

LawQuery 是面向中国大陆劳动争议和民事合同纠纷的毕业设计。M1 已交付 Go/Gin 服务与健康探针、双库迁移 CLI、咨询 OpenAPI 草案、DeepSeek 工具循环、Docker Compose 和 k3s 发布流程。咨询、会话和引用接口仍处于契约阶段。下一阶段范围以开发排期为准，开题报告暂缓。

- 需求与设计见 [PRD](docs/PRD/LawQuery-PRD.md)、[技术设计](docs/superpowers/specs/2026-12-09-lawquery-technical-design.md) 和 [开发排期](docs/superpowers/plans/2026-12-09-lawquery-development-schedule.md)。
- `cmd/lawquery` 启动 HTTP 服务。`cmd/lawqueryctl` 提供 `migrate up` 和 `model smoke`。Agent 循环在 `internal/logic/agent`，DeepSeek 协议适配在 `pkg/deepseek`。
- MySQL 保存业务数据，PostgreSQL + pgvector 保存向量索引，Redis 保存短期状态。版本化 SQL 在 `migrations/`，HTTP 契约在 [api/openapi.yaml](api/openapi.yaml)。
- 本地命令见 [README.md](README.md)，共享集群的初始化、发布和回滚见 [deploy/README.md](deploy/README.md)。

## 开发约定

- 直接在 `master` 开发并提交。沿用 `feat: 中文摘要`、`fix: 中文摘要`、`chore: 中文摘要`、`docs: 中文摘要`。有必要时在提交正文补充动机和影响。
- Go 改动运行 `gofmt`、`go test ./...` 和 `go vet ./...`。OpenAPI 或发布改动按对应入口校验。推送 `master` 触发 CI，k3s 发布通过手动流程触发。
- 配置由环境变量注入。仓库只保存示例值，真实数据库凭证、API Key、SSH 私钥和 kubeconfig 放在本地忽略文件或部署环境 Secret 中。bad case 使用合成或脱敏数据。

## Bad case

新增条目记录复现输入或条件、实际现象、预期行为和回归验证入口。待实测的验收项保留验证状态，拿到结果后再更新。

| 复现条件 | 曾出现的问题与预期行为 | 回归验证 |
| --- | --- | --- |
| DeepSeek 在同一批次返回普通工具和 `submit_answer` | 循环曾执行普通工具。现在整批跳过处理函数，并为每个 `tool_call_id` 回填 `terminal_must_be_alone`。 | `TestPairsToolResultsAndAcceptsFinalCall` |
| 工具参数是数组 `[]`，或最后一次允许的模型调用返回合法终止工具 | 参数错误应按对应 ID 回填 `invalid_arguments`。合法的终止调用应能在最后一次额度内完成。 | `TestPairsToolResultsAndAcceptsFinalCall` |
| 模型上报的 Token 用量超过剩余额度 | 循环曾继续执行终止工具。现在保留实际上报的用量并返回 `token_budget`，跳过工具执行。 | `TestActualUsageBeyondBudgetStopsBeforeTool` |
| 模型等待超过本轮时限，或旧上下文超过输入预算 | 超时返回 `timeout`。裁剪以历史轮次为单位，保留系统消息和当前轮。 | `TestRunStopsOnDeadlineOrBudget`、`TestTrimsWholeHistoryTurns` |
| MySQL 或 Redis 不可用，或只有 PostgreSQL 不可用 | 前者就绪探针返回 `503 unavailable`。后者返回 `200 degraded`。响应只包含依赖状态。 | `TestHealth` |
| k3s 迁移 Job 未完成或失败 | 发布脚本退出，应用 Service 和 Deployment 更新步骤不执行。排查对应数据库的迁移版本与 Job 日志。 | 检查 [deploy/deploy.sh](deploy/deploy.sh) 的 Job 等待与失败分支，M1 已用替身模拟 |
| 部署机直连 GHCR 超时 | 发布使用集群现有镜像仓库。M1 只读检查确认 SSH 隧道访问仓库 `/v2/` 返回 `200`。 | [发布配置](.github/workflows/release.yml) |

## 待实测

- 空卷启动整套 Compose，重复执行双库迁移后确认就绪探针返回 `ok`。
- 注入 `DEEPSEEK_API_KEY` 后运行 `go run ./cmd/lawqueryctl model smoke`，确认真实模型完成工具调用和结果回填。
- 首次 k3s 发布时验证共享 MySQL 8.0、PostgreSQL 16 + pgvector 与迁移脚本的兼容性，并确认节点能按摘要拉取镜像、滚动更新成功。
