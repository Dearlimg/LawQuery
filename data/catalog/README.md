# 全国规范目录与首批审核记录

2026-12-12，LawQuery 生产快照 3。目录只供选材和核对版本，不能作为模型引用原文。正式导入文件为 [mainland-expanded.jsonl](../corpus/candidates/mainland-expanded.jsonl)。旧 mainland.jsonl 留作快照 2 回归。

## 目录口径

[全国目录](national-2026-12-12.jsonl) 以[国家法律法规数据库](https://flk.npc.gov.cn/)公开检索结果的版本标识 bbbs 去重。筛选全国性分类和有效、尚未生效两种状态，共 1531 个唯一 ID，其中 1519 个标为有效，12 个尚未生效。按版本计数，同名多版保留，不能按标题去重或将总数解释为现行法律数量。地方项目未列入。

| 官方分类 | 版本数 |
|---|---:|
| 宪法（含修正案及不同文本） | 7 |
| 法律 | 310 |
| 法律解释 | 25 |
| 修正案 | 12 |
| 行政法规 | 609 |
| 监察法规 | 2 |
| 司法解释 | 564 |
| 有关法律问题和重大问题的决定（部分） | 2 |

- directory 关联[截至 8 月 28 日的部门分类目录](https://www.samr.gov.cn/fgs/sjdt/art/2026/art_93a4fbac2ce14ab6baab60b0cd452ef4.html)，补充[11 月 6 日主席令](https://www.ccdi.gov.cn/toutiaon/202611/t20261106_521107.html)和[十五部法律修改决定](https://legalinfo.moj.gov.cn/zhfxfzzx/fzzxyw/202611/t20261108_541570.html)。嵌套目录按法律名称关联，不能代替顶层版本日期。
- moj 保留[司法部国家行政法规库](https://xzfg.moj.gov.cn/search2.html) 61 页、603 个唯一链接。按标题关联。仅在发布日期相等且主库缺施行日时补日期，date_source 记录来源。review 标记 17 个公布日或版本不一致、9 个缺施行日、4 个未匹配。需人工核对后进入正文采集。其他条目也只代表目录收录。
- 采集时点各站不同。更新需比较版本 ID、同名版本和失效状态，新发布和废止决定需独立核实。没有把条目从本次清单中消失直接认定为废止。

## 三法复核

按候选文件的来源及下表另一份官方全文交叉校验。verify.py 逐条比较条号与完整正文，忽略空白及冒号、分号、逗号宽度，剔除编章节标题。三份比对页面原始字节摘要保存在脚本中。再对国家法律法规数据库的标题、机关、公布日、施行日与状态进行核对。来源链接及第一次提取的哈希见[建设计划](../../docs/superpowers/plans/2026-12-12-general-law-kb.md)。

| 文本 | 比对来源 | 公布日 | 本版本施行日 | 通过条数 |
|---|---|---|---|---:|
| 民法典 | [市场监管总局](https://www.samr.gov.cn/zw/zfxxgk/fdzdgknr/bgt/art/2023/art_60fb3863b7364b759123a42d1df568ca.html) | 2020-05-28 | 2021-01-01 | 1260 |
| 劳动合同法 | [国家税务总局](https://fgk.chinatax.gov.cn/zcfgk/c100009/c5193025/content.html) | 2012-12-28 | 2013-07-01 | 98 |
| 劳动争议调解仲裁法 | [中国就业网](https://chinajob.mohrss.gov.cn/h5/c/2022-07-15/356212.shtml) | 2007-12-29 | 2008-05-01 | 54 |

劳动合同法第九十八条载明原法施行日，修正版按[修改决定](https://policy.mofcom.gov.cn/claw/clawContent.shtml?id=4261)确定。此次为自动比对与版本复核，没有法律专业人员签审。其余 11 份版本沿用原样，不在本次逐条比对范围。整批导入统一填 2026-12-12，原 11 份仍应参考此前审核记录。

## 生产运行

使用现有部署内 lawqueryctl，经标准输入导入，reviewer 为 codex-cross-source。14 个版本，1431 个片段，双库 manifest 为 16243759795330e0dad476b5071f1a719181e4d70ad10ded03acf894deb60e24。生产 text-embedding-v4 共 1431 个 1024 维向量，范数约 0.99999985 至 1.00000016。模型配置摘要和清单摘要分别在 MySQL 与 PG 相符。完成切换 2 → 3、回滚 3 → 2、查旧条文和恢复 2 → 3，最后活动版本为 3。旧版 1、2 保留。临时双库只运行过旧版 46 段基线，已清理。

[25 道开发题](../eval/retrieval-expanded.jsonl) 的[逐题结果](../eval/retrieval-release-3.jsonl)使用 on=2026-12-11。精确查条并与本地 UTF-8 正文字节切片核对 25/25。向量诊断用 --vector-only --max-distance 2，最多 5 个结果，以精确条文 ID 判定。Top 1 命中 21/25，Top 3 为 24/25，Top 5 为 25/25，目标最大距离 0.406，均在默认阈值 0.75 内。按最近秩法检索 P95 为 369 ms，含查询向量化及双库核验，不含 SSH 与生成。第 18 题高空抛物目标排第五，后续混合检索重点回归。单次开发题成绩不能推断咨询正确率或盲测表现。

## 复验

从仓库根目录执行。采集需要 Python 3.10+ 和 beautifulsoup4（本次 4.15.0）。collect.py 在指定目录复用已下载页面，新的抓取使用空目录。原站有动态内容，build.py 核对冻结目录数量和哈希，有变化时拒绝覆盖，需新建日期版本。原始抓取缓存未提交。部分站点本地连接失败，本次通过集群网络读取公开页面。评测脚本只读查询，执行会调用付费查询向量接口。

~~~powershell
py -X utf8 data/catalog/collect.py tmp/catalog-1212
py -X utf8 data/catalog/build.py tmp/catalog-1212
py -X utf8 data/catalog/verify.py tmp/catalog-1212
go run ./cmd/lawqueryctl corpus validate --file data/corpus/candidates/mainland-expanded.jsonl --verified-on 2026-12-12
py -X utf8 data/eval/check_retrieval.py aliyun 3
~~~

## 2026-12-15 离线扩充

[增量候选](../corpus/candidates/extension-2026-12-15.jsonl) 含 6 个版本、359 条。按类型、法源键、版本覆盖底稿中的 2 个节选版本，增加 4 个版本，合计 18 个版本、1,788 条。不要把增量文件单独发布为全量快照。

| 法源 | 收录条数 | 选材说明 |
|---|---:|---|
| [治安管理处罚法](https://www.szns.gov.cn/nsnsgafj/gkmlpt/content/12/12854/post_12854926.html) | 144 | 2025 年修订本，按条与[北京交管](https://jtgl.beijing.gov.cn/jgj/jgxx/flfg/fl/744006073/index.html)和[运城公安](https://xxgk.yczf.gov.cn/xzf/ycgaj/fdzdgknr/fgwj_41994/202601/t20260105_2305142.shtml)文本交叉核对。第 11、53 条存在转载差异，保留深圳文本。 |
| [工伤保险条例](https://fgk.chinatax.gov.cn/zcfgk/c100010/c5194427/content.html) | 67 | 2010 年修订本 |
| [反家庭暴力法](https://www.spp.gov.cn/zdgz/201512/t20151228_109929.shtml) | 38 | 2015 年公布 |
| [劳动保障监察条例](https://guangdong.chinatax.gov.cn/gdsw/zjfg/2026-05/26/content_daac28e31053441c81cb0790fdf65f70.shtml) | 36 | 2004 年公布 |
| [劳动争议司法解释（一）](https://www.court.gov.cn/zixun/xiangqing/282121.html) | 53 | [解释（二）第 21 条](https://www.court.gov.cn/zixun/xiangqing/472691.html)废止了第 32 条第 1 款。当前按整条索引，本批跳过整个第 32 条，因而也缺少第 2 款。 |
| [劳动争议司法解释（二）](https://www.court.gov.cn/zixun/xiangqing/472691.html) | 21 | 2025 年公布 |

在仓库根运行以下命令，目标文件须为新路径。

```powershell
py -3 data/catalog/assemble.py tmp/candidate-20261215.jsonl
go run ./cmd/lawqueryctl corpus validate --file tmp/candidate-20261215.jsonl --verified-on 2026-12-15
go test ./internal/dao/corpus -run TestExtensionArticles
```

组装会检查全国目录中的标题、公布日、生效日、发布机关和重复版本。测试另查条号连续性和已知缺口。发布前还要审核正文、比对效力、生成向量、测试检索与回滚。上述命令不会更改数据库或切换在线快照。
