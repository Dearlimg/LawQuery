# LawQuery 数据库、索引与缓存设计

对应[技术设计 v0.4](2026-12-09-lawquery-technical-design.md)第 4.5、5、6、7、8 节。适用 MySQL 8.4、PostgreSQL 17 + pgvector 和单实例 Redis 的首版部署。

## 1. 迁移与数据边界

| 存储 | 文件 | 用途 |
| --- | --- | --- |
| MySQL | [建表](../../../migrations/mysql/000001_init.up.sql) · [回退](../../../migrations/mysql/000001_init.down.sql) | 账户、会话、模型用量、原文、审核、快照和活动指针 |
| PostgreSQL | [建表](../../../migrations/postgres/000001_init.up.sql) · [回退](../../../migrations/postgres/000001_init.down.sql) | 可从 MySQL 已审核快照重建的向量与过滤字段 |
| Redis | 本文第 4 节 | 凭证、匿名上下文、并发控制、短时重放、记忆提议、限流和快速额度准入 |

使用 `golang-migrate` 分别配置 MySQL 与 PostgreSQL 的连接和迁移目录。先建空库，再执行 `migrate -path migrations/mysql -database "$MYSQL_MIGRATE_URL" up` 和 `migrate -path migrations/postgres -database "$POSTGRES_MIGRATE_URL" up`。MySQL 版本化文件含多条语句，迁移连接启用 `multiStatements=true`。应用连接统一使用 UTC。法条适用时点使用 `DATE`，按 `Asia/Shanghai` 解释用户的民用日期。PostgreSQL 服务需安装 pgvector 扩展文件，迁移角色可创建扩展，或由部署角色预先创建。初始回退会删除业务表及其数据，仅在空库验证或已完成备份且明确授权时使用。MySQL 的多条 DDL 独立提交，迁移中断后核对已创建对象与迁移版本再恢复。

| 数据 | 键和约束 | 写入规则 |
| --- | --- | --- |
| 账户和会话 | `users.username_key` 唯一。`conversations` 由 `(user_id, id)` 标识归属。消息、运行与记忆沿包含所有者的外键关联 | 用户名归一化后存 UTF-8 字节，显示名保留。密码字段存 Argon2id 编码串。提交终态时在同一事务检查会话修订号并写入脱敏消息。删除会话级联移除运行、消息及以其为来源的记忆 |
| 咨询运行 | `(user_id, idempotency_key_sha256)` 唯一，`request_sha256` 区分同键不同输入。终态有 HTTP 状态、响应及结束时间 | JSON 响应存可见结果、证据定位及必要运行摘要。用 `deadline_at` 标记失去执行者的运行。删除会话时同步写入删除标记，仅保留账户、幂等键摘要和过期时间 |
| 用量 | `call_id` 唯一，记录主体摘要、UTC 周期、计量类型、额度世代与预留或终态用量 | 全站用量从同周期和计量类型聚合，按主体分组得到个人额度。对话 Token 和嵌入调用分开结算，不保存咨询或模型原文 |
| 原文与快照 | 导入文件摘要和解析配置摘要唯一。每个快照对同一官方版本只选一个内部修订，别名也固定在快照中 | 正文、适用区间及原文定位按审核后的修订保存。撤回用 `withdrawn_at` 记录，后续快照及回滚排除已撤回资料。已开始的请求继续使用固定快照，对撤回资料的最终展示在原文复核时拦截 |
| 片段与向量 | `(release_id, passage_id)` 贯穿两库。MySQL 片段外键要求其文档版本已纳入相同快照。向量为 `VECTOR(1024)` | MySQL 保存冻结正文及 `[start_byte, end_byte)`。导入时核对 UTF-8 边界、字节范围和内容摘要。证据读取额外核对本轮签发的版本 ID。只有稳定的嵌入输入和完整配置摘要均相同才复用向量 |

业务数字 ID 使用有符号 `BIGINT`，两库可直接对齐。运行、记忆提议、模型调用和额度世代使用应用签发的 16 字节标识。SHA-256 摘要以 32 个原始字节存储。`topic_key` 为片段的主要检索主题，共用资料用 `general`，检索时将它和目标主题同时纳入。`source_locator` 保存条、款、项、页码或段号。在切分阶段显式标注 `article_key`，同一条的各款共用条号并按 `start_byte` 排序。

### 发布与回退事务

1. 导入器冻结 MySQL 候选快照的版本、别名和片段，核对法条有效期、审核状态、主题及公开来源。正式发布前检查同一法规同一时点是否出现冲突版本，并核对过渡规则。审核不明的记录留在导入报告。
2. 每批 PostgreSQL 写入先锁定对应 `vector_releases` 行，确认 `sealed_at` 为空。封存持同一行锁，按稳定的 `passage_id` 顺序核对数量与摘要。清单摘要覆盖片段 ID、版本、内容摘要和检索过滤字段。提交封存后，导入器拒绝继续写入该快照。
3. PostgreSQL 已封存且两库清单一致时，在 MySQL 标记快照 `ready`。发布事务读取 `active_corpus_release` 单例行并用 `FOR UPDATE` 加锁，复核预期旧版本、待发布版本状态和撤回清单，再切换指针。新一轮请求从 MySQL 读取活动指针一次，向量与证据查询使用固定的快照 ID。
4. 回退沿用指针事务。旧快照含当前已撤回内容时，基于有效记录构建新快照。索引不可用时，保留 MySQL 原文查询；恢复向量后先校验清单再启用。

## 2. MySQL 查询与索引

| 查询路径 | 使用的索引 | 查询要点 |
| --- | --- | --- |
| 由法规名定位条文 | `statute_aliases` 主键 `(release_id, alias_key, source_document_id)`，`ix_passage_article` | 规范化名称、条号与法域后查找。别名多义时列候选并澄清。正文读取可以按版本合并，避免为每一款重复传输正文 |
| 向量候选回查引用 | `release_passages` 主键 `(release_id, passage_id)`，`document_versions` 主键 | 一批候选回查并复核版本、撤回状态和片段范围。前端出处从审核记录组装 |
| 本人会话分页 | `ix_conversation_history (user_id, updated_at DESC, id DESC)` | 按 `(updated_at, id)` 游标翻页，消息落库时在事务中更新会话时间和修订号 |
| 本人消息与记忆 | `uq_message_source (user_id, conversation_id, id)`，`ix_memory_context` | 消息按 ID 游标翻页。当前事项记忆和账号偏好分别查，均带用户条件 |
| 幂等与失效恢复 | `uq_run_idempotency`，`ix_run_recovery (status, deadline_at)`，删除标记主键 | 幂等查找先比对账户与请求摘要。恢复批次仅扫描到期的 `running` 运行 |
| 额度重建 | `ix_usage_rebuild (period_start, metric, scope_sha256)`，`ix_usage_pending (status, reservation_deadline_at)` | 按周期、类型和主体重建计数，超期预留按结算策略关闭 |

精确条文查询使用半开区间，以下参数依次为锁定后的快照、规范化法规名、法域、条号、同一民用日期两次。应用先核对请求日期是否在快照核验覆盖内。历史地区、别名或过渡规则有歧义时返回澄清。

```sql
SELECT p.passage_id, p.document_version_id, p.start_byte, p.end_byte
FROM statute_aliases AS a
JOIN source_documents AS s ON s.id = a.source_document_id
JOIN release_passages AS p
  ON p.release_id = a.release_id AND p.source_document_id = a.source_document_id
JOIN document_versions AS v ON v.id = p.document_version_id
WHERE a.release_id = ? AND a.alias_key = ?
  AND s.document_type = 'statute' AND s.jurisdiction_code = ? AND p.article_key = ?
  AND v.review_status = 'approved' AND v.withdrawn_at IS NULL
  AND v.valid_from <= ? AND (v.valid_to IS NULL OR ? < v.valid_to)
ORDER BY p.source_document_id, p.document_version_id, p.start_byte;
```

## 3. pgvector 查询与索引

首版按快照、资料类型、法域、主题和效力日期过滤，再对匹配行做精确余弦排序。B-tree `ix_vector_filter` 支持等值前缀和 `valid_from` 范围。`valid_to` 作为剩余过滤条件。类案和 FAQ 使用各自的资料日期与范围规则，单独查询和设置候选数。只返回标识和距离，应用按快照成批回 MySQL 核验。

```sql
SELECT passage_id, document_version_id, embedding <=> $1::vector AS distance
FROM passage_vectors
WHERE release_id = $2 AND document_type = 'statute'
  AND jurisdiction_code = ANY($3::varchar[]) AND topic_key = ANY($4::varchar[])
  AND valid_from <= $5::date AND (valid_to IS NULL OR $5::date < valid_to)
ORDER BY distance, passage_id
LIMIT $6;
```

用带代表性的快照运行 MySQL `EXPLAIN ANALYZE` 和 PostgreSQL `EXPLAIN (ANALYZE, BUFFERS)`，记录扫描行数、排序耗时和 Top-K。小表可能选择全表扫描，批量导入后更新统计信息，再用正式规模比较。P1 混合检索在相同的时点与法域过滤下试验中文 ngram 和 RRF。只有精确向量检索成为瓶颈时，才评估 HNSW。评估必须对比精确结果及过滤后的召回量，因为近似索引可能先取近邻再过滤。[pgvector 过滤与近似索引](https://github.com/pgvector/pgvector#filtering)

## 4. Redis 键与有效期

用 `lq:v1:` 作为键前缀。应用从已校验的凭证推导主体，主体类型区分账号和访客。凭证使用高熵随机值，键中只放其摘要；主体、IP 和幂等键使用服务端 HMAC 摘要。咨询内容按脱敏策略处理。首版 Redis 使用独立内部实例和 `noeviction`，避免内存压力驱逐凭证、锁或账本计数。使用短期数据时关闭 Redis 持久化，重启后重新签发登录或访客凭证并重建额度。

| 键（省略前缀） | 类型与内容 | 有效期与失效 |
| --- | --- | --- |
| `login:<tokenDigest>` | Hash，用户 ID、签发时间和 CSRF 绑定信息 | 固定 24 小时。登录轮换旧凭证，退出删除 |
| `visitor:<tokenDigest>` | Hash，访客主体和创建时间 | 空闲 30 分钟、最长 2 小时。刷新时按绝对截止与空闲截止较早值设过期时间 |
| `anon:<subject>:<conversation>` | Hash，归属、修订号、脱敏的近期消息和摘要 | 不超过访客截止时间。清空时删除，后续使用新会话 ID |
| `lease:<subject>:<conversation>` | String，执行者随机令牌 | `SET NX PX`，覆盖 18 秒运行及收尾。释放脚本比较持有者后再删除，提交另查会话修订号 |
| `req:<subject>:<requestDigest>` | Hash，请求摘要、状态、运行和会话 ID、执行者、截止时间及可选短期终态 | 处理中覆盖运行与收尾，终态缓存 120 秒。匿名键不超过对应访客会话期限 |
| `proposal:<subject>:<proposalID>` | Hash，来源会话与消息、会话修订号、脱敏候选和类型 | 10 分钟。MySQL 确认事务提交后删除。同时支持通过已确认记录恢复重复确认结果 |
| `rate:<route>:<dimension>:<digest>:<bucket>` | String 计数，按路由、IP、账户或访客限制 | 时间桶计数和首次过期同脚本设置，拒绝时计算 `Retry-After`。窗口及配额随演示配置固定 |
| `quota:gate` | Hash，准入状态和当前世代 | 缺失即暂停新付费调用。由重建流程打开 |
| `quota:<epoch>:<period>:<metric>:<subject>`、`quota:<epoch>:<period>:<metric>:global` | String 计数，已结算加仍有效的预留量 | 周期结束后额外保留收尾时间，按首次预留的周期结算 |
| `quota:call:<epoch>:<callID>` | Hash，单次预留值、作用域、周期、计量与结算状态 | 至周期和收尾结束，重复结算不重复修改计数 |

首版每轮在 Go 内存复用只读工具结果，键包含快照、工具名、规范化参数以及争点、法域和时点等相关上下文。签发证据 ID 仍按本轮争点登记。跨用户共享缓存仅适用于公开原文等不可变资料，且只在测出重复读取瓶颈后加入。缓存键必须带快照、规范化条件和版本，命中后仍复核撤回状态。活动快照从 MySQL 读取，登录历史和确认记忆通过数据库验证归属后读取，模型生成答案只用于同请求重放。[Redis SET 与过期条件](https://redis.io/docs/latest/commands/set/)

### 幂等、取消与删除

- 用 Lua 原子处理 Redis 键的受理、前置取消和状态转换。同键不同内容冲突，处理中同键返回 `409`，短时终态重放不触发外部调用。重放前检查当前会话归属和存活状态。
- 登录请求以 MySQL 运行行为准。开始外部调用前先写入运行及截止时间。完成、取消和超期恢复均以 `status='running'` 条件更新；完成还须检查会话修订号，并在同一事务保存消息。Redis 未命中时按账号和幂等键回库核对；已丢失执行者且超过运行及收尾边界时，写入可用新键重试的失败终态。
- 删除会话与受理新运行在 MySQL 中按同一账户行串行检查。删除事务为已有运行写入 24 小时的幂等删除标记再删除会话。同键返回已删除状态且不创建新会话，期满清理标记。匿名删除直接移除原会话，旧的重放键因找不到所属会话而失效。匿名终态脚本同时检查执行者、会话存在性和修订号。
- Redis 故障时，身份与原子状态无法确认的请求返回可重试状态。仅向量或模型额度不可用时，原文查询继续接受正常身份和限流检查并直接读 MySQL。

### 额度结算与重建

1. 预留在一个 Lua 脚本里检查世代、个人额度和全站额度，再按调用 ID 记账。协调事务对 `quota_control` 行加共享锁，核对 MySQL 世代和开关，确认 Redis 预留成功后落 MySQL 预留行。只有落库成功且本次调用仍在截止时间内才外调。已确认未落库的预留可以释放，写入结果不明时按调用 ID 核对。
2. 结算事务对 `quota_control` 行加共享锁，即使准入关闭也允许结算。按调用 ID 从 `reserved` 单次转换到 `actual`、`estimated` 或 `released`，再以原调用世代在 Redis 幂等更新个人及全站差额。供应商状态不明计估算，已确认未发送时释放预留。Redis 更新失败时重试同一调用 ID，世代不符则交给当前账本重建结果。
3. Redis 重启或额度状态丢失时关闭准入。用 `quota_control` 排它锁关闭 MySQL 准入，再让旧调用完成或等到预留截止。最后持排它锁将剩余旧预留结算为估算，聚合当前周期用量并写入新的 Redis 世代。MySQL 提交新世代后，再打开匹配世代的 Redis 闸门。两个闸门状态或世代不一致时拒绝新的付费请求。旧世代的结算脚本不修改新计数，归档周期继续保留 MySQL 账本。

## 5. 验收清单

- 空库依次执行两套 `up → down → up`。验证跨账号挂靠消息、跨快照挂靠片段、重复幂等键及错误向量维度会被拒绝。
- 用同一法条的新旧版本检查修订当日命中新版。用相同快照对比精确余弦结果、原文片段、来源和引用。
- 模拟两名用户的历史分页、确认记忆与会话删除，核对游标顺序、归属与级联清理。模拟同键请求重放、取消与完成竞争、旧执行者迟到提交和 Redis 丢失后额度恢复。
