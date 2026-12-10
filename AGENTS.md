# LawQuery 项目协作说明

## 项目与范围

LawQuery 是面向中国大陆劳动争议和民事合同纠纷的毕业设计。Go/Gin 单体提供同源助手页面、匿名咨询、查原文、停止与重试。模型通过本轮审核资料生成带引用答复。下一阶段范围以开发排期为准，开题报告暂缓。

- 需求与设计见 [PRD](docs/PRD/LawQuery-PRD.md)、[技术设计](docs/superpowers/specs/2026-12-09-lawquery-technical-design.md) 和 [开发排期](docs/superpowers/plans/2026-12-09-lawquery-development-schedule.md)。
- `cmd/lawquery` 启动 HTTP 服务并嵌入 `internal/web` 的 HTML/CSS/JS。`cmd/lawqueryctl` 提供 `migrate up` 和 `model smoke`。Agent 循环在 `internal/logic/agent`，咨询编排在 `internal/logic/consultation`，DeepSeek 协议适配在 `pkg/deepseek`。
- MySQL 保存业务数据和审核原文，PostgreSQL + pgvector 保存按快照封存的向量索引，Redis 保留依赖探针。当前匿名会话、限流和请求重放有界地保存在单进程内。版本化 SQL 在 `migrations/`，HTTP 契约在 [api/openapi.yaml](api/openapi.yaml)。
- 本地命令见 [README.md](README.md)，共享集群的初始化、发布和回滚见 [deploy/README.md](deploy/README.md)。

## 开发约定

- 直接在 `master` 开发并提交。沿用 `feat: 中文摘要`、`fix: 中文摘要`、`chore: 中文摘要`、`docs: 中文摘要`。有必要时在提交正文补充动机和影响。
- Go 改动运行 `gofmt`、`go test ./...` 和 `go vet ./...`。OpenAPI 或发布改动按对应入口校验。推送 `master` 到 GitHub 自动触发 CI/CD 一条龙（`release.yml`：verify 质量门禁在 GitHub 云上 → deploy 在 aliyun 自托管 runner 上部署到集群），手动 workflow_dispatch 仅作重跑入口。
- 配置由环境变量注入。仓库只保存示例值，真实数据库凭证、API Key、SSH 私钥和 kubeconfig 放在本地忽略文件或部署环境 Secret 中。bad case 使用合成或脱敏数据。
- 新增 JSON 接口走统一响应函数，应用码在 `internal/status` 集中定义。将有业务含义的阈值和时限提取为命名常量或启动配置。

## Bad case

新增条目记录复现输入或条件、实际现象、预期行为和回归验证入口。待实测的验收项保留验证状态，拿到结果后再更新。

| 复现条件 | 曾出现的问题与预期行为 | 回归验证 |
| --- | --- | --- |
| DeepSeek 在同一批次返回普通工具和 `submit_answer` | 循环曾执行普通工具。现在整批跳过处理函数，并为每个 `tool_call_id` 回填 `terminal_must_be_alone`。 | `TestPairsToolResultsAndAcceptsFinalCall` |
| 工具参数是数组 `[]`，或最后一次允许的模型调用返回合法终止工具 | 参数错误应按对应 ID 回填 `invalid_arguments`。合法的终止调用应能在最后一次额度内完成。 | `TestPairsToolResultsAndAcceptsFinalCall` |
| 模型上报的 Token 用量超过剩余额度 | 循环曾继续执行终止工具。现在保留实际上报的用量并返回 `token_budget`，跳过工具执行。 | `TestActualUsageBeyondBudgetStopsBeforeTool` |
| 终止工具提交了未查阅的引用，或在一轮中重复搜索相同关键词 | 拒绝未经查阅的引用，允许一次修正。同一轮复用相同关键词的检索结果。 | `TestAgentRejectsInventedCitationAndUsesVerifiedExcerpt` |
| 口语提问「房东不归还押金怎么办」与法条原文措辞不一致 | 使用活动快照的 pgvector 召回，再按原文摘要、效力日期和撤回状态校验引用。案例和问答只作辅助。 | `TestM2RentalIntegration`、`TestCaseCannotAloneSupportAnswered` |
| 复用请求键提交不同内容，或其他会话按这个键请求取消 | 分别返回 `409` 和 `404`。同一会话的有效取消返回 `202`，再次提交同键同参时重放已保存结果。 | `TestConsultationReplayAndCancellation` |
| 模型等待超过本轮时限，或旧上下文超过输入预算 | 超时返回 `timeout`。裁剪以历史轮次为单位，保留系统消息和当前轮。 | `TestRunStopsOnDeadlineOrBudget`、`TestTrimsWholeHistoryTurns` |
| MySQL 或 Redis 不可用，或只有 PostgreSQL 不可用 | 前者就绪探针返回 `503 unavailable`。后者返回 `200 degraded`。响应只包含依赖状态。 | `TestHealth` |
| k3s 迁移 Job 未完成或失败 | 发布脚本退出，应用 Service 和 Deployment 更新步骤不执行。排查对应数据库的迁移版本与 Job 日志。 | 检查 [deploy/deploy.sh](deploy/deploy.sh) 的 Job 等待与失败分支，M1 已用替身模拟 |
| 部署机直连 GHCR 超时；宿主机 docker 拉外网基础镜像超时（alpine:3.23 实测失败，mirrors 不可靠） | 发布使用集群镜像仓库 `registry.local:30500`（双节点可达，实测 push 拿到 digest）；镜像构建改用 `deploy/Dockerfile.prebuilt`（FROM 本地 alpine:3.20，二进制由宿主机编译，零网络依赖）。 | [deploy-lawquery-remote.sh](deploy/README.md)、[Dockerfile.prebuilt](deploy/Dockerfile.prebuilt) |
| GitHub 托管 runner（海外 Azure）SSH 直连部署机高端端口 | TCP 层不可达：部署机 auth.log 零海外连接记录（本机无防火墙，INPUT 全 ACCEPT），属国内 NAT VPS「仅保证国内方向入站」的线路属性，配置无法修复。CD 的 deploy job 改跑 aliyun 自托管 runner（国内方向可达），runner 只编排（传源码 + 触发部署脚本）。 | deploy job `runs-on: [self-hosted, deploy-aliyun]`；部署机 auth.log 出现 aliyun 来源连接 |
| 自托管 runner 2.328.0 注册报 404 | GitHub 已强制最低注册版本 2.329.0（2026-02 changelog），与 token 有效性无关；两个新 token 同样 404。升级到 2.338.2 后注册成功。 | `/opt/actions-runner` 版本 ≥ 2.329；config.sh 输出 `Settings Saved` |
| runner 2.338 按 2.328 的路径把 systemd unit ExecStart 指到 `bin/run.sh` | 2.338 的 `run.sh` 在包根目录，`bin/` 下没有 → 服务崩溃重启循环，`systemctl is-active` 一直 `activating`。unit 的 ExecStart 改为 `/opt/actions-runner/run.sh`。 | `systemctl is-active gha-runner-lawquery` = active，日志出现 `Listening for Jobs` |
| aliyun 直连 GitHub release CDN 下载 runner 包 | 实测 18 KB/s（api.github.com 0.4s 只是延迟好，带宽与延迟是两回事）；换 ghfast.top 镜像 557 KB/s（约 30 倍）。镜像不支持 `curl -C -` 断点续传：会从头重下并追加到旧文件，产生畸形大文件（449MB/真实 217MB）。下载后必须用官方 SHA256 校验再解压。 | `sha256sum -c` 通过；`ls -la` 大小与 GitHub 页面 Content-Length 一致 |
| 以 root 运行 runner 的 `config.sh` | 报 `Must not run with sudo` 拒绝注册。预期用专用低权用户：`gha` 用户注册并常驻（systemd `User=gha`，目录属主 gha）。 | 服务定义 `User=gha`；`ls -ld /opt/actions-runner` 属主非 root |
| 仅 workflow 或文档变更的 push 触发自动发版 | 镜像 digest 不变属预期：编译产物字节相同，内容寻址 digest 一致，deploy.sh 幂等 apply，无 rollout 扰动。集群侧应看到 runner 连接但镜像引用不变。 | 部署机 auth.log 出现 runner 连接、`deployment/lawquery` 镜像 digest 与上一版一致、健康探针不变 |

## 待实测

- 注入真实 `EMBEDDING_API_KEY` 后验证租赁语料的实际召回，再用正式评测集校准阈值和耗时。

## 已实测（2026-12-10）

- 空卷 Compose 重复执行双库迁移后 `/health/ready` 返回 `ok`：由 verify job 在每次发版的干净 runner 环境持续覆盖（compose up → migrate → 探活 → down --volumes）。
- 注入 `DEEPSEEK_API_KEY` 后集群内执行 `lawqueryctl model smoke` 通过：2 次模型调用、2 次工具调用、786 tokens。
- 首次 k3s 发布验证共享 MySQL 8.0、PostgreSQL 16 + pgvector 兼容：迁移 Job 17 张表完成，节点按 digest 拉取镜像，滚动更新成功，三项依赖探针全 `true`。
