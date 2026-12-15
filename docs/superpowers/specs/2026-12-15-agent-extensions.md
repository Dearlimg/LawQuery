# 咨询扩展与实测

## 决策边界

[Hooks 教程](https://github.com/shareAI-lab/learn-claude-code/blob/main/s04_hooks/README.zh.md)将扩展挂在循环外。LawQuery 沿用已有 Model、StreamingModel、Event、Tool.Check 和 Turn.Reserve 接口。咨询服务每轮单独组装 [turnHooks](../../../internal/logic/consultation/hooks.go)，依注册顺序分发事件、处理模型请求和合计预算预留。这里使用进程内 Go 函数。新增扩展无需改动 internal/logic/agent。

Agent 自行选择重点、顺序、工具、澄清、修订和提交。没有按问题领域分派操作的关键词表。移除 signal_danger 和独立固定提醒，仅保留旧会话展示兼容。普通建议可以用 guidance，必须经过独立复核。法律主张须提供本轮已读来源。模型未识别紧迫性、模型不可用或预算耗尽时，无法保证产生即时提示。

## 工具与复核

- [工具契约](../../../internal/logic/consultation/contracts.go)由模型与运行时共用。嵌套对象拒绝未声明字段。身份、快照和权限来自服务端。记忆建议只对登录账号开放。模型可选目录、语义检索、法名条号精查、原文、官网检索、计算、预审与提交。复核模型只拿到 review_issues。
- [参数纠错](../../../internal/logic/consultation/corrections.go)以 tool_call_id 配对，回传 ok、error、field、message、correct_example，不回显任意输入键值。错误路径指向 Schema 属性或数组元素类型。示例只说明格式，真实编号来自本轮。独立复核按批次接收 parameter_error 和 expected_indices。引文缺失属于证据问题，另行反馈有问题的位置和已读来源。
- 首次参数错误后同工具最多自纠两轮。同批多个错误计一次，混合成功不能清零，完整成功后重置。超限终止并显示 needs_review 和 tool_correction_limit。目前没有人工队列，产品只能提示用户交由人工核对。
- [复核缓存](../../../internal/logic/consultation/recovery.go)仅在同一轮、同一快照下复用已核实的带引文段落。索引、正文、来源顺序必须一致，复用时仍核对引文定位。拒绝项不能靠换序重试。主 Agent 和复核模型上下文隔离，使用同一模型，存在共同误判风险。
- 服务配置上限为每轮 20 次模型调用、32 次工具调用、128,000 累计 token、单次输出 2,048 token 和 45 秒。环境变量优先。预算 Hook 提供剩余上限，包含复核费用。循环按请求序列化字节保守预估，另为复核预留额度，低于累计上限仍可能提前用尽预算。

## 公开资料带来的设计选择

| 公开资料 | 本次采用的做法 |
|---|---|
| [Harvey 的法律检索实验](https://www.harvey.ai/blog/fine-tuning-retrieval-models-for-legal-research)分别衡量检索和带引用回答 | 记录 candidate_count、citation_count 和 evidence_gap_count。仅返回候选时实际引用计零。数量不足以证明召回率或法律正确性。 |
| [Legora 的公开评测](https://legora.com/newsroom/legora-and-google-cloud-bring-gemini-4-models-and-workspace-integration-to-legal-teams)区分引用 ID 有效性与参考资料召回 | 分开校验来源 ID、原文位置和主张适用性，逐段查看实际回答。 |
| [通义法睿的法规检索能力](https://help.aliyun.com/zh/model-studio/tongyi-farui)涵盖精准和模糊检索 | 向 Agent 同时提供条号精查和已有语义检索，可查询当前快照收录范围。 |

以上仅依据产品公开信息。新法源的版本和缺口见[离线候选说明](../../../data/catalog/README.md)。

## 回归入口

```powershell
go test ./internal/logic/consultation -run 'TestToolContracts|TestParameterCorrections|TestMixedBatch|TestBudgetHook|TestReviewReuses' -count=1
$env:LAWQUERY_CONTRACT_PROBE="1"
go test -tags live ./internal/logic/consultation -run '^TestLiveToolContracts$' -count=1 -v
```

[参数评测](../../../internal/logic/consultation/contracts_test.go)含 29 个合成错误样例，覆盖实际观察到的超长、条数超限、额外字段等错误类型及边界和对抗输入。生产日志只按工具名和 validation_rule 聚合，按出现频率补合成样例。禁止把用户原文、工具参数或草稿纳入回归文件。

真模型回放需要配置模型、向量检索和数据库，消耗真实配额。测试只输出固定样例的答复、引用、停止原因和用量，不写入用户会话。以下回放均使用 deepseek-flash 和原有快照 3。不同运行有随机性，多处改动同时生效，不能单独推算某个改动的收益。

| 回放 | 结果与发现 |
|---|---|
| 近义问法，初版 | 第三轮累计 84,043 token，最终提交被拒，仅保留一段。精查成功无法保证最终答复通过。 |
| 近义问法，增加逐项引文反馈和纯建议类型 | 三轮完成，第三轮 32,317 token、6 条引用。 |
| 用户原话，16 次模型调用 | 第三轮 55,566 token，复核占 10 次调用，剩 1 段未核完。前两轮的无引用建议夹带法律判断。 |
| 用户原话，增加段落复用和无引用检查 | 第三轮 78,613 token，先预审再补查，未正式提交即触发 token_budget。10 条候选未作为结论依据。 |
| 用户原话，增加预算反馈 | 第三轮 86,964 token，保留 4 条引用。多次修订仍被判 mixed，首段降为缺证提示。进一步区分普通建议和法律断言的复核要求。 |
| 用户原话，澄清普通行动建议和法律断言的区别 | 最终一次三轮均 completed。第二轮复核自行修正额外字段与引文数量超限。第三轮首段先提供行动建议，再给出 4 段带引文答复和 1 段追问。 |

### 终版单次真模型运行

| 轮次 | 总 token | 候选 | 实际引用 | Agent 耗时 |
|---|---:|---:|---:|---:|
| 欠薪概述 | 28,180 | 12 | 6 | 13.67 秒 |
| 具体步骤 | 65,003 | 18 | 11 | 19.97 秒 |
| 新情况 | 79,125 | 35 | 8 | 35.44 秒 |

仍有实质误判。第一轮和第二轮把支付令描述为更快的途径。核对所引[劳动合同法第 30 条](https://www.samr.gov.cn/zw/zfxxgk/fdzdgknr/bgt/art/2023/art_0abfdd261c03417b949df19d869add8d.html)和[劳动争议调解仲裁法第 16 条](https://www.zwfw.hlj.gov.cn/oldzq/jy/fgzc/art/2024/art_857b98fcb53e44ec8bb44702cc641e3b.html)，两条均未比较程序速度。此项人工验收未通过。后续独立评测需包含主张成立但比较无据的混合段落，以及删去无据比较后可以保留的对照段落。此次单次通过无法估计稳定成功率或线上成本分布。
