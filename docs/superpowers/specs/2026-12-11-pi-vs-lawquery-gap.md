# Pi（earendil-works/pi）与 LawQuery Agent 能力差距调研与方案

**日期** 2026-12-11 · **基线** LawQuery `e87bd3d`（真流式 agent + typed part 协议）· Pi 仓库 `earendil-works/pi`（原 `badlogic/pi-mono`）

---

## 0. 结论

1. **前提需要纠错**：Pi 和 LawQuery 不是同一个物种。Pi 是通用**编码 agent harness**（TypeScript，读写文件、跑 shell），LawQuery 是**垂直域法律咨询 agent**（Go，服务端多租户，工具面只有 4 个且全部只读语料）。"差距"里有一半是**产品形态差异，不该追**。
2. **LawQuery 在三条线上明显强于 Pi**：持久一致性（幂等键 / 重放 / 取消竞争 / 用量预留结算）、引用可验证性（answered 必须引用本轮已读法条）、硬预算（模型调用 / 工具调用 / token / 墙钟四重上限）。Pi 官方 README 明确写着**没有内置权限系统**，也不提供业务工作流的重试、任务队列、审批。
3. **真正值得移植的是 Pi 的运行时机制，不是产品形态**：上下文压缩（compaction）、中途转向（steering）、工具并行、上下文变换分层、工具前后钩子、遥测契约。其中**评测集、遥测、提示词版本化是毕设答辩的硬缺口**，其余按收益排期。

---

## 1. 调研基线与可信度

| 来源 | 性质 | 用途 |
| --- | --- | --- |
| `packages/agent/README.md`（GitHub raw 抓取） | 一手 | Agent 构造选项、事件类型、工具接口、steering/follow-up、钩子 |
| `packages/ai/README.md`（GitHub raw 抓取） | 一手 | 多 provider 抽象、wire protocol、abort 部分结果、usage/cost、thinking level |
| `piagent.fyi/guides/core-concepts`（2026-11-30 更新） | 一手（官方文档站） | 四工具、AGENTS.md、session 树、compaction、运行模式、刻意不包含的能力 |
| GitHub 仓库首页 README | 一手 | 包清单、无内置权限系统、容器化建议 |
| LawQuery 源码（`internal/logic/agent`、`internal/logic/consultation`、`pkg/deepseek`、`internal/controller`） | 一手 | 本项目实际能力 |

**未核实项**（见第 7 节）：`@earendil-works/pi-telemetry` 的具体契约、`@earendil-works/pi-durable` 的能力边界、DeepSeek 定价、Pi 的 star 数（中文二手来源自相矛盾：2.4 万 / 9 万 / 10 万，本文不采用）。

**代码不可直接移植**：Pi 是 TypeScript，LawQuery 是 Go。本文只搬**机制**，不搬代码。

---

## 2. 定位差异（先分清，再谈差距）

| 维度 | Pi | LawQuery |
| --- | --- | --- |
| 语言 / 形态 | TypeScript monorepo，CLI + TUI + SDK | Go 单体，HTTP + SSE + 内嵌前端 |
| 使用者 | 单个开发者，本机进程权限 | 多租户匿名 + 注册用户，服务端 |
| 工具面 | `read` / `write` / `edit` / `bash`（可执行任意代码） | `search_statutes` / `get_evidence` / `calculate_values` / `submit_answer`（全部只读或纯计算） |
| 自主性 | 模型自由决定下一步，扩展补齐 plan / sub-agent | 有界循环 + 终止工具强约束，状态机式收口 |
| 安全边界 | **无内置权限系统**，官方建议容器化 | 工具面窄 + JSON Schema 校验 + PII 脱敏 + 限流 + CSRF |
| 失败代价 | 改坏本地代码，可回滚 | 输出可能被用户当作法律意见，**错引用代价高** |

**推论**：Pi 的"工具少"和 LawQuery 的"工具少"原因完全不同——Pi 是为了降低 system prompt 的 token 开销与模型困惑，LawQuery 是为了让**每个工具调用都可审计、可校验、无副作用**。后者是优势，不是差距。

---

## 3. 逐维对比

图例：✅ 具备 · ⚠️ 部分 · ❌ 缺失 · 🚫 不适用（不该补）

### 3.1 运行时机制层

| 能力 | Pi | LawQuery | 判定 |
| --- | --- | --- | --- |
| 有界循环（步数 / 预算 / 墙钟） | ⚠️ 靠扩展与 `finishTurn` 钩子 | ✅ ModelCalls 5 / ToolCalls 8 / Tokens 32000 / Timeout 18s / MaxOutput 1024 | **LawQuery 更强** |
| 工具参数 JSON Schema 校验 | ✅ `validateToolCall` / `validateToolArguments` | ✅ 启动期编译 schema，禁用外部 `$ref` | 持平 |
| 工具执行前拦截（`beforeToolCall`） | ✅ 可 block + terminate | ❌ 校验散落在 `runState.submit` / `Runner.execute` | 差距（P2） |
| 工具执行后处理（`afterToolCall`） | ✅ 可覆盖结果 / 加 details | ❌ | 差距（P2） |
| 工具并行执行 | ✅ `toolExecution: "parallel" \| "sequential"`，结果按源顺序回填 | ❌ 串行（`loop.go` 顺序遍历 calls） | 差距（P1，需实测收益） |
| 工具进度流式上报（`tool_execution_update`） | ✅ `onUpdate` 回调 | ⚠️ 有 `tool-input-delta` / `tool-output-available`，无工具内部进度 | 差距（P3） |
| 上下文裁剪 | ✅ `transformContext` 钩子 | ✅ 按整轮裁剪（`request()` 的 `first` 指针） | 持平 |
| **上下文摘要压缩（compaction）** | ✅ `compaction.reserveTokens` / `keepRecentTokens`，切点落在轮中间时单独摘要前缀，摘要里带"读过/改过的文件列表" | ❌ **只会整轮丢弃，无摘要** | **差距（P1）** |
| **中途转向（steering）** | ✅ `agent.steer()`，当前工具跑完后注入；另有 `followUp()` 队列 | ❌ 只能取消（cancel），不能改向 | 差距（P1） |
| 上下文变换与 LLM 消息转换分层 | ✅ `transformContext` → `convertToLlm` 两段 | ❌ 拼装硬编码在 `modelHistory` + `run()` | 差距（P2） |
| UI-only 消息类型 | ✅ `AgentMessage` + `CustomAgentMessages` 声明合并 | ⚠️ `Message` 只有 4 种 role，UI 事件走旁路 `Emitter` | 差距（P3） |
| abort 保留部分结果 | ✅ `stopReason: "aborted"`，content / usage 保留，可续跑 | ⚠️ ctx 取消即终止；前端已收到增量，但服务端 `Result.Answer` 丢弃 | 差距（P2） |
| 思考预算（thinking level / budget） | ✅ 7 档 level + `thinkingBudgets` | ⚠️ 硬编码 `thinking:{"type":"disabled"}`（实测不带会返 89KB 英文 reasoning） | **刻意选择，不改** |

### 3.2 持久与一致性层

| 能力 | Pi | LawQuery | 判定 |
| --- | --- | --- | --- |
| 会话持久化 | ✅ JSONL 树（`id` / `parentId`），`/tree` `/fork` `/clone` | ✅ MySQL 关系表 + `conversation_revision` | 持平（形态不同） |
| 会话分支 / 回溯 | ✅ 原地分支、放弃分支可摘要 | ❌ 线性历史 | 🚫 法律咨询"试错回溯"需求弱于编码 |
| 幂等键与重放 | ❌ 官方明说 session 不提供业务重试策略 | ✅ `Idempotency-Key` + 冲突 409 + 终态重放 | **LawQuery 更强** |
| 取消与完成竞争 | ❌ | ✅ 会话租约 + 单一终态 | **LawQuery 更强** |
| 用量预留 / 结算 | ❌（只统计 token 与成本） | ✅ `model_usage` reserve → settle，chat_tokens 与 embedding_calls 分开，`quota_epoch` | **LawQuery 更强** |
| 成本统计 | ✅ `usage.cost.total` + `totalFromProvider` + cacheRead/Write | ⚠️ 只取 `total_tokens`（`client.go`），input/output/cache 列有但没填 | 差距（P1，很小改动） |
| 断线续流 | ⚠️ 事件流可重放，无 `Last-Event-ID` 语义 | ✅ 单调 `id:` + 内存 `streamLog` + `Last-Event-ID` 增量补发 | **LawQuery 更强** |
| 多 provider 抽象 | ✅ `Models` + `Provider`，9 种 wire protocol，动态目录 | ❌ 硬绑 DeepSeek 单 endpoint | 🚫 毕设单模型即可；不必抽象 |

### 3.3 可观测与评测层

| 能力 | Pi | LawQuery | 判定 |
| --- | --- | --- | --- |
| 事件流 | ✅ 9 类 typed event（`agent_start` / `turn_*` / `message_*` / `tool_execution_*` / `agent_end`） | ✅ typed part 协议，对齐 Vercel AI SDK / AG-UI | 持平 |
| 遥测契约 | ✅ `@earendil-works/pi-telemetry`（vendor-neutral contracts + conformance tests） | ❌ 只有 `slog` 行日志带 `run_id`，无 span、无指标聚合 | **差距（P0）** |
| 脚本化假模型 | ✅ `fauxProvider()` / `fauxToolCall` | ✅ 60 个 Go 测试，含 `-tags live` 真机用例 | 持平 |
| **端到端评测集** | ⚠️ 靠社区共享 OSS session 数据 | ❌ **无题集**。排期把 50 题评测放 M5（2027-05） | **差距（P0，答辩硬缺口）** |
| 提示词版本化 | ✅ `.pi/SYSTEM.md` / `APPEND_SYSTEM.md` + skills | ❌ `const systemPrompt` 硬编码在 `service.go:327` | **差距（P0）** |

### 3.4 产品形态层（全部 🚫，不要抄）

| Pi 能力 | 为什么不适用于 LawQuery |
| --- | --- |
| `bash` / `read` / `write` / `edit` 四工具 | 服务端多租户，任意代码执行等于把主机交出去。工具面窄是安全设计 |
| MCP（v0.99.0 起内置扩展）、扩展系统、skills | 毕设单场景，4 个工具够用；插件化只增加攻击面 |
| 子 agent、plan mode、todo | 法律咨询要的是**确定性收口**（终止工具 + 状态枚举），不是自主规划 |
| TUI / CLI / RPC / SDK 四种运行模式 | 交付形态是 Web |
| 容器化沙箱（Gondolin / Docker / OpenShell） | 无代码执行工具，不需要沙箱；隔离靠"工具无副作用" |
| OAuth 订阅登录、`/share` 上传 gist | 不适用 |

---

## 4. LawQuery 已领先 Pi 的能力（不要被"差距"叙事带偏）

| 能力 | 实现位置 | 为什么 Pi 没有 |
| --- | --- | --- |
| 引用强校验：answered 必须引用本轮 `get_evidence` 读过的法条，且必须含 `DocumentStatute` | `consultation/tools.go` `submit()` | Pi 是编码 agent，工具结果不需要可验证性 |
| 终止工具必须单独调用（`TerminalMustBeAlone`），最多 2 次修正 | `agent/loop.go` `batchError` + `maxTerminalAttempts` | Pi 用 `terminate` hint，语义更松 |
| 外部 JSON Schema 引用被禁用（`noSchemaLoader`） | `agent/loop.go` | 防止 schema 远程加载 |
| PII 进模型前脱敏（邮箱 / 身份证 / 手机号） | `consultation/input.go` `redact` | Pi 本地运行，无多租户隐私要求 |
| 工具入参不回显到事件流 | `consultation/bridge.go` `onEvent` 注释 | 同上 |
| 预算四重硬上限 + 超预算前停止工具执行 | `agent/loop.go` + `config/agent.go` | Pi 靠 `finishTurn` 与扩展 |
| 快照固定（已受理请求继续用原语料快照） | `consultation/service.go` `PreparedRun` | 不适用 |
| 增量 JSON 参数的 UTF-8 / 代理对 / `\uXXXX` 分片安全解析 | `pkg/deepseek/arguments.go` | Pi 由 `pi-ai` 统一处理 |

---

## 5. 能力方案

按"毕设必需性 × 收益 / 成本"排序。P0 是答辩硬缺口，P1 是体验与正确性，P2 是架构整洁，P3 明确不做。

### P0-1 端到端评测集（对应排期 T13，提前到 M4 之前）

| 项 | 内容 |
| --- | --- |
| 差距 | 60 个 Go 测试覆盖单元与集成，但**没有端到端题集**。排期的 6 项验收指标（Recall@5 ≥85%、回答通过率 ≥80%、引用可定位率 100%、边界状态命中率 ≥90%、关键错误 0、P95 ≤20s）目前没有任何回归网 |
| 风险 | 改 prompt、换模型、调检索参数都无法量化；答辩时"三组对照"拿不出基线 |
| 最小方案 | ① `cmd/lawqueryctl/eval.go`：`lawqueryctl eval --set dev --snapshot <id>`，逐题跑 `Service.RunWithEvents`，收集 `Result` 与事件流；② 题集 `testdata/eval/*.jsonl`，每题含：题面、已知事实、预期状态、预期条文版本、最小证据片段、边界类别；③ 评分器分三层——**确定性**（状态码、引用 ID 是否属于该快照、引用是否本轮读过、是否含法条）、**规则**（要点关键词覆盖率）、**人工复核**（关键错误：编造法条 / 用未核实版本下个案判断 / 把案例事实当用户事实）；④ 先 20 条（12 可答 + 8 边界）跑基线，再扩到 50 条 |
| 验收 | 输出 Recall@5 / 回答通过率 / 边界命中率 / 关键错误数 / P95 表；CI 跑 5 条 mock-model smoke 子集（不烧真 key），真机全量手动跑 |
| 成本 | 竖切片 1 天；主要工作量在人工标注 50 题 |

### P0-2 遥测：trace + 指标 + 成本

| 项 | 内容 |
| --- | --- |
| 差距 | 只有 `slog` 行日志带 `run_id`（`service.go` `observe`）；无 span、无 P95 聚合、无成本。排期 T12 要求"运行日志能按请求定位版本、耗时、用量和停止原因" |
| 最小方案 | ① `run_id` 已有，加 `span_id`：每次 model call 与 tool call 一个 span，落 `agent_spans` 表或 JSONL（字段：run_id / span_id / parent_span_id / kind / tool / code / duration_ms / tokens / started_at）；② 指标聚合：成功率、P95、每轮成本、工具失败率、停止原因分布；③ 成本：先补齐 input/output/cache token（见 P1-4），金额列留空待定价核实 |
| 验收 | `lawqueryctl spans --run <id>` 打出调用树；一条 SQL 能出 P95 与停止原因分布；日志不含咨询原文、原始模型回包、凭证 |
| 成本 | 1～2 天 |

### P0-3 提示词版本化

| 项 | 内容 |
| --- | --- |
| 差距 | `const systemPrompt` 硬编码在 `internal/logic/consultation/service.go:327`，改一个字无法追溯，也没法做 A/B |
| 最小方案 | 抽到 `internal/logic/consultation/prompts/v1.md`，用 `embed.FS` 加载；启动时算 sha256 前 12 位作 `prompt_version`；写进 run 记录与日志；换文件即换版本 |
| 验收 | 任一 run 可反查 prompt 版本；同一题集在两个 prompt 版本下的评测结果可对比 |
| 成本 | 半天 |

### P1-1 上下文摘要压缩（compaction）

| 项 | 内容 |
| --- | --- |
| 差距 | `agent/context.go` 只按整轮丢弃。多轮咨询里"用户三轮前说过入职日期是 3 月 1 日"被裁掉后直接消失，模型只能重新追问 |
| 最小方案 | ① 在 `Runner.request()` 之前加 `Summarizer` 接口：裁剪点之前的轮次 → 一次 LLM 调用生成**结构化摘要**（争点列表、已确认事实、已查阅 citation ID、已排除方向）；② 摘要作为一条带标记的消息保留，标注"以下为历史摘要，不得作为法条依据"；③ 摘要失败 / 超预算 → 降级为当前的整轮丢弃；④ 对齐 Pi 的做法：摘要里保留"已读引用 ID 列表"，避免压缩后引用校验失效 |
| 硬约束 | 摘要**只能复述，不得引入新事实**；摘要不得进入 `state.read`（不能被当作已查阅引用） |
| 验收 | `TestCompactionKeepsConfirmedFacts`（裁剪后仍能引用更早轮次的用户事实）、`TestCompactionFallsBackToTrimOnModelError`、`TestSummaryCannotSatisfyCitationCheck` |
| 成本 | 2 天 |

### P1-2 中途转向（steering）

| 项 | 内容 |
| --- | --- |
| 差距 | 只有取消。用户想补一句"另外我还在试用期"必须等本轮结束或取消重来 |
| 最小方案 | ① `Runner` 加 steering 队列（带缓冲 channel），在**每批工具执行结束后、下一次 model call 前** poll；② controller 加 `POST /api/v1/consultations/:id/steer`，与现有会话租约、幂等键协调；③ SSE 发 `status` part"已接收补充"；④ 语义对齐 Pi：当前工具跑完再处理，不打断半途 |
| 风险 | steering 会改变争点集合，与"引用必须本轮读过"耦合——steering 消息追加进 exchange，`runState.byID` / `read` 保留不清空 |
| 验收 | 并发测试：run 进行中提交 steer，最终答案覆盖 steer 提到的事实；steer 与 cancel 同时到达只有一个终态 |
| 成本 | 2 天 |

### P1-3 工具并行（先实测再决定）

| 项 | 内容 |
| --- | --- |
| 差距 | `loop.go` 串行遍历 `calls`。`search_statutes` 走 pgvector + MySQL 回查，是 IO 密集 |
| 最小方案 | `errgroup` 并发执行**普通工具批次**（`batchError` 已禁止终止工具与普通工具同批，语义天然安全）；tool result 仍按 assistant 原始顺序回填（Pi 的保证：完成顺序发事件，源顺序持久化） |
| 风险 | `runState` 的 `byQuery` / `byID` / `read` / `order` / `querySeq` 是共享可变状态；`querySeq` 决定 SSE `queryID`，必须串行分配 |
| 验收 | `TestParallelToolCallsMatchSequential`（结果与串行完全一致，queryID 仍单调） |
| 决策门槛 | **先测串行下两次 search 的耗时占比**。若 P95 没降 ≥15%，不做 |

### P1-4 补齐 token 维度（input / output / cache）

| 项 | 内容 |
| --- | --- |
| 差距 | `pkg/deepseek/client.go` 只取 `usage.total_tokens`；`model_usage` 表已有 `input_tokens` / `output_tokens` / `cache_hit_tokens` / `cache_miss_tokens` 四列但从未写入。`stream.go` 已收到 `PromptTokens` / `CompletionTokens`，只是没往下传 |
| 最小方案 | `agent.Response` 加 `Usage` 结构；`MeteredModel` 落库四列；成本按 DeepSeek 价目表算（**定价待核实**） |
| 验收 | `lawqueryctl model smoke` 输出 input / output / cache / total 四项 |
| 成本 | 半天 |

### P2 架构整洁（有余力再做）

| 项 | 方案 | 验收 |
| --- | --- | --- |
| 上下文变换分层 | 抽 `ContextBuilder`：system → 长期记忆 → 历史轮次 → 事实注入 → 当前轮，每层独立可测（对应 Pi 的 `transformContext` / `convertToLlm` 两段） | 每层有独立单测；新增记忆类型不改 `Runner` |
| 工具前后钩子 | `agent.Tool` 加 `Before` / `After`；用途：统一审计、每工具限流、终态工具的二次确认 | 钩子拒绝时返回的 tool result 模型能看懂并自纠 |
| abort 保留部分结果 | 取消时把已生成的 `text-delta` 聚合进 `Result.PartialAnswer`，与 Pi 的 `stopReason: "aborted"` + 保留 content 对齐 | 取消后仍能展示已生成部分，且不写终态 |

### P3 明确不做

session 树 / 分支、MCP、扩展系统、子 agent、plan mode、四工具 + bash、容器化沙箱、多 provider 抽象、thinking budget 放开（与 P95 ≤20s 冲突，且不向前端暴露思维链是刻意设计）。

---

## 6. 风险与下一步

| 风险 | 概率 | 影响 | 缓解 |
| --- | --- | --- | --- |
| 评测集标注工作量挤压 M4 正式语料时间 | 中 | 高 | 先 20 条跑通链路，标注与语料审核并行 |
| compaction 摘要引入新事实（法律场景最危险） | 中 | 高 | 摘要只复述 + 显式标记 + 单测断言摘要不能通过引用校验 |
| steering 与幂等 / 租约 / 取消竞争交叉出并发 bug | 中 | 中 | 复用现有竞争测试骨架，先补 `steer + cancel` 用例再上功能 |
| 工具并行收益不足白做 | 中 | 低 | 先测耗时占比，设 15% 门槛 |
| 遥测落库拖慢热路径 | 低 | 中 | 异步写 / 采样；先 JSONL 后入库 |

**下一步（按优先级）**

1. 跑一次现有链路的耗时拆解（model call vs tool call vs DB），用数据决定 P1-3 是否做。
2. 落 P0-3（提示词版本化，半天）——它是 P0-1 评测集的前置：没有版本号，评测结果不可复现。
3. 落 P0-1 竖切片：20 题 + 评分器 + 基线表。
4. 落 P0-2 遥测 span + P1-4 token 维度（两者可合并一次改动）。
5. 视 M4 进度决定 P1-1 compaction 与 P1-2 steering。

---

## 7. 待确认清单

| 项 | 核实方式 |
| --- | --- |
| `@earendil-works/pi-telemetry` 的具体契约（span 字段、是否 OpenTelemetry 兼容） | 读 `packages/telemetry/README.md` 与 conformance tests |
| `@earendil-works/pi-durable` 的能力边界（是否覆盖重试 / 任务队列 / 审批） | 读 `packages/durable/README.md` |
| DeepSeek 定价（用于 P1-4 成本列） | 官方定价页 |
| Pi 当前稳定版本号与 API 稳定性（`pi-agent-core` 是否仍频繁 breaking） | GitHub Releases；本文引用的 API 来自 2026-12-11 的 main 分支 README |
| LawQuery 串行工具调用的耗时占比（P1-3 决策依据） | 本地 `stream probe live` + span 埋点实测 |
