# LawQuery

LawQuery 面向中国大陆法律检索与咨询。已收录领域及验证范围见[知识库说明](data/corpus/README.md)。Go 单体嵌入原生 HTML、CSS 和 JavaScript。打开首页即可开始匿名咨询、查询已审核的法条原文、停止生成或重新开始对话。接口见 [OpenAPI](api/openapi.yaml)。

## 检索与官方网页

咨询采用快照内的中文 BM25、向量检索和加权 RRF 融合。查原文仍按法规名、条号和日期精确查询。领域覆盖、工具边界与验收方法见[第二阶段说明](docs/superpowers/plans/2026-12-12-stage2-retrieval.md)。

默认允许 web_search 实时核对预设的官方页面。设置 LAWQUERY_WEB_SEARCH=off 关闭。可选 BRAVE_SEARCH_API_KEY 用来扩展政府网站链接搜索，密钥只注入后端环境。前端把联网参考和审核依据分开展示。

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
