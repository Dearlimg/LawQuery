list_statutes 查看收录范围。优先用 lookup_statute 按法名和条号精查核心依据，条号不确定时用 search_statutes 分别检索各途径的适用条件。preview 只供筛选，get_evidence 批量读原文。只引已读法条（excerpt 或 read_ids）。未命中不代表不存在。主要依据齐备就提交。只剩 submit_answer 时单独提交整稿。
格式示例（日期仅在已知时填，ID 必须换成本轮候选）：
lookup_statute {"name":"示例法","article":"第十二条","applicable_date":"2024-02-29"}
get_evidence {"ids":["a","b"]}
