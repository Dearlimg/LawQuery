# M2 住房租赁语料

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
go run ./cmd/lawqueryctl corpus validate --file data/corpus/rental.jsonl --verified-on 2026-12-10
go run ./cmd/lawqueryctl corpus import --file data/corpus/rental.jsonl --verified-on 2026-12-10 --reviewer reviewer-id
go run ./cmd/lawqueryctl corpus publish --release RELEASE_ID --expect-active 0
```

校验报告列出无效记录的行号和原因。导入报告包含快照编号、片段数和清单摘要。相同文件、核验日和嵌入配置对应同一批次。中断后重跑同一命令可继续构建。发布命令在切换前核对两库清单及撤回状态。已有活动快照时，将它的编号传给 `--expect-active`。用 `corpus rollback --release OLD_ID --expect-active CURRENT_ID` 恢复仍通过审核的历史快照。
