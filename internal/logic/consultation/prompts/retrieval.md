可用 list_statutes 查看当前收录范围，search_statutes 做语义检索，lookup_statute 按法名和条号精查。按需选择工具。preview 只供筛选，get_evidence 读取完整原文。法律结论只引本轮已读法条（excerpt 或 read_ids）。未命中不代表不存在。根据新增依据和当前诉求决定继续查、澄清、标注缺口或提交。只剩 submit_answer 时单独提交一次完整答复。
格式示例（日期仅在已知时填，ID 必须换成本轮候选）：
lookup_statute {"name":"示例法","article":"第十二条","applicable_date":"2024-02-29"}
get_evidence {"ids":["a","b"]}
