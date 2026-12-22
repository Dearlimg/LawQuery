# LawQuery

LawQuery 面向中国大陆法律检索与咨询。已收录领域及验证范围见[知识库说明](data/corpus/README.md)。Go 单体嵌入原生 HTML、CSS 和 JavaScript。打开首页即可开始匿名咨询、查询已审核的法条原文、停止生成或重新开始对话。接口见 [OpenAPI](api/openapi.yaml)。

## 检索与官方网页

咨询采用快照内的中文 BM25、向量检索和加权 RRF 融合。查原文仍按法规名、条号和日期精确查询。领域覆盖、工具边界与验收方法见[第二阶段说明](docs/superpowers/plans/2026-12-12-stage2-retrieval.md)。

可选精排默认关闭。完成 MySQL 第 4 版迁移后设置 `RERANK_ENABLED=true`，默认使用千问 qwen3-rerank。超时、配额不足或响应无效时沿用原融合结果。密钥、用量与实测数据见[第三阶段消融实验](docs/superpowers/plans/2026-12-13-stage3-rerank.md)。

默认开启联网。Agent 自拟匿名检索词，`web_search` 可直接检索[最高人民法院](https://www.court.gov.cn/)和[中国政府网政策文件库](https://www.gov.cn/zhengce/zhengceku/)。后端配置 `BRAVE_SEARCH_API_KEY` 后可选跨政府网站搜索。设置 `LAWQUERY_WEB_SEARCH=off` 关闭联网。自由检索词会发送给所选站点，提交前会检查常见电话、邮箱和身份证号，不能保证识别所有身份信息。服务端不保存检索词。

`search_cases` 对已发布快照中的案例单独检索。开启联网时也匹配随程序发布的[法院案例线索](internal/dao/corpus/case-links.jsonl)。线索只提供标题和来源，须经 `open_page` 阅读。工具只接受本轮候选编号，按需定位短语或续读。每轮最多搜索 4 次、打开 5 页，缓存续读不占打开次数。官网和案例作为参考单独核对，仅法条可支持本案法律结论。动态页面、重定向和 PDF 可能无法读取。

如需将候选案例摘要纳入离线审核，可运行 `py -3 data/catalog/assemble.py tmp/candidate.jsonl --with-cases` 并按[语料发布流程](data/corpus/README.md)核验。构建不会修改线上快照。

## 长期记忆

登录后，在提问下方选择「加入记忆」或「查看记忆建议」。例如输入“以后请先给结论，再列步骤。房东不退押金怎么办？”后，只摘取第一句，选择「账号偏好 · 结构」，预览并确认。重新登录或新建咨询后，服务端会按账号读取该偏好。押金等事项事实默认只在原会话使用。

侧栏「长期记忆」可查看、修改和删除。删除来源会话会同时清除由它保存的偏好和事项记忆。单独删记忆会保留对话记录。设计取舍、使用限制和测试见[账号记忆设计](docs/superpowers/specs/2026-12-14-account-memory.md)。

## 多轮咨询与调用预算

工作区展示最近 12 轮。每个会话另存最多 24 条脱敏用户原话与可选的模型笔记。摘要溢出时保留首条和最近不同的记录。按消息编号与近期窗口去重，最多 30 条原话进入索引，最近 6 组问答按预算成组保留，包括拒答。模型决定当前指代、事实更正和话题切换。笔记只供参考，不能证明事实，历史回复不能替代本轮法条。之前已从摘要和近期窗口同时消失的内容不会自动补回。

单轮默认最多 20 次模型调用、32 次工具调用、128,000 个累计 token，单次输出最多 2,048 个 token，共享 45 秒超时。配置见 [.env.example](.env.example)。草稿为独立复核预留一次模型调用、一次工具调用和最多 12,000 个 token。旧检索结果可压缩为来源索引，未完整送达的条文不能引用。漏核或引文无效时，剩余额度允许才补核一次。主 Agent 可以用 `review_answer` 预审，也可直接 `submit_answer`。驳回意见回到原工具循环，Agent 自行补查、澄清或按原事项编号重写完整答复。预审通过的原稿可复用核验结果。前端按提交顺序展示全部段落和引用。工具参数错误最多自纠两轮。验证方法见[咨询扩展与实测](docs/superpowers/specs/2026-12-15-agent-extensions.md)。

设计参考 [Codex 的上下文压缩](https://openai.com/index/unrolling-the-codex-agent-loop/)和 [Claude Code 的工具循环与上下文管理](https://code.claude.com/docs/en/how-claude-code-works)。这里采用本地规则挑选用户原话，不额外调用模型生成会话摘要。

## 本地启动

需要 Go 1.26，以及支持 Linux 容器的 Docker Engine 和 Compose 插件。可将 [本地环境模板](.env.example) 复制为 `.env`。Compose 默认使用仅供本地开发的账号和密码，向本机开放应用端口。

```sh
docker compose up -d --build
curl -fsS http://127.0.0.1:8080/health/live
curl -fsS http://127.0.0.1:8080/health/ready
go test ./...
go vet ./...
```

服务启动后访问 `http://127.0.0.1:8080/`。MySQL 8.4、PostgreSQL 17 + pgvector 就绪后，Compose 先运行 `lawqueryctl migrate up`，再启动 Web。迁移可重跑，两库独立记录版本。停止本地服务用 `docker compose down`，数据保存在命名卷。

问答从 `DEEPSEEK_API_KEY` 读取凭证。查原文直接访问 MySQL，查询结果取决于已发布的审核语料。迁移创建表后，可用 `lawqueryctl corpus` 导入和发布首批租赁样本。匿名会话暂存在当前进程，空闲过期或重启后会清空。 [语料与发布说明](data/corpus/README.md) · [本地配置](.env.example)

JSON API 统一返回 `code`、`message`、`data` 和 `request_id`。就绪探针对 MySQL 或 Redis 故障返回 HTTP `503`，仅 PostgreSQL 故障返回 HTTP `200` 和 `degraded`。

将 `DEEPSEEK_API_KEY` 注入当前进程，即可运行模型验证。

```sh
go run ./cmd/lawqueryctl model smoke
```

该命令使用合成输入，检查 DeepSeek 工具调用、结果回填和终止工具，产生少量模型调用。若凭证通过 Compose 的 `.env` 注入，也可用 `docker compose run --rm --no-deps --entrypoint /usr/local/bin/lawqueryctl app model smoke`。嵌入密钥为后续向量工作预留。

## 开发与发布

日常开发直接提交到 `master`。提交标题继续使用 `feat:`、`fix:`、`chore:` 等前缀。项目上下文和已复现的 bad case 见 [AGENTS.md](AGENTS.md)。

推送 `master` 会触发 Go 测试、静态检查和 Compose 冒烟。正式发布在 `master` 手动启动，经 SSH 隧道推送镜像到集群现有仓库，随后按镜像摘要执行 k3s 迁移与滚动更新。首次配置及回滚见 [k3s 部署说明](deploy/README.md)。
