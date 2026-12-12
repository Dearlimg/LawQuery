# 审核语料与快照

2026-12-12 生产快照 3 使用 [扩充语料](candidates/mainland-expanded.jsonl)，共 14 份来源版本、1431 个片段。见[全国目录、三法复核和检索实测](../catalog/README.md)。下文旧版命令用于回归。

快照 2 使用 [mainland.jsonl](mainland.jsonl)，共 14 份来源版本、46 个片段。发布前由审核人逐条核对来源、效力区间和节选。快照按整批切换，旧版 [rental.jsonl](rental.jsonl) 用于租赁回归。每份文件可独立导入。

| 主题 | 主要来源和范围 |
| --- | --- |
| 劳动争议 | 劳动合同法第 30、38、46、47、85 条，劳动争议调解仲裁法第 5、6、9、21、24、27、28 条，劳动保障监察条例第 13 条及实施规定第 13、14 条，工资支付暂行规定第 9 条，劳动人事争议仲裁办案规则第 29 条 |
| 人身伤害 | 劳动合同法第 88 条，民法典第 1002–1004、1179 条，刑法第 234 条，公安机关办理伤害案件规定第 10、18 条，治安管理处罚法 2012 年修正版第 43 条和 2026 年起施行的修订版第 51 条 |
| 合同与租赁 | 下表所列租赁样本。民法典第 509、510、577、579 条单独标为一般合同 |

`article_topics` 按标准化条号覆盖文档默认主题。检索在向量排序前限定主题，MySQL 复核与词面回退使用相同范围。按名称和条号查原文独立执行。仲裁申请书的身份证件号码要求无法确定各地窗口的原件、复印件和份数要求。

首版劳动争议和民事合同的拟收录资料见[官方来源清单](source-inventory.md)。

[`rental.jsonl`](rental.jsonl) 收录截至 2026-12-10 核对的四份官方来源节选，覆盖退租后押金返还、正常使用损耗、押金扣减和纠纷解决。文件采用 UTF-8 编码，每行对应一个来源的一个版本。`body` 中的换行标记条文或段落边界，法条从条号起录入。

| 资料 | 收录范围 | 来源 |
| --- | --- | --- |
| 住房租赁条例 | 第二、八、十、十二、三十五、四十九、五十条。国务院令第 812 号于 2025-07-16 公布，2025-09-15 施行。第二条限定为城镇国有土地上的住房租赁活动及监督管理，第十条规定押金约定和扣减，第三十五条列明纠纷解决途径。 | [司法部国家行政法规库](https://xzfg.moj.gov.cn/front/law/detail?LawID=1774) |
| 中华人民共和国民法典 | 第五百零九、五百一十、五百七十七、五百七十九、七百零四、七百一十至七百一十三、七百三十三条。2020-05-28 公布，2021-01-01 施行。 | [最高人民法院刊载全文](https://www.court.gov.cn/zixun/xiangqing/233181.html) · [主席令核对](https://www.beijing.gov.cn/zhengce/zhengcefagui/202006/t20200602_1913330.html) |
| 学法典读案例答问题 | 2022-07-14 刊载的案例中，法院判决退还押金并负担维修费用。语料节选裁判结果，用于类案参考。 | [最高人民法院](https://www.court.gov.cn/zixun/xiangqing/365881.html) |
| 住房租赁条例答记者问 | 2025-07-21 发布。节选两部门对合同约定押金以及扣减押金的政策解读。 | [住房和城乡建设部](https://www.mohurd.gov.cn/xinwen/gzdt/art/2025/art_d313fb1e35bb4b4d8aa7f983fcf4ebdb.html) |

## 导入与发布

将目标 MySQL、PostgreSQL 和百炼凭证注入进程环境，先执行双库迁移。审核人在核对资料范围、原文和效力日期后填写自己的标识。

```sh
go run ./cmd/lawqueryctl migrate up
go run ./cmd/lawqueryctl corpus validate --file data/corpus/mainland.jsonl --verified-on 2026-12-11
go run ./cmd/lawqueryctl corpus import --file data/corpus/mainland.jsonl --verified-on 2026-12-11 --reviewer reviewer-id
go run ./cmd/lawqueryctl corpus publish --release RELEASE_ID --expect-active CURRENT_ID
```

校验报告列出无效记录的行号和原因。导入报告包含快照编号、片段数和清单摘要。相同文件、核验日和嵌入配置对应同一批次。中断后重跑同一命令可继续构建。发布命令在切换前核对两库清单及撤回状态。已有活动快照时，将它的编号传给 `--expect-active`。用 `corpus rollback --release OLD_ID --expect-active CURRENT_ID` 恢复仍通过审核的历史快照。

## 检索与验收

[独立评测集 v1](../eval/consultation-v1.jsonl) 含劳动争议和民事合同各 15 题，另有事实缺失、版本或地区待核实、缺依据、范围外各 5 题。只把 `question` 提交给模型，其他字段供评分。`evidence` 格式为 `来源键@版本#条号`，对应完整条文片段。`TestEvaluationEvidence` 检查数量、片段和适用日期。模型回答、引用充分性和性能需在冻结的实际环境中评测，调参使用独立开发题。

法规按条切分。向量输入附加资料名称、条号和效力日期，再接原文。引用展示使用 MySQL 中核验过的原文字节范围。资料快照绑定嵌入端点、模型和维度。变更这些配置时重新导入并发布快照。

```sh
go run ./cmd/lawqueryctl corpus query --name 住房租赁条例 --article 第十条 --on 2025-09-15
go run ./cmd/lawqueryctl corpus query --query "房东不归还押金怎么办"
go run ./cmd/lawqueryctl corpus query --query "公司拖欠工资怎么办" --vector-only --max-distance 2
```

诊断模式 `--vector-only` 只输出通过审核校验的前五条向量结果及距离，缺少匹配的嵌入服务时返回错误。`vector_elapsed_ms` 包含查询嵌入和双库检索，排除启动和生成答复。用独立开发集在同一快照和模型上对比不同距离下的 Recall@5、误召回及 P95。线上默认距离 0.75，待真实嵌入标定。

| 验收条件 | 预期结果 |
| --- | --- |
| 用 2025-09-14 和 2025-09-15 查询《住房租赁条例》第十条 | 前一日无命中，施行日返回原文。两次均不调用模型或嵌入服务 |
| 咨询「房东不归还押金怎么办」 | 能从同一快照召回押金条文。补齐租赁地点、行为时间、合同约定和扣款理由后核对引用。信息不足时允许追问 |
| 结果含案例或官方问答 | 页面标清类型。个案结论至少引用一条本轮读过的审核法条 |
| 嵌入服务或向量库不可用 | 保留 MySQL 法条词面检索和按条号查询。无核验依据时返回依据不足 |

默认使用 1024 维向量及精确余弦排序。当前租赁小样本还未校准召回阈值。双库集成回归使用两套一次性 `lawquery_m2_test` 数据库，在设置 `LAWQUERY_M2_INTEGRATION=1` 后运行 `go test ./internal/dao/corpus -run TestM2RentalIntegration -count=1 -v`。用例以确定性嵌入和替身对话模型覆盖重复导入、发布与回滚、施行日边界、已撤回版本和 HTTP 引用回传。另设 `LAWQUERY_BROWSER_PACKAGE` 为本机 Playwright 包路径，可验证两条页面路径都能展开同一条官方引文。默认启动 Edge，也可通过 `LAWQUERY_BROWSER_EXECUTABLE` 指定 Chromium。
