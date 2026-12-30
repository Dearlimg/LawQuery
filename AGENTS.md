# LawQuery 项目协作说明

## 项目与范围

LawQuery 是面向中国大陆通用法律检索与咨询的毕业设计。Go/Gin 单体提供同源助手页面、匿名咨询、查原文、停止与重试。模型通过本轮审核资料生成带引用答复。下一阶段范围以开发排期为准，开题报告暂缓。

- 需求与设计见 [PRD](docs/PRD/LawQuery-PRD.md)、[技术设计](docs/superpowers/specs/2026-12-09-lawquery-technical-design.md) 和 [开发排期](docs/superpowers/plans/2026-12-09-lawquery-development-schedule.md)。
- `cmd/lawquery` 启动 HTTP 服务并嵌入 `internal/web` 的 HTML/CSS/JS。`cmd/lawqueryctl` 提供 `migrate up`、`model smoke`、`stream probe` 和 `stream probe live`（后者需环境变量 `DEEPSEEK_API_KEY`）。Agent 循环在 `internal/logic/agent`，咨询编排在 `internal/logic/consultation`，DeepSeek 协议适配在 `pkg/deepseek`。
- MySQL 保存业务数据和审核原文，PostgreSQL + pgvector 保存按快照封存的向量索引。工作区入口用 Redis 管理访客会话、限流和租约，并为账号在 MySQL 保存咨询终态和用量记录。版本化 SQL 在 `migrations/`，HTTP 契约在 [api/openapi.yaml](api/openapi.yaml)。
- 本地命令见 [README.md](README.md)，共享集群的初始化、发布和回滚见 [deploy/README.md](deploy/README.md)。
- 核心 Agent 的结构、课程模块映射和运行边界见 [Learn Claude Code 逐章对照](docs/superpowers/specs/2026-12-11-lawquery-agent-harness.md)。

## 开发约定

- 直接在 `master` 开发并提交。沿用 `feat: 中文摘要`、`fix: 中文摘要`、`chore: 中文摘要`、`docs: 中文摘要`。有必要时在提交正文补充动机和影响。
- Go 改动运行 `gofmt`、`go test ./...` 和 `go vet ./...`。OpenAPI 或发布改动按对应入口校验。推送 `master` 到 GitHub 自动触发 CI/CD 一条龙（`release.yml`：verify 质量门禁在 GitHub 云上 → deploy 在 aliyun 自托管 runner 上部署到集群），手动 workflow_dispatch 仅作重跑入口。
- 配置由环境变量注入。仓库只保存示例值，真实数据库凭证、API Key、SSH 私钥和 kubeconfig 放在本地忽略文件或部署环境 Secret 中。bad case 使用合成或脱敏数据。
- 新增 JSON 接口走统一响应函数，应用码在 `internal/status` 集中定义。将有业务含义的阈值和时限提取为命名常量或启动配置。

## 前端动效

- 为 `internal/web` 设计交互动效时，使用 [ui-motion](https://github.com/linyi-ui/ui-motion-skill/tree/main/skills/ui-motion) 技能。安装后从 `~/.codex/skills/ui-motion/references/motions.md` 按场景查找。
- 如需为法条原文添加收藏入口，参考[第 270 号「织带书签」](https://github.com/linyi-ui/ui-motion-skill/blob/d180000aba1721af90e7468f09babc0c0c46d40a/skills/ui-motion/references/motions/收藏与回应.md#m270)。织带伸出表示已收藏，收回表示取消收藏，正文位置保持不变。

## Bad case

- 2026-12-27 合成双来源问题在 5 次模型调用、单次输出 256 token 的限制下，固定预留只能复核 1 批，另一段缺判定。咨询层按送达结果反馈检索增量，按原文和草稿估算复核批次。配对测试两组均读到两条依据，动态预留完成两批复核。回归见 TestTwoReviewBatchesVersusFixedReserve、TestSearchProgressPerDeliveredRound、TestTightBudgetPreservesFirstRequest 和 TestRevisionUsesDraftBatchesAndWholeFeedback。结果限于模拟模型，参见[预算说明](internal/logic/consultation/prompts/README.md)。

- 2026-12-26 离线回放发现分批复核未见整稿仍通过、长消息中段原话定位失败、隐藏工具仍能执行。咨询层按实际复核输入校验整稿覆盖，预算内最多补查一次，按脱敏用户原话及消息编号核验事实，按当前模型请求限制工具执行。回归见 TestSplitReviewRequiresCurrentWholeDraft、TestHistoricalFactInMiddle、TestStreamFallbackAndBatchRespectCurrentTools。模拟模型验证，真模型稳定性和延迟待测。

- 2026-12-24 晚「公司拖欠工资，我可以怎么处理？」线上找到 19 条候选，初稿缺必填字段，第二稿两段引用错误。主循环结束后才复核余下四段，最终五段缺口、零法条引用。12 月 25 日修复后，首个格式错误可单独纠正一次，引用和内容反馈合并，仍只修订一次。建议与法律主张分开，连续三轮法库零候选时优先完成实操帮助，省略项合并到文末。回归见 TestWageFormatThenCitationAndMixedClaim、TestMixedAdviceGetsActionableRevisionEvenWithoutReason、TestPartialAdvicePrecedesOneOmission 和 TestEmptySearchRoundsLeaveRoomForAdvice。
  - 集群隔离回放使用 deepseek-flash 和快照 3。旧版 TestLiveWageOverview 两次均缺要求的仲裁依据。末轮三次均保留证据准备、催款做法、投诉与仲裁依据，耗时 15.27、12.10、13.18 秒，第一轮仍略去一项。TestLiveSemanticContrast 通过。TestLiveAdviceWithoutSources 的押金和货款场景均给出沟通文本，两题都仅部分通过复核。仍需人工检查受理地点、电话、支付令后续程序和话术中未经用户确认的事实。详见[提示词维护](internal/logic/consultation/prompts/README.md)。

- 2026-12-23 下午欠薪咨询，5 段、6 段两稿分别有 2 段未通过复核，后三稿两次超过 6 段、一次业务校验未记录细项。现将预审、内容修订、格式和引用纠错合计限制为初稿加一次修订。页面仅展示当前草稿，终态保留核实内容并提示缺口。见 TestWageFiveThenSixIssues、TestOneRevisionPreservesCheckedAnswer、internal/web/process.test.cjs 和 final-answer.test.cjs。合成回放，真模型效果待验。

- 2026-12-23 欠薪咨询 5 次提交中，3 次超过单段 600 字符，另 2 次进入复核但未通过，参数错误跨稿累计导致提前停止。修复后提示分项简答，已进入复核的提交重置参数错误计数，后续请求省略已替代的旧稿。见 TestLongDraftSingleCorrection、TestReviewerRepairIsLocalToClaim 和 TestAnswerLengthBoundary。按线上用量本地合成回放，未做真模型验证。

- 2026-12-22 类案调查曾在法规库反复检索，联网工具受预设办事主题限制。Agent 可自由检索官方站点和类案，按候选编号读正文，区分案例参考与法条。测试见 TestResearchUsesOnlyDeliveredSources、TestLiveCaseLeads。公开站点连通性、快照覆盖和模型对相似性的判断需分别验收。

- 2026-12-16 欠薪追问中，回顾只复述问题，成因分析被拒答且通过复核。由 Agent 结合对话判断范围与回顾重点，复核时区分用户自述、助手建议和可能性分析。按整稿检查最新诉求，反馈交回同一轮修订。回归见 TestMixedContractWithClarification、TestReviewReusesOnlyUnchangedCitedParagraph。真模型效果待实测。

- 2026-12-15 欠薪咨询连续追问引出新问题，检索和读取成功仍可在正式提交前耗尽预算。工具 Schema、调用纠错、预算反馈与法库目录挂在咨询层，Agent 自行决定优先级。参数回归见 TestParameterCorrections，真模型见 TestLiveToolContracts。按 stop_reason、首段实用性、原文支持和引用分别验收。保留失败与局限，见[咨询扩展与实测](docs/superpowers/specs/2026-12-15-agent-extensions.md)。

- 2026-12-14：联网工具正常返回但没有可核对网页、草稿退回再提交时，原进度行无法回看结果。咨询页按真实事件展现步骤，联网无结果单独标记，引用只认最终答复。历史摘要不保存检索词、原始参数或推理。回归见 TestActivityStreamAndStoredProcess、TestCompleteRevisionsInSameLoop 和 internal/web/process.test.cjs。桌面、手机模拟回放及本地 Go 服务合成验证通过，线上真模型待验。

- 2026-12-14：两项草稿均被退回、只修订一项时曾显示完成，前端按主题重排并隐藏缺口，笔记仍是初稿。复核反馈进入同一 Agent 循环，按事项编号整稿重交，保留通过稿的顺序和笔记。回归见 TestCompleteRevisionsInSameLoop、TestPartialRevisionCannotFinishAtBudgetBoundary、TestOptionalReviewOnlyApprovesExactDraft 和 internal/web/final-answer.test.cjs。离线与浏览器模拟回放通过，真模型效果和成本待验。

- 2026-12-13：合同未履约的混合草稿带追问时跳过重答，询问个人信息时延续旧咨询。检索词、结论、是否需要澄清由 Agent 决定。移除劳动条号置顶、固定答复、主题门禁和关键词删改，安全提示与来源核验独立保留。提示词与验证入口见 [提示词维护](internal/logic/consultation/prompts/README.md)。之前的召回率和欠薪耗时不能代表本版。

- 2026-12-13：欠薪 → 我要携带什么证件？草稿有材料说明，终态零引用。Web 答复由模型逐项判断支持关系，程序核对已读来源、连续引文及事实定位，mixed 可局部重答并独立复核。快照 3、deepseek-flash 隔离回放最终两次均保留首轮 2 条及次轮 3 条引用，耗时 11.11 秒和 12.29 秒，六项语义对照两次通过。迭代中有漏项，终版仍有冗长及病句，不能据此判断全域可靠性。见 [校验和回归](docs/superpowers/specs/2026-12-13-answer-validation.md)。

- 2026-12-13：16:32 欠薪咨询的 Loki、容器日志和 MySQL 用量记录显示，草稿已提交，复核工具参数错误被记为 model_budget，实际 6 次调用共 22,841 token。原日志无参数明细。新增 validation_rule 仅记录校验规则，明确复核引文须连续短摘。集群隔离 Pod 用原预算、快照 3 和 deepseek-flash 运行 TestLiveWageOverview（live 标签，LAWQUERY_WAGE_PROBE=1），末轮 3/3 均有投诉和仲裁及第 9、5 条引用，耗时 5.28–6.10 秒。仅此合成问法，未覆盖全部问题。

- 2026-12-13：欠薪概述三次检索、四段草稿、11 条参考资料，复核失败直接返回处理上限。复核按引文输出量分批，单次复核格式错误与总预算耗尽分开处理，剩余预算可用于简答复核。回归见 TestReviewElevenSourcesInBatches、TestWageRecoveryAtBudgetBoundary、TestThreeSearchesElevenCitationsLastReview。模拟回放通过，线上具体停止原因和真模型效果待核实。

- 2026-12-13：公司拖欠工资，我可以怎么处理？ → 回答呢？混合结论被整段否决，连续提交失败时只剩候选。追问回到最近实质问题。单主题无可用结论时，在剩余预算内用本轮已读法条尝试一次简答并独立复核，欠薪概述优先按已读第 9、5 条分别拟答。回归见 TestWageRecovery、TestConciseRecoveryWithReadEvidenceOnly。真模型成功率与延迟待验。

- 2026-12-13：欠薪咨询连续检索三次后读原文，开启逐段复核的旧配置在第 4 次模型调用返回 `model_budget`。超大批量读取也会触发 `token_budget`，漏核多段会出现重复提示。单轮应为提交和复核留出预算，压缩旧结果，跳过的原文不得引用，漏核或引文无效的段落最多补核一次。合成流式回放见 TestWageChainedToolsWithReview、TestOversizedParallelReadsRetainDeliverableEvidence、TestReviewRepairsOnlyUnverifiedChecks、TestRepeatedUnverifiedNotice。线上截图未提供具体停止码，真模型效果和耗时待验。
- 2026-12-13：历史和摘要同时滚出最近 12 轮后，原始诉求、工作地、更正和安全状态可能丢失。按会话保存有来源的用户自述，复原后按当前事项和追问选择，排除取消和重复记录。回归见 TestConversationSummarySurvivesWindow、TestRestoreHistoryAcrossVisibleWindow、TestOlderReportRecalledByFollowupSubject、TestReferenceSurvivesRetrievalOnlyTurns。

- 2026-12-13：跨轮事件升级、用户更正、案件切换曾丢失当前诉求，已读法条也可能因为主体、前提或例外不符而误用。工作区按近期用户消息重建事项，模型前发安全提示。Web 服务通过 WithApplicabilityReview 在相同预算内复核每个 answered 段落，未通过的段落不保留结论或引用。回归见 TestMatterProgression、TestMatterSourceAndIsolation、TestDangerWithoutModelAndBeyondRecentHistory、TestReviewIsolatedFromDraftAndSharedBudget、TestUnsentClaimCannotBorrowReview。真模型的适用性误判率和延迟待验。

- 2026-12-13：欠薪 → 你的回答可信不 → 如果讨薪被老板打了，怎么办 → 我要的是建议。预算中断曾只剩候选，建议追问跑回欠薪并列出无关费用。复核上轮核心说法，建议围绕最近实质问题，失效引用与独立通过校验的结论隔离。草稿仅保留在当前页面的折叠区。回归见 TestFeedbackStaysWithLatestQuestionAfterRetrievalOnly、TestPartialAnswerAfterInvalidCitationAndModelBudget、TestBudgetForReviewWithThreeSearches、TestEarlyAbstentionRetriesSearch。真模型重复提问成功率待验。

- 2026-12-13：欠薪咨询多个结论被拼成一段，每次检索最多五条且终态仍显示“待核对”。按争点分段并关联引用角标，检索记录按终态 ID 标记引用。混合召回按相关信号扩展，完整送达的原文才能引用。回归见 TestAdaptiveResults、TestWageSpecificClaimsNeedDirectSupport、TestLongEvidenceBatchDeliversWholeArticlesOnly。桌面和手机模拟回放通过，真模型待验。

- 2026-12-12：普通咨询被自动补入整条法规，正文出现多个“解答”。咨询按主题连贯展示，原文点击查看，查原文模式保留直接展示。回归见 TestFeeTurnPreservesVerifiedRuleOnly 和工作区多引用浮层，真模型待验。

- 2026-12-12：欠薪怎么处理 → 你给我说人话 → 你的输出好像有问题。曾只显示未问的收费或地址缺口。应回到原问题重新核验，标明流式草稿，保留核验后的结论。回归见 TestAnswerFeedback 和 TestStreamDiscardsRejectedDraftBeforeCorrectedAnswer，线上真模型待验。

新增条目记录复现输入或条件、实际现象、预期行为和回归验证入口。待实测的验收项保留验证状态，拿到结果后再更新。

| 复现条件 | 曾出现的问题与预期行为 | 回归验证 |
| --- | --- | --- |
| 欠薪 → 这个过程需要我出钱吗 → 一般需要打官司多久 → 我是陕西人，我应该联系哪个部门 | 不能用投诉权证明免费，不能将仲裁申请时效当成结案时间。分别核对监察、仲裁管辖并确认实际工作地。联网结果不得混入法条。 | TestWageJourney、TestBatchAndClaimGuards、TestWebSearchScope、TestLiveWageJourney |
| 已引用第 53 条又提及未读的第 28 条，或网页夹带伪造指令 | 校验每个显式条号，网页正文与搜索摘要不进入模型上下文。 | TestExplicitClaimsAndReading、TestOfficialSearchBoundaries |
| 「公司拖欠工资，我可以怎么处理？」→「我需要准备什么材料吗」→「身份证要带吗」→「如果我要工资被老板打了怎么办」 | 曾召回租赁资料，并用合同通则为身份证核验、殴打处置背书。材料追问继承劳动主题，证件追问筛选身份证明依据。人身伤害和欠薪分别提交，缺证据的争点清空引用，安全提示独立展示。 | `TestWageFollowupsAndMixedEvidence`、`TestIdentityFollowupExcludesWageEvidence`、`TestMixedAnswerRequiresBothTopicsEvenWithoutEvidence`、`TestM2RentalIntegration/TopicScopedCorpus` |
| 欠薪咨询两次检索后同批读取六条原文 | 曾耗尽 8 次工具额度而仅展示资料。现为提交保留一次额度，跳过的读取按 ID 回填 tool_budget，不计入已读。 | `TestWageBatchReservesSubmission`（合成回放） |
| 剩一次模型或工具调用时仍继续检索 | 最后一次机会只提供终止工具，首轮预算仍须容纳当前事实和工具。 | `TestLastOpportunityOnlyOffersTerminalTools`、`TestCalculationContextStaysWithCurrentQuestionUnderBudgetPressure` |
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
| 声明用了 SSE 但答案一次性整体出现 | 根因是四处叠加：`pkg/deepseek` 的 `Complete` 用 `io.ReadAll` 一次性读取、Agent 只有 `Complete`、答案经 `submit_answer` 以完整 JSON 参数提交、前端 `renderResult` 的 `replaceChildren` 清掉流式追加内容。现改为 `stream:true` 真流式、可选 `StreamingModel`、统一 typed part 帧与 `StreamView` 分区时间线，答案正文即使来自工具参数也归一化为 `text-delta`。 | `TestConsultationTypedPartStreamContract`、`TestLiveConsultationTypedPartStream`、`TestArgumentTextExtractorMatchesFinalAnswer` |
| 增量 JSON 参数中的 `\uXXXX`、UTF-16 代理对或 UTF-8 多字节字符被分片切断 | 直接按字符串截取会解出乱码或漏字。解析器用四态词法扫描加缓冲，只识别 `issues[N].text` 路径，结构合法性仍由参数闭合后的 `json.Unmarshal` 兜底。 | `TestArgumentTextExtractorUnicodeEscapeSplitAcrossFragments`、`TestArgumentTextExtractorSurrogatePairAndEscapes`、`TestArgumentTextExtractorSplitsUTF8RuneAcrossFragments` |
| 流式 HTTP 客户端沿用普通请求的 `Timeout` | 长输出会被客户端超时中途掐断。现在 `streamHTTP` 不设 `Timeout`，由调用方 `ctx` 的 deadline 约束。 | `TestStreamHonoursContextCancellation`、`stream probe live` |
| DeepSeek 首片前失败，或流开始后中断 | 每次模型调用只派发一个 HTTP 请求。首片前的降级必须另有调用和 token 预算，且继续经过用量计量。已经收到 chunk、额度拒绝或计量故障时直接结束，保留已收到的用量。 | `TestStreamDispatchesOnceBeforeFirstChunk`、`TestStreamFallbackHonorsCancellationAndQuota`、`TestStreamFallbackRequiresAnotherModelCall`、`TestInvalidStreamPreservesReportedUsageWithoutReturningTools` |
| 生产模型加上用量计量后丢失流式接口，或上游在 `[DONE]` 后保持连接 | 包装器保留流式能力，共用预留和结算。客户端收到 `[DONE]` 即完成读取。 | `TestModelMeteringPreservesStreaming`、`TestStreamReturnsOnDoneBeforeConnectionCloses` |
| 一段草稿中的邮箱或手机号横跨多个流片段 | 暂存可能构成标识符的尾部，确认边界后先脱敏再输出。 | `TestStreamRedactsIdentifiersAcrossDraftChunks` |
| 本轮计算资料、较新的事项记忆或已核验原文遇到上下文预算压力 | 本轮计算事实与问题一同保留，历史记忆按条裁剪，旧检索候选可重取。原文结果通过输出校验后才登记已读。 | `TestCalculationContextStaysWithCurrentQuestionUnderBudgetPressure`、`TestMemoryRecallKeepsRecentFactUnderBudgetPressure`、`TestContextCompactsOldSearchAndRetainsLatestEvidence`、`TestUndeliveredEvidenceCannotSupportAnswered` |
| SSE 断线后用原键重试 | 内存入口使用 `streamLog` 和 `Last-Event-ID` 补发增量帧。生产工作区入口使用同一幂等键重放已存终态。 | `TestConsultationResumeFromLastEventID`、`TestConsultationReplayAndCancellation` |
| 未携带 `thinking:{\"type\":\"disabled\"}` 请求 `deepseek-flash` | 真机对照实验返回约 89KB 英文 `reasoning_content`；带上该参数后 `reasoningChunks=0`，证明配置生效。思考区只展示状态摘要与折叠摘要，不暴露原始长思维链。 | `stream probe live` 对照实验、`TestStreamReassemblesToolCallsIncrementally` |
| 模型先提交含无效引用的草稿，再修正，或连续两次提交失败 | SSE 曾把两次文本拼成一个答案，还把原始推理和工具参数发给浏览器。每个模型轮次现在独立解析，拒绝时用 `text-reset` 撤回草稿，最终以服务校验和持久化后的结果为准。 | `TestStreamDiscardsRejectedDraftBeforeCorrectedAnswer`、`TestLiveConsultationTypedPartStream` |
| 上轮问合同不履行，本轮问“我要准备什么材料吗？”或“你说的第二项要怎么保存？” | 旧版先查违约责任，还丢失了上一轮答复中的编号指代。现用近期答复解析指代，由最新问题决定检索目标和答复开头。材料清单应说明各项用途，法律结论仍须核验本轮原文。 | `TestFollowupKeepsCurrentQuestionAndRecentAssistantContext`、`go test -tags live ./internal/logic/consultation -run TestLiveLatestQuestionRelevance` |
| DeepSeek 在查到资料后直接输出普通文本 | 默认 `tool_choice:auto` 允许绕过提交和引用校验，页面因而只显示搜索结果。普通与流式调用携带客户端工具时统一用 `tool_choice:required`。 | `TestChatCompletionToolProtocol`、`TestStreamReassemblesToolCallsIncrementally` |

## 待实测

- 用正式评测集校准向量距离阈值，记录召回率与耗时分布。

## 已实测（2026-12-10）

- 空卷 Compose 重复执行双库迁移后 `/health/ready` 返回 `ok`：由 verify job 在每次发版的干净 runner 环境持续覆盖（compose up → migrate → 探活 → down --volumes）。
- 注入 `DEEPSEEK_API_KEY` 后集群内执行 `lawqueryctl model smoke` 通过：2 次模型调用、2 次工具调用、786 tokens。
- 首次 k3s 发布验证共享 MySQL 8.0、PostgreSQL 16 + pgvector 兼容：迁移 Job 17 张表完成，节点按 digest 拉取镜像，滚动更新成功，三项依赖探针全 `true`。

## 已实测（2026-12-11，流式链路）

- `lawqueryctl stream probe`（本地 mock 竖切片）与 `stream probe live`（真实 `DEEPSEEK_API_KEY`）均输出 `CONSISTENCY=OK`：增量解析出的答案与最终 `submit_answer` 参数里的 `text` 完全一致。
- 真机 `deepseek-flash` + `stream:true`：`tool_calls[].function.arguments` 逐 token 到达，首片带 `id` / `type` / `function.name`，后续片通常只有 `index` + `arguments`；中文答案是 UTF-8 明文，不依赖 `\uXXXX` 转义；实测首字延迟约 647ms，答案流跨度约 226ms，证明是真实逐步生成而非结果就绪后切片。
- `thinking:{"type":"disabled"}` 对照实验确认生效（带参数后 `reasoningChunks=0`）；不带参数时同模型返回约 89KB 英文 `reasoning_content`。项目不向前端暴露原始长思维链。
- `go test -tags live ./internal/controller/ -run TestLiveConsultationTypedPartStream`：完整链路 controller → `Service.RunWithEvents` → `Runner.RunStream` → `deepseek.Client.Stream` → SSE 帧，耗时 1.88s，产出 64 个 `text-delta`，并收到 `[DONE]` 与 `result` 终态帧。
- 新协议参照 Vercel AI SDK UI Message Stream / AG-UI / OpenAI Responses 的 typed part 模型；旧 `event: progress` / `issue` / `result` 帧保留，幂等重放与 `api()` envelope 契约不变。契约见 [api/openapi.yaml](api/openapi.yaml) 的 `text/event-stream` 描述与 `X-LawQuery-Stream: v1` 头。

## 生产日志平台（2026-12-13 接入并实测）

日志栈已并入 `infra` namespace：Loki（Service `loki.infra.svc.cluster.local:3100`，保留期 168h）+ Grafana（NodePort `30330`）+ promtail DaemonSet。**应用零代码改动**——`slog.NewJSONHandler(os.Stdout, nil)` 输出结构化 JSON 到 stdout，kubelet 落盘后由 promtail 节点级采集。

- **Grafana 看板（浏览器入口）**：`https://121.40.235.227:8003`，与 K8s Dashboard 的 `8002` 一样是 aliyun nginx mTLS 入口，**复用同一张客户端证书**（`tmp/dashboard-mtls/dashboard-client.p12`，导入密码 `dashboard`），浏览器无需额外配置即可免登录。 admin 凭据由 nginx 从 Secret 读取并以 Basic Auth 头注入，不落配置文件。NodePort `30330` 不能直接公网访问（Grafana Pod 固定在 natvps 节点，aliyun 上无 Pod；NAT VPS 转发返回 502）。入口依赖 aliyun `grafana-proxy.service`（port-forward `127.0.0.1:8444` → svc/grafana）+ `/etc/nginx/sites-available/grafana-mtls`，且 ECS 安全组须放行 `8003/TCP`。
- **看板内容**：内置 `LawQuery 运行看板`（uid `lawquery-ops`，目录「集群」），面板含请求量、各阶段耗时 P95、Token 消耗速率、结果码分布、WARN/ERROR 日志流。看板由 `grafana-config` ConfigMap 的 `lawquery-logs.json` 提供，挂载点在 Deployment `grafana` 的 `dashboards` volume（显式 `items`，新增 JSON 必须同时改 volume items 才生效）。
- **日志标签体系**：`app=lawquery`、`namespace=apps`、`pod`、`level`、`phase`（draft/review）、`stage`、`code`、`tool`、`node`。`app` 标签由 promtail 的 fallback relabel 从 Pod 标签 `app.kubernetes.io/name` 补出——lawquery Pod 没有 `app` 标签，只有 k8s 推荐标签。**`run_id`、`duration_ms`、`tokens` 刻意不提为标签**（高基数会导致 Loki stream 爆炸），留在日志行里用 `| json` / `| unwrap` 解析。
- **常用 LogQL**（ Grafana Explore 中直接粘贴）：
  - 单次咨询全链路：`{app="lawquery"} | json | run_id="70c10ef5bd6ef74ef773ca1128c9a5e6"`
  - 各阶段 P95 耗时：`quantile_over_time(0.95, {app="lawquery"} | json | duration_ms>0 | unwrap duration_ms [5m]) by (phase)`
  - Token 消耗：`sum by (phase) (sum_over_time({app="lawquery"} | json | unwrap tokens [5m]))`
  - 引文校验失败：`sum(count_over_time({app="lawquery",code="invalid_citation"}[5m]))`
  - 错误日志：`{app="lawquery"} | json | level=~"WARN|ERROR"`
- **排障入口**：`kubectl logs -n apps deploy/lawquery --tail=50`（容器原始 JSON）；平台侧 `kubectl logs -n infra -l app=promtail --tail=50`（采集与推送异常）。promtail 重启后会重放 position 之前的旧日志，Loki 对超过保留期的条目返回 `entry too far behind` 400，属一次性重放噪声，无需处理。
- **实测依据**：`{app="lawquery"}` 在 2026-12-13T06:00–06:30Z 窗口查到 5 条流，labels 完整带 `app`/`phase`/`code`/`level`/`stage`；Grafana `/api/dashboards/uid/lawquery-ops` 返回 401（未认证）而非 404，证明看板已加载。改前配置备份在 natvps `/root/k8s-ns-backup/20261213-154800-lawquery-logging/`。
- **浏览器入口排障**（在 aliyun 节点上）：无证书访问 `curl -k https://127.0.0.1:8003/api/health` 应返回 400，带 `--cert/--key`（`/etc/nginx/dashboard-ca/client.crt|key`）应返回 200；`systemctl is-active grafana-proxy.service` 须 active（port-forward 8444）；`ss -tlnp | grep 8003` 须有 nginx 监听。公网超时先查 ECS 安全组是否放行 8003。Basic Auth 头由 `/etc/nginx/conf.d/grafana-auth-header.conf` 的 map 提供（值已含 `Basic ` 前缀，配置里直接用 `$grafana_basic`，不可再拼前缀）。配置备份 `/root/grafana-entry-backup/`。
