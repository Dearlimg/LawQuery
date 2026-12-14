# LawQuery 提示词维护

主对话依次加载 role.md、retrieval.md 和 answer.md。每个工具的模型说明在 tools/ 中。参考 [Codex 分层指令](https://developers.openai.com/codex/guides/agents-md/) 和 [Claude Code 模块化规则](https://code.claude.com/docs/en/memory) 的组织方式。文件由 prompts.go 显式嵌入，修改后需重新构建。此文件不送入模型。

## 复核与局部重答

- reviewPrompt.md 只接收当前问题、事项记录、待审段落与对应原文。一般性整理建议和条件式回答不要求先证明用户符合条件。具体法律效果仍需核对原文。
- repairPrompt.md 根据已读原文重新组织答案。主模型接收按 index 定位的复核反馈，可以继续检索和分段修订，保留通过段落与追问。修订稿仍须独立复核。
- 工具参数结构、快照校验、原文送达、引文定位、计算与预算由 Go 实现。不要用关键词改写问题、固定法条排名、补写法律结论或删除模型已核实的段落。
- 从日志按 run_id 关联 consultation validation 和 consultation result。按 phase、validation_rule 查看复核原因，用 evidence_gap_count 统计终态缺口。不要记录用户原文或草稿。

## 回归

在仓库根目录运行 go test ./... 和 go vet ./...。TestMixedContractWithClarification 使用模拟模型检查混合草稿重答与记忆追问。配置真实模型后，可设置 LAWQUERY_FOLLOWUP_PROBE=1 并运行 go test -tags live ./internal/logic/consultation -run TestLiveSemanticContrast -count=1 检查语义对照。该测试会调用模型服务。

完整多轮、程序对照及真实危险测试见[六轮回归](../../../../docs/superpowers/specs/2026-12-14-agent-feedback.md)。
