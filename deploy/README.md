# k3s 部署

M1 的清单使用独立的 `lawquery` 命名空间和 ClusterIP。按当前集群服务地址连接 `infra/mysql`、`infra/pgvector` 和 `infra/redis`。本地 Compose 使用设计中的 MySQL 8.4 和 PostgreSQL 17。目标集群目前使用 MySQL 8.0 和 PostgreSQL 16，首次发布由迁移 Job 验证兼容性，失败时保留原 Web 镜像。

## 首次配置

1. 由集群管理员创建命名空间并应用部署角色。

   ```sh
   kubectl create namespace lawquery
   kubectl apply -f deploy/k8s/rbac.yaml
   ```

2. 在共享实例创建专用的 `lawquery` MySQL 库、PostgreSQL 库及各自账号。确认 Redis DB 2 可用。PostgreSQL 先由管理员连接目标库安装 `CREATE EXTENSION IF NOT EXISTS vector;`，或授权迁移账号创建扩展。迁移账号拥有目标库的 DDL 权限。若单独配置运行账号，在 `lawquery-migrate` Secret 中提供两库的迁移用户与密码覆盖，再为运行账号授予 `schema_migrations` 的读取权限。Redis DB 编号只提供逻辑分区，共享实例密码由管理员提供。
3. 参照 [Secret 模板](k8s/secret.example.yaml) 创建 `lawquery-secret`。用本机受限权限的 `secret.yaml` 或受控 Secret 管理器维护。
4. 在 natvps 放置远程部署脚本 `/root/deploy-lawquery-remote.sh`（链路：vet+test → 编译 → 离线镜像 → push registry → DB 备份 → flock + deploy.sh）。当前与 blog/yulin 一致以 root 直跑 `k3s kubectl`；后续需要收紧权限时，可改用专用 SSH 用户并绑定 [rbac.yaml](k8s/rbac.yaml) 的 `lawquery-deployer` 身份。
5. 在 Gitea 仓库 `gao/lawquery` 的 Settings → Actions → Secrets 配置 `DEPLOY_SSH_KEY`（部署私钥，公钥已加入 natvps 的 authorized_keys）。集群镜像仓库 `registry.local:30500` 已就绪：两节点 registries.yaml 均指向 `http://127.0.0.1:30500`，宿主机 docker 可直接 push。

## 发布与访问

推送 `master` 到 Gitea 自动触发部署（`.gitea/workflows/deploy.yaml`），或在 Gitea Actions 页面手动触发（workflow_dispatch）。以下手动发布命令需要在同一台部署主机执行，才能共用发布锁。

```sh
flock -w 30 "$HOME/.lawquery-deploy.lock" \
  bash deploy/deploy.sh registry.local:30500/lawquery@sha256:IMAGE_DIGEST
kubectl -n lawquery port-forward svc/lawquery 8080:8080
```

另开终端执行 `curl -fsS http://127.0.0.1:8080/health/ready`，首次发布应看到 `code: ok` 和 `data.dependencies` 下三项依赖都为 `true`。如果入口代理终止 HTTPS，将 `SESSION_COOKIE_SECURE` 设为 `true`。配置修改后重建 Pod 以加载环境变量。

## 失败处理与回滚

迁移失败时先看 Job 日志和目标库的 `schema_migrations`。MySQL DDL 可能已部分提交，先核对版本和表再处理脏状态。重新运行发布会创建新的 Job，版本已达标的库跳过已执行脚本。

需要回退应用镜像时，先确认迁移后的结构兼容旧版本，然后执行：

```sh
kubectl -n lawquery rollout undo deployment/lawquery
kubectl -n lawquery rollout status deployment/lawquery
```

应用回滚保留数据库版本。需要回退数据结构时，以数据库备份和独立恢复流程处理。
