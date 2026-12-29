# LawQuery 提示词维护

主对话依次加载 role.md、retrieval.md 和 answer.md。登录账号的主 Agent 还会加载 memory.md，允许提交可选的原话摘录。用户确认后的展示偏好作为独立的用户数据传入，复核模型不加载账号档案。每个工具的模型说明在 tools/ 中。参考 [Codex 分层指令](https://developers.openai.com/codex/guides/agents-md/) 和 [Claude Code 模块化规则](https://code.claude.com/docs/en/memory) 的组织方式。文件由 prompts.go 显式嵌入，修改后需重新构建。此文件不送入模型。

## 联网与类案

research.md 说明类案比较与检索隐私。referenceReview.md 仅在复核含已读案例或网页的答复时加载。guidance 的 citation_ids 可指向案例，web_ids 指向已送达的网页片段。复核员需逐一引用这些资料的连续原文。网页候选和历史答复不进入用户事实记录。

## 检索进展和预算

启用复核的咨询在每次主模型请求前更新系统提示。工具同批返回算一轮。只在 OnSuccess 后按编号统计新法条、案例、网页候选和已读原文，网页正文按片段编号计算。新读到旧候选也算进展。连续两轮没有新增时给出建议，Agent 自行决定是否换查询、读原文、澄清或提交。沿用三轮法库零命中时收起法条查询的规则。案例命中不干扰法库计数，案例仍可用 get_evidence。

提示按模型次数、工具次数、累计 token 展示剩余上限、复核预留和扣除一次提交后的可探索额度。剩余时间取自当前请求的截止时间。模型仅看到不超过 5 秒、5 至 15 秒、超过 15 秒三个区间，日志保留毫秒精度，避免调度抖动改变首轮提示。只允许提交时可探索额度为零。提示不改变主循环的总上限。

- 拟稿前取最长的至多 6 条不同原文，按每条一段、每段 120 字估算。没有原文时估一段无引文答复。工具结果在装入请求前仅用于预估，未送达不会获得引用资格。
- 收到草稿后用 reviewInput.fit 对需要复核的段落估算批次，使用请求序列化字节和最大输出估算 token。新读到原文时重新估算，预审通过则释放复核预留。补充整稿检查和格式重试取决于实际结果，仍受总预算限制。
- 每批预留一次模型调用和一次工具调用。token 预留最多取总额的三分之一和余额的一半中的较小值，还要给首轮请求或预估提交、待送达结果及反馈提示留空间。预留只约束下一次主请求，实际复核可使用剩余总额度。原文较多、草稿改变或预算过紧时仍可能缺少复核判定。

用 run_id 关联 consultation retrieval progress、consultation budget 和 consultation review usage。区分 review_reserved_tokens（实际预留）、review_estimated_tokens（按草稿估算）和 review_used_tokens（含补查的实际记账）。review_batches 包含补查和重试。日志只记计数和时间，不记录查询词或原文。

TestTwoReviewBatchesVersusFixedReserve 在相同的合成问答、两条原文和五次调用限制下对照固定预留与动态预留。固定预留执行三次搜索、一次提交和一批复核，另一段缺判定。动态预留执行两次搜索、一次提交和两批复核，整稿通过。两组均读到两条原文。模拟模型用量固定，不能用来推断线上时延、费用或准确率。

## 复核与整稿修订

- 一般答复以 300 字左右为目标，每项建议 120 字内。工具和流式预览按 Unicode 码点执行每项 600 字符上限。超长时提示拆分并重新提交整稿，禁止截断正文后直接发布。
- 用户问怎么办时，优先提供能独立照做的准备步骤或沟通文本。无引用可省略 citation_ids。法律途径按事项提交已读法条，guidance 只附已读法条时也走法律复核。无引用的建议、追问和缺口须通过语义复核。连续 3 轮查法库仍无任何候选时，暂时收起法条检索和读取工具，为实操建议留出预算。批量查询算一轮。
- 首次提交或预审遇到参数错误可纠正一次。连续两次格式不合格即停止。进入内容校验后，初稿最多修订一次，连同格式纠错合计最多 3 次。部分引用无效时，立即复核其余段落，将引用错误和复核意见一起交给主 Agent。预审只向初稿开放且不能直接发布。全部调用共享原有时间、次数和 token 限额。
- 修订仍有问题时，正文先展示通过项，保留具体澄清和缺口。程序生成的失败提示合并为一条。修订稿丢失所有实操建议和法律答复时，优先保留之前有实质内容的已核正式稿，不跨稿拼接。
- 答复最多 6 项。达到上限时原位精简，保留原事项编号。日志通过 validation_rule 区分段数、段长、遗漏编号等错误，避免记录草稿和原始参数。
- reviewPrompt.md 用 checks 核对本批段落与依据，用 whole 判断整稿。只有实际送达的待审段和本稿已审段覆盖全部编号，整稿判定才有效。多段答复必须明确 passed。单段未单列 whole 时沿用该段判定。failed 时用 whole_reason 指出改法，修复引文格式不能推翻同稿的整稿拒绝。
- 各段均通过但缺少整稿判定时，预算内用 whole.md 和 review_draft 补查一次。只看最新问题、最近一轮问答摘要与本稿正文，不能修改证据结论。预算不足或补查未完成时，正式提交保留已核内容并显示整稿未核提示。明确冲突且无法分离的整稿不作回退。日志 consultation review coverage 按 expected_count、checked_count、whole 区分送审、判定和整稿结果。
- 已加载的同会话用户消息在请求内保留脱敏原文。复核先装入段落和依据，再补入已审段、可容纳的用户原文和近期问答摘录。个案事实须同时命中原始记录与本批复核输入。相同摘录出现在多条消息中时，fact_sources 与 facts 逐项对应，历史用 message_id，本轮用 current。仅有摘要时禁止跨省略号拼接。历史答复、笔记和偏好不能作为事实依据。
- 主模型每次请求在全部 Hook 生效后记录可用工具，工具执行前按本次清单校验。流式降级重新记录，同批共用一份清单。tool_unavailable 表示工具已注册但本次不可用，不调用后端或标记已读。
- 主模型在同一轮里自行选择预审、补查、澄清和提交。启用复核时加载 revision.md。该文件与 tools/submit.md 说明每次提交完整答复的要求。review_answer 仅反馈，submit_answer 通过复核才发布。修订按 issue_id 对应原事项，保留已确认信息并同步更新 note。拒答、缺口和追问等自由文本也须复核。
- 工具参数结构、快照校验、原文送达、引文定位、计算与预算由 Go 实现。不要用关键词改写问题、固定法条排名、补写法律结论或删除模型已核实的段落。
- 从日志按 run_id 关联 consultation validation 和 consultation result。按 phase、validation_rule 查看复核原因。guidance_count 和 answered_count 分别记录终态建议和法律答复段数，withheld_count 记录省略段数，evidence_gap_count 只统计显示的缺口。不要记录用户原文或草稿。

## 回归

在仓库根目录运行 go test ./... 和 go vet ./...。TestMixedContractWithClarification 使用模拟模型检查混合草稿重答与记忆追问。配置真实模型后，可设置 LAWQUERY_FOLLOWUP_PROBE=1 并运行 go test -tags live ./internal/logic/consultation -run TestLiveSemanticContrast -count=1 检查语义对照。该测试会调用模型服务。

检索示例在 retrieval.md。新增工具须更新 contracts.go 中的参数约束和 corrections.go 中的正确示例。参数回归及真模型流程见[咨询扩展与实测](../../../../docs/superpowers/specs/2026-12-15-agent-extensions.md)。

TestWageFormatThenCitationAndMixedClaim 回放格式错误、引用错误和混合结论。TestEmptySearchRoundsLeaveRoomForAdvice 检查空查时的预算。配置测试环境并设置 LAWQUERY_WAGE_PROBE=1 后，用 live 标签分别运行 TestLiveWageOverview 和 TestLiveAdviceWithoutSources。前者读活动快照，检查具体第一步及投诉、仲裁依据。后者模拟无命中，检查能否写出催款消息。两者均调用真实模型。另需人工核实每段的附加条件、费用和速度等说法，测试通过不能证明全文准确。

## 分句引文和整稿顺序

法条段保留完整 text，另按句读和括号拆出 parts。两个及以上片段才要求通过项提交 proof，按顺序给出每个片段对应的来源 ID，允许多个片段引用同一来源。每个 ID 必须已在本段 quotes 中通过连续原文核验。part_mismatch 复用现有的格式纠正额度，不增加正文修订次数。明确判为 mixed 等不通过的内容不能靠补填编号获得通过。编号检查只能确认引文归属，是否能支持相应判断仍由语义复核决定。

如果本批同时包含已核段和待核段，并且覆盖整稿，按当前展示顺序生成 ordered_draft。仅供整稿判断，不能代替 expected_indices 中待核段的证据。无法放入完整上下文时仍走原有独立整稿复核，不允许用不完整视图通过。整稿明确退回时不再对原稿重复投票。

## 咨询生命周期和复核片段

开启适用性复核时，workflow.go 按 Prepare、Investigate、Validate、Revise、Finalize 记录本轮状态。调查阶段可以直接追问，也可按需要选择工具。提交自动触发校验，预审不发布。修订时可以再次检索，但不重置修订次数或执行预算。只有本次提交通过检查，或与已通过预审的内容完全相同，才能正常完成。终态按原有规则保留可安全展示的内容，未通过整稿复核不能标记为正常完成。

review.go 用原段落下标和 expected_indices 标识待核项。anchors.go 在放入完整依据、整稿和可选上下文之后，按剩余额度标记原文片段。标记依赖草稿、来源、片段位置和原文，映射仅保留本次实际发送的片段。复核员仍选择直接依据、给出判定并对多分句提供 proof。程序还原原文，复用来源归属、连续引文、事实与整稿检查。预算不足时退回逐字短摘，不削减依据。片段不是新证据，编号匹配也不证明结论正确。

单轮缓存绑定固定法库快照，使用完整查询参数并统一条号写法。不会合并含义相近的自然语言问题。时间提醒按本轮最慢的成功普通法条检索和原有 15 秒短时窗口计算，不改变工具授权。复核参数错误按 JSON 形态给出修复提示，不记录原始参数，不拼接多个判定。诊断事件包括 consultation workflow、consultation anchors、consultation review format。测试和指标见 [工作流实验](../../../../docs/agent-workflow-2026-12-29.md)。
