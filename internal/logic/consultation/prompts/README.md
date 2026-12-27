# LawQuery 提示词维护

主对话依次加载 role.md、retrieval.md 和 answer.md。登录账号的主 Agent 还会加载 memory.md，允许提交可选的原话摘录。用户确认后的展示偏好作为独立的用户数据传入，复核模型不加载账号档案。每个工具的模型说明在 tools/ 中。参考 [Codex 分层指令](https://developers.openai.com/codex/guides/agents-md/) 和 [Claude Code 模块化规则](https://code.claude.com/docs/en/memory) 的组织方式。文件由 prompts.go 显式嵌入，修改后需重新构建。此文件不送入模型。

## 联网与类案

research.md 说明类案比较与检索隐私。referenceReview.md 仅在复核含已读案例或网页的答复时加载。guidance 的 citation_ids 可指向案例，web_ids 指向已送达的网页片段。复核员需逐一引用这些资料的连续原文。网页候选和历史答复不进入用户事实记录。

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
