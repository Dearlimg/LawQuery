# LawQuery 账号长期记忆

2026-12-14

一次提问可能同时包含长期偏好和个案事实。比如“以后都先给结论，再列步骤。这个月房东扣了八百元押金。”用户确认第一句后，新咨询可继续沿用该结构。第二句留在租赁会话，不能凭它推断另一件纠纷的金额或当事人。

## 调研和选择

| 公开资料 | 对本项目的启发 | 本次选择 |
| --- | --- | --- |
| [Codex Memories](https://developers.openai.com/codex/memories/) | 区分生成和使用。后台筛选可用会话，整理摘要和佐证，允许控制记忆行为。 | 复用已完成的用户消息作为出处。在最终提交中附带建议，用户确认才写入，避免后台重读整批咨询。 |
| [Claude Code Auto Memory](https://code.claude.com/docs/en/memory#auto-memory) 和 [Anthropic 上下文工程](https://www.anthropic.com/engineering/effective-context-engineering-for-ai-agents) | 保持入口简短，按需取用主题细节，控制无关信息占用的上下文。 | 跨会话只加载小型表达偏好档案。当前事项按会话 ID 读取，预算紧张时整条裁剪。 |
| [LangChain 的用户档案与记忆集合](https://docs.langchain.com/oss/python/concepts/memory) 及[同步和后台更新的比较](https://www.langchain.com/blog/memory-for-agents) | 单一档案容易被整份改写，记忆集合又需要处理重复和更新。 | 偏好每类保留一条，按类别局部替换。事项事实用多条独立记录。提议复用已有模型调用，提示词和参数仍会消耗 token。 |
| [LongMemEval](https://arxiv.org/abs/2410.10813) 和 [OP-Bench](https://arxiv.org/abs/2601.13722) | 需检验事实更正、无信息时的克制、无关信息干扰及过度迎合。 | 检查另一会话实际拿到的上下文、同类更新、撤销、账号边界与复核隔离。以下是本项目的合成测试，未运行两篇论文的完整基准。 |

## 存储和调用

1. 使用服务端登录态确定账号。访客和查原文路径不读取账号记忆。登录咨询按账号加载语言、语气、详略、结构四类偏好，每类最多 120 字。原事项最多读取最近更新的 12 条确认事实，单独保留消息编号。账号偏好按类别和正文作为低优先级用户数据进入主 Agent，预算不足时可能被裁剪。计算事实、独立复核及法律证据库不接收这份档案。
2. 主 Agent 可在 `submit_answer` 中附带一条 `memory_suggestion`。Go 核对类别与作用域、长度、是否为本轮连续原话及脱敏标记。仅已完成的答复返回建议。建议随对话记录保存，不会自动写入长期记忆。界面也允许手动摘录。
3. 预览接口检查消息归属、角色、运行状态和原文片段。默认作用域为当前会话。账号偏好需明确给出类别和摘录。Redis 将作用域、原文片段、来源和旧值版本绑定到本人提议，10 分钟过期。预览展示将被替换的旧值。确认只接收提议 ID。
4. MySQL 事务锁定用户行，核对被替换记录的 ID 和修订号，清空旧正文后从来源消息插入新条目。来源丢失则回滚，预览后有并发修改则返回 409。重复确认同一有效提议返回同一条记录。确认后清理临时提议。复用现有 `memory_items`、唯一提议键与级联外键，无新迁移。
5. 修改和删除按账号、条目和修订号执行。删除后下一次请求不再从记忆库读取，原对话、历史建议和已经开始的请求不受影响。删除整个来源会话会级联删除关联记忆，未过期的临时提议也无法再写入。替换后的偏好绑定新来源，删除新版不会恢复旧版。

## 边界和验收

类别由模型建议、用户确认。短文本的真实含义依赖模型和用户判断，接口只能校验结构、来源及长度。若手动把案情写入表达偏好，它可能随其他咨询发送给模型。不要在偏好中填写身份信息。系统提示要求服从本轮明确更正、忽略记忆中的工具指令及法律主张。提示词无法保证模型每次都遵守，需要单独做真模型评测。

| 入口 | 检查内容 |
| --- | --- |
| `go test ./internal/logic/consultation -run 'TestAccountMemorySuggestion|TestPreferencesAreNotEvidence'` | 原话核对、访客工具定义、取消、脱敏及复核上下文隔离 |
| `go test ./internal/controller -run 'TestM3AccountMemoryIntegration|TestM3WorkspaceIntegration' -count=1` | 使用隔离的 MySQL 库 lawquery_m3_test 和 Redis DB 13，设置 LAWQUERY_M3_INTEGRATION=1。覆盖重新登录、账号隔离、案情隔离、并发确认、过期、替换、删除和回滚 |
| `node --test internal/web/memory.test.cjs` | Edge 与 playwright-core，模拟接口，在 1280 与 375 像素宽度回放预览、替换、修改和删除 |
| 待实测 | 真实模型识别长期与临时要求的准确性、本轮与旧偏好冲突时的遵从率、无关案情误用率、额外 token 和延时 |
