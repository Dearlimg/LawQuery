# 生产语料向量化导入方案（2026-12-12）

## 1. 背景

线上 `pgvector` 只有 `release 1`（核验日 2026-12-10）的 19 条 rental 向量。用户以「公司一直拖着不发工资怎么办」实测，召回的是《民法典》第 579、577 条（合同/租金），不是劳动法条文。

结论先行：**在线检索链路本身是 Agentic RAG，但知识库严重滞后**——本地 `data/corpus/mainland.jsonl`（14 份文档 / 46 片段，覆盖劳动、租赁、人身伤害、一般合同）从未在生产执行 `import + publish`，所以不是「查不到」，是没导进去过。

## 2. 现状

| 项 | 实际状态 |
| --- | --- |
| 在线是否读 `mainland.jsonl` | ❌ 不读。该文件仅作离线 ETL 输入，运行时零引用 |
| 线上 active release | `1`（`verified_through=2026-12-10`） |
| PG 向量 | 19 条，全部 rental |
| Embedding | ✅ 已配置，DashScope `text-embedding-v4`，1024 维 |
| 线上容器自带 CLI | ⚠️ 12-10 镜像旧版，不认识 `a8ba4dd` 新增的 `article_topics` |
| Pod 文件系统 | 根 FS 只读，仅 `/dev/shm` 可写（64MB tmpfs） |

## 3. 目标

把 `mainland.jsonl` 的 14 份文档 / 46 个片段完整导入生产 MySQL + PostgreSQL 并完成向量化，切换活动快照，使得欠薪类问题由向量语义召回劳动法条文；保留旧快照以支持一键回滚。

## 4. 差值

| 维度 | 变更前 | 变更后 |
| --- | --- | --- |
| 活动快照 | release 1，19 片段 | release 2，46 片段 |
| 主题覆盖 | rental 19 | labor 17 / rental 15 / injury 10 / contract 4 |
| 欠薪问题 Top1 | 民法典 579（错配） | 劳动争议调解仲裁法第 9 条（距离 0.424） |
| 回滚能力 | — | release 1 原样保留 |

## 5. 方案

### 5.1 为什么不能用容器自带 CLI

`a8ba4dd` 给 `sourceRecord` 增加了 `article_topics` 字段，并启用严格解码（`DisallowUnknownFields`）。旧版 CLI 校验时 14 条中失败 2 条——恰好是民法典与劳动合同法，也就是劳动语料核心。因此必须用最新源码交叉编译 CLI 带入 Pod：

```sh
GOOS=linux GOARCH=amd64 CGO_ENABLED=0 \
  go build -o lawqueryctl-new ./cmd/lawqueryctl
```

### 5.2 传输方式（Windows 环境坑）

- ❌ `ssh ... < binary`：SSH stdin 管道会把大二进制截断到 64KB，导致段错误（实测退出码 139）。
- ✅ `scp` 到 natvps，再 `kubectl cp` 到 Pod。
- ⚠️ `kubectl cp` 不接受 `pod/xxx` 前缀（那是 `exec` 的语法），必须用裸 Pod 名。

```sh
scp lawqueryctl-new natvps:/tmp/lawqueryctl-new
ssh natvps 'kubectl -n apps cp /tmp/lawqueryctl-new <pod>:/dev/shm/lawqueryctl-new'
```

### 5.3 执行步骤

全部在 Pod 的 `/dev/shm` 内完成，用后即删。

```sh
# 0. 记录当前活动快照（回滚要用）
kubectl -n apps exec <pod> -- \
  /usr/local/bin/lawqueryctl corpus query --name 住房租赁条例 --article 第十条 --on 2025-09-15
# 输出 release_id: 1

# 1. 离线校验，不写库
kubectl -n apps exec <pod> -- \
  /dev/shm/lawqueryctl-new corpus validate \
  --file /dev/shm/mainland.jsonl --verified-on 2026-12-11
# 期望 {"documents":14,"passages":46,"problems":[]}

# 2. 导入 + 向量化（46 次 embedding 调用）
kubectl -n apps exec <pod> -- \
  /dev/shm/lawqueryctl-new corpus import \
  --file /dev/shm/mainland.jsonl --verified-on 2026-12-11 --reviewer gaojiayuan
# 输出 release_id: 2

# 3. 切换活动快照
kubectl -n apps exec <pod> -- \
  /dev/shm/lawqueryctl-new corpus publish --release 2 --expect-active 1
```

### 5.4 幂等与并发

`Publisher.stage` 用 `ingest_batches(input_sha256, parser_config_sha256)` 唯一键定位批次：相同文件 + 核验日 + 嵌入配置重复执行会返回同一 `release_id` 并跳过重建；嵌入中断后重跑同一命令续跑。`publish` 用 `expect-active` 做乐观锁，防止并发切换覆盖他人发布。

### 5.5 验收

```sh
kubectl -n apps exec <pod> -- \
  /dev/shm/lawqueryctl-new corpus query \
  --query "公司一直拖着不发工资怎么办" --vector-only --max-distance 2
```

`--vector-only` 关闭 MySQL 关键词兜底，因此返回即证明向量检索真实参与。通过标准：Top5 全部为劳动法相关条文，且 `vector_distance` 非空。

### 5.6 回滚

```sh
kubectl -n apps exec <pod> -- \
  /usr/local/bin/lawqueryctl corpus rollback --release 1 --expect-active 2
```

旧 CLI 虽不认 `article_topics`，但 `rollback` 只操作 `active_corpus_release` 指针并校验 PG 清单，不受影响。

## 6. 本次执行记录（2026-12-12 已完成）

| 检查项 | 结果 |
| --- | --- |
| 离线校验 | ✅ 14 文档 / 46 片段 / 0 问题 |
| 导入 | ✅ release 2，manifest `b317269d82d368926df62a59c58ea0f1f245e6287922c63a615df98eacf4fd49` |
| 发布 | ✅ active 1 → 2 |
| PG `passage_vectors` | release 1 = 19 条保留；release 2 = 46 条，`sealed_at` 非空 |
| 主题分布 | labor 17 / rental 15 / injury 10 / contract 4 |

欠薪问题纯向量召回：

| 命中条文 | 距离 |
| --- | ---: |
| 劳动争议调解仲裁法 第9条 | 0.424 |
| 劳动合同法 第30条 | 0.438 |
| 劳动合同法 第85条 | 0.444 |
| 劳动争议调解仲裁法 第27条 | 0.505 |
| 工资支付暂行规定 第9条 | 0.527 |

现场已清理：Pod `/dev/shm`、natvps `/tmp`、本地临时编译产物全部删除。未修改任何业务代码，未创建测试账号。

## 7. 风险与遗留

| 优先级 | 项 | 说明 |
| --- | --- | --- |
| 🟠 P1 | 线上服务镜像仍是旧版 | `topics.go`（主题路由）为 `a8ba4dd` 新增，旧服务无主题路由。但 `topic_key` 已按新版写入，CLI 实测召回正常；建议重建部署镜像到 `a8ba4dd` |
| 🔴 P0 | 静默降级未修 | `repository.go:159-165` 在非诊断模式丢弃 `searchErr`，embedding 超时 / profile 不符 / unsealed 会静默落到 MySQL LIKE，无 degraded 信号 |
| 🟠 P1 | 缺少可观测性 | 单次咨询的检索词、是否降级、召回距离无法追溯 |
| 🟡 P2 | 发布流程手工 | 建议把 validate → import → publish 纳入部署脚本，并以语料哈希作为触发条件 |

## 8. 配套 CI 修复（同日）

`release.yml` 的 deploy job 把源码打包传往 natvps 时只列了 `deploy cmd internal pkg migrations go.mod go.sum`，漏了 `data/`。`a8ba4dd` 新增的 `TestEvaluationEvidence` 会读 `data/corpus` 与 `data/eval`，导致远端 `go test ./...` 失败（本地正常）。

修复：在 tar 列表中补 `data`（目录仅 76K）。已用模拟远端打包环境验证测试通过。
