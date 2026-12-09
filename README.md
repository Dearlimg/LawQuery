# LawQuery

LawQuery 面向中国大陆劳动争议和民事合同纠纷。当前 M1 服务提供存活和就绪探针，模型工具循环通过 CLI 验证。咨询、取消、会话和引用见 [OpenAPI 草案](api/openapi.yaml)。

## 本地启动

需要 Go 1.26，以及支持 Linux 容器的 Docker Engine 和 Compose 插件。可将 [本地环境模板](.env.example) 复制为 `.env`。Compose 默认使用仅供本地开发的账号和密码，向本机开放应用端口。

```sh
docker compose up -d --build
curl -fsS http://127.0.0.1:8080/health/live
curl -fsS http://127.0.0.1:8080/health/ready
go test ./...
go vet ./...
```

MySQL 8.4、PostgreSQL 17 + pgvector 就绪后，Compose 先运行 `lawqueryctl migrate up`，然后启动 Web。迁移可重跑，MySQL 与 PostgreSQL 独立记录版本。就绪接口对 MySQL 和 Redis 故障返回 `503`，仅 PostgreSQL 故障时返回 `200` 和 `degraded`。停止本地服务用 `docker compose down`，数据保存在命名卷。

将 `DEEPSEEK_API_KEY` 注入当前进程，即可运行模型验证。

```sh
go run ./cmd/lawqueryctl model smoke
```

该命令使用合成输入，检查 DeepSeek 工具调用、结果回填和终止工具，产生少量模型调用。若凭证通过 Compose 的 `.env` 注入，也可用 `docker compose run --rm --no-deps --entrypoint /usr/local/bin/lawqueryctl app model smoke`。嵌入密钥为后续向量工作预留。

## 分支与发布

`master` 保存发布线，`develop` 汇总开发，功能从 `develop` 创建 `feature/*`。集成后从 `develop` 建立 `release/*`，验收后合入 `master` 并回合 `develop`。提交使用 `feat:`、`fix:`、`chore:` 等前缀。

GitHub Actions 在推送及 PR 执行 Go 测试、静态检查和 Compose 冒烟。正式发布从 `master` 手动启动，经 SSH 隧道推送镜像到集群现有仓库，随后按镜像摘要执行 k3s 迁移与滚动更新。首次配置及回滚见 [k3s 部署说明](deploy/README.md)。
