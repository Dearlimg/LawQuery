# LawQuery 答复核验与回归

## 设计依据

检索相关性、回答能否由原文推出、引用能否定位是三个问题。召回相似度不能代替后两项。以下资料为设计参考，运行时不向这些服务发送咨询数据。

- [Google Cloud Check grounding](https://docs.cloud.google.com/generative-ai-app-builder/docs/check-grounding) 将主张关联到具体证据片段，并提供整体支持度。法律问答中单项条件可能改变结论，所以这里逐项决定是否展示。
- [Ragas Faithfulness](https://docs.ragas.io/en/stable/concepts/metrics/available_metrics/faithfulness/) 先识别回答中的主张，再检查每一项能否从上下文推断。适合离线评测，不能单独衡量答案是否解决了问题。
- [FActScore](https://aclanthology.org/2023.emnlp-main.741/) 用原子事实评估长文本。原论文的人物传记实验不能直接证明中文法律问答效果。这里要求主体、适用条件、例外随结论保留。

## 执行边界

Web 服务开启 WithApplicabilityReview。模型按独立结论提交 issue，独立复核调用读取本轮对应法条、问题和事项记录。程序检查引用是否已完整送达、来源类型、编号、引文覆盖及用户陈述定位。允许同一来源有多处不同连续摘录，每一处都须匹配。语义支持关系由模型判定。未启用复核的兼容调用仍使用旧规则，不应用于验证线上语义效果。

复核仍以 issue 为最小发布单位。mixed 表示存在可分离的无依据推断。程序不会截断原句。单主题下若已有通过项，可在原预算内对一个来源独立的缺失项重答，限制其可用来源并重新复核。没有通过项时可使用本轮已读原文重答一次。重答失败保留先前通过项。已有欠薪概述候选仍需复核。关键词还用于检索、话题和提示选择。

## 日志与复现

按 run_id 串联 consultation agent、consultation validation、consultation web、consultation result。issue_index 相对当前阶段。工具 completed 只表示调用完成，最终查看 answered_count 和 citation_count。按阶段查看 validation_rule、citation_count 和 quote_count，区分 mixed、missing_condition、missing_source、quote_mismatch、fact_mismatch、missing_index 以及未完成的 unverified。联网查询单列 outcome 和 result_count。业务日志不记录原问题、原文摘录或用户事实。

在已配置模型及数据库的隔离环境设置 LAWQUERY_WAGE_PROBE=1 和 LAWQUERY_FOLLOWUP_PROBE=1，运行以下命令。会使用真实模型额度。只把合成问答打印到测试输出，不写入用户会话。

~~~sh
go test -tags live ./internal/logic/consultation -run '^TestLive(WageOverview|SemanticContrast)$' -count=2 -v
~~~

两轮测试验证最终流式正文及关键条文。语义对照测试使用合成规则，检查改述、保留意见、义务和豁免、遗漏条件、范围扩大。两种测试都不能替代跨领域人工盲评。模型自检仍可能与生成时犯相同错误，固定问题通过不代表全部结论正确。
