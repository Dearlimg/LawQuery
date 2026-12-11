# LawQuery 核心 Agent 与 Learn Claude Code 逐章对照

参考课程当前 17 章的 README 与 `code.py`。课程基线为 [`448c75b`](https://github.com/shareAI-lab/learn-claude-code/commit/448c75bb596917ad196cc1fb7558f459c5c50fdd)。LawQuery 改造前基线为 `23fe235`。

咨询服务准备系统指令、近期历史、本事项记忆和本轮问题。模型在预算内选择已登记的工具。运行时检查输入和结果，领域代码核验引用与计算，工作区持久化终态。查原文入口仍可直接查询审核语料。

| 课程 | 内容模块 | LawQuery 对应实现与边界 |
| --- | --- | --- |
| [s01](https://github.com/shareAI-lab/learn-claude-code/tree/448c75bb596917ad196cc1fb7558f459c5c50fdd/s01_agent_loop) | 单循环、消息序列、工具返回、退出条件 | `agent.RunTurn` 共用循环，流式和普通调用只在模型适配层分支。`submit_answer` 通过宿主核验后完成，耗尽预算则以停止码收口。 |
| [s02](https://github.com/shareAI-lab/learn-claude-code/tree/448c75bb596917ad196cc1fb7558f459c5c50fdd/s02_tool_use) | 工具定义、处理器映射、批次顺序、工具回执 | `agent.New` 编译 schema，把定义和处理器一起登记。每条结果保留调用 ID，按模型顺序执行。检索和读取共享本轮状态，顺序执行可保留调用依赖。 |
| [s03](https://github.com/shareAI-lab/learn-claude-code/tree/448c75bb596917ad196cc1fb7558f459c5c50fdd/s03_permission) | 能力约束、规则检查、人工确认 | 工具名单由服务器固定。参数须匹配 schema，证据 ID 只可读取本轮快照检索的候选。工作区入口处理会话归属、CSRF、限流和计量。四个工具均为本轮查询、计算或提交，人工审批和通用命令权限超出当前产品范围。 |
| [s04](https://github.com/shareAI-lab/learn-claude-code/tree/448c75bb596917ad196cc1fb7558f459c5c50fdd/s04_hooks) | 输入、工具前、工具后、停止钩子 | 输入标准化、脱敏和 `modelTurn` 负责上下文准备，分发层检查输入。新增校验后 `OnSuccess`，只有成功的原文工具结果才能登记已读。`EventFinish` 记录停止原因，SSE 观察器撤回被拒草稿。 |
| [s05](https://github.com/shareAI-lab/learn-claude-code/tree/448c75bb596917ad196cc1fb7558f459c5c50fdd/s05_todo_write) | 待办记录、状态更新、周期提醒 | 模型从工具说明选择检索、读证据、计算和提交。SSE 进度来自实际检索和阅读事件。咨询请求无需可编辑的通用待办表。 |
| [s06](https://github.com/shareAI-lab/learn-claude-code/tree/448c75bb596917ad196cc1fb7558f459c5c50fdd/s06_subagent) | 委派、独立消息、有限工具、结果回传 | 每个咨询拥有独立的消息和证据状态。当前证据链由一个循环直接核验。额外模型委派、子任务工具和子 Agent 回传超出当前产品范围。 |
| [s07](https://github.com/shareAI-lab/learn-claude-code/tree/448c75bb596917ad196cc1fb7558f459c5c50fdd/s07_skill_loading) | 技能目录、简短说明、按需载入正文 | 系统提示和域上下文集中在 `consultation/context.go`。工具描述给出能力入口，`search_statutes` 返回候选，`get_evidence` 按需载入核验原文。宿主随代码发布规则与能力说明。 |
| [s08](https://github.com/shareAI-lab/learn-claude-code/tree/448c75bb596917ad196cc1fb7558f459c5c50fdd/s08_context_compact) | 结果预算、旧结果缩减、历史裁剪、全文压缩与恢复 | 限制单个工具载荷和单轮请求预算，整轮裁剪历史。活跃上下文仍超额时，缩减可重取的旧检索结果并保留调用关系，保留最新批次、原文和计算事实。剩余额度不足即停止。咨询无需把完整原文轨迹复制到本地文件，也无需额外摘要模型改写事实。 |
| [s09](https://github.com/shareAI-lab/learn-claude-code/tree/448c75bb596917ad196cc1fb7558f459c5c50fdd/s09_memory) | 选取、提取、合并、溯源 | 工作区保存带消息来源的用户陈述和经确认的记忆，按事项载入。提示上下文为每条记录单独预算、再次脱敏，优先保留近期历史。用户自述与引用证明分开。自动提取和模型合并需要独立的确认与溯源设计。 |
| [s10](https://github.com/shareAI-lab/learn-claude-code/tree/448c75bb596917ad196cc1fb7558f459c5c50fdd/s10_task_system) | 持久记录、状态迁移、依赖、认领 | `workspace` 受理有截止时间的咨询运行，用 Redis 和 MySQL 保护单次运行及其终态。依赖图和跨会话任务认领面向多任务产品。 |
| [s11](https://github.com/shareAI-lab/learn-claude-code/tree/448c75bb596917ad196cc1fb7558f459c5c50fdd/s11_background_tasks) | 显式后台执行、生命周期、结果通知 | 工作区运行以受理、断开和取消的业务上下文控制。模型增量经 SSE 输出，原文及终态由工作区保存。模型工具由同一循环同步完成，无独立后台工具任务。 |
| [s12](https://github.com/shareAI-lab/learn-claude-code/tree/448c75bb596917ad196cc1fb7558f459c5c50fdd/s12_cron_scheduler) | 任务定义、到点入队、空闲投递、持久计划 | 咨询由用户提交，运行截止时间只用于保护资源。定时触发、调度队列与周期咨询超出当前产品范围。 |
| [s13](https://github.com/shareAI-lab/learn-claude-code/tree/448c75bb596917ad196cc1fb7558f459c5c50fdd/s13_agent_teams) | 队友循环、消息总线、原子认领、任务隔离、控制协议 | 会话和运行由工作区隔离。模型工具共享本轮状态，工作区租约负责互斥。多 Agent 消息、任务 worktree 和模型间审批超出咨询场景。 |
| [s14](https://github.com/shareAI-lab/learn-claude-code/tree/448c75bb596917ad196cc1fb7558f459c5c50fdd/s14_mcp_plugin) | 发现、命名空间、组装工具池、宿主授权 | 工具目录与处理器作为同一个声明注册，拒绝重复名称和外部 schema 引用。当前咨询从服务器代码声明工具，外部工具发现和动态扩展需要独立的授权边界。 |
| [s15](https://github.com/shareAI-lab/learn-claude-code/tree/448c75bb596917ad196cc1fb7558f459c5c50fdd/s15_integrated_harness) | 统一请求路径、恢复、提示组装、记录结束状态 | 生产调用保持 `DeepSeek → 用量包装 → Runner → SSE` 的流式能力。回退须有下一次模型调用和输入输出预算，额度、记账故障和已开始的流直接收口。工具结果和结束原因通过同一路径记录。 |
| [s16](https://github.com/shareAI-lab/learn-claude-code/tree/448c75bb596917ad196cc1fb7558f459c5c50fdd/s16_workflow_runtime) | 脚本、结构化结果、状态事件、日志、稳定键与恢复 | 已有快照固定、幂等键、取消、结构化终态及重放。工作区重放持久化终态，内存入口支持按 SSE 游标重放增量。工作区运行中工具步骤日志和断进程后从工具步骤继续执行仍未实现。 |
| [s17](https://github.com/shareAI-lab/learn-claude-code/tree/448c75bb596917ad196cc1fb7558f459c5c50fdd/s17_goal_loop) | 目标、独立评估、继续条件、终止上限 | 目标由最新用户问题确定。代码检查提交格式、已读法条、计算依据。校验拒绝会让模型在原循环内有限修正；耗尽预算或取消时返回状态。校验覆盖证据来源与提交协议，答复对最新问题的实质相关性仍由提示和评测检验。 |

## 可复查的行为

- 用量预留发生在模型生成之前，普通和流式请求使用相同的结算逻辑。流失败时有上报用量就按上报值结算，其余已发起调用按预留估算。每次模型调用只派发一个 HTTP 请求，首片前降级属于独立模型调用。
- 流式草稿在发送前应用与最终答复相同的邮箱、手机号和身份证格式脱敏。涉及标识符的尾部可以跨分片暂存，直到收到完整边界。
- 经压缩的检索结果仍与原工具调用配对，模型可使用该次参数重新读取候选。确认已读的原文和计算结果不参与这项压缩，新旧资料仍受本轮快照约束。
- `submit_answer` 可直接提交澄清或证据不足等状态。提交 `answered` 时，所引审核法条须由本轮原文工具成功返回，计算结果须属于同一争点。失败的终止尝试仍有硬上限。
