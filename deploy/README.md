# k3s 部署

应用部署在共享的 `apps` 命名空间（与 blog/yulin 同层），Service 为 NodePort 30444，经入口节点 nginx 与 SSH 隧道对外暴露 `http://<entry-host>:8000/`。按当前集群服务地址连接 `infra/mysql`、`infra/pgvector` 和 `infra/redis`。本地 Compose 使用设计中的 MySQL 8.4 和 PostgreSQL 17。目标集群目前使用 MySQL 8.0 和 PostgreSQL 16，首次发布由迁移 Job 验证兼容性，失败时保留原 Web 镜像。

## 首次配置

1. 应用部署角色（`apps` 命名空间已存在，无需创建）。

   ```sh
   kubectl apply -f deploy/k8s/rbac.yaml
   ```

2. 在共享实例创建专用的 `lawquery` MySQL 库、PostgreSQL 库及各自账号。确认 Redis DB 2 可用。PostgreSQL 先由管理员连接目标库安装 `CREATE EXTENSION IF NOT EXISTS vector;`，或授权迁移账号创建扩展。迁移账号拥有目标库的 DDL 权限。若单独配置运行账号，在 `lawquery-migrate` Secret 中提供两库的迁移用户与密码覆盖，再为运行账号授予 `schema_migrations` 的读取权限。Redis DB 编号只提供逻辑分区，共享实例密码由管理员提供。
3. 参照 [Secret 模板](k8s/secret.example.yaml) 创建 `apps/lawquery-secret`。`DEEPSEEK_API_KEY` / `EMBEDDING_API_KEY` 与 blog 共用 `apps/deepseek-key` Secret 中的同名凭据（`deepseek_api_key` / `rag_embedding_key`）。
4. 手动发布兜底脚本 `/root/deploy-lawquery-remote.sh`（链路：vet+test → 编译 → 离线镜像 → push registry → flock + deploy.sh）保留在 natvps，仅在 GitHub Actions 不可用时手工执行。当前以 root 直跑 `k3s kubectl`；后续需要收紧权限时，可改用专用 SSH 用户并绑定 [rbac.yaml](k8s/rbac.yaml) 的 `lawquery-deployer` 身份。
5. 在 GitHub 仓库 `Dearlimg/LawQuery` 配置 Environment `k3s`：
   - vars：`DEPLOY_HOST=<deploy-host>`、`DEPLOY_PORT=<deploy-ssh-port>`、`DEPLOY_USER=root`
   - secrets：`DEPLOY_SSH_KEY`（部署私钥，公钥已加入部署机的 authorized_keys）、`DEPLOY_KNOWN_HOSTS`（`ssh-keyscan -p <deploy-ssh-port> <deploy-host>` 输出）
   - 集群镜像仓库 `registry.local:30500` 已就绪：两节点 registries.yaml 均指向 `http://127.0.0.1:30500`，GitHub runner 经 SSH 隧道 `127.0.0.1:30500` push。

## 发布与访问

CI/CD 一条龙：推送 `master` 到 GitHub 自动触发 `release.yml`——verify（质量门禁）在 GitHub 托管 runner 上执行，通过后 deploy job 接力发布；workflow_dispatch 仅作手动重跑入口。**deploy job 跑在 aliyun 自托管 runner（标签 `deploy-aliyun`）**：GitHub 托管 runner 在海外，实测无法直连国内 NAT VPS 入站端口（2026-12-10），故由 aliyun runner 把源码 tar 到 natvps 并触发 `/root/deploy-lawquery-remote.sh`（vet/test → 宿主机编译 → Dockerfile.prebuilt 离线镜像 → push registry → deploy.sh 按 digest）。runner 以 `gha` 用户经 systemd 服务 `gha-runner-lawquery` 常驻 /opt/actions-runner。以下手动发布命令需要在 natvps 上执行，才能共用发布锁。

```sh
flock -w 30 "$HOME/.lawquery-deploy.lock" \
  bash deploy/deploy.sh registry.local:30500/lawquery@sha256:IMAGE_DIGEST
kubectl -n apps port-forward svc/lawquery 8080:8080
```

另开终端执行 `curl -fsS http://127.0.0.1:8080/health/ready`，首次发布应看到 `code: ok` 和 `data.dependencies` 下三项依赖都为 `true`。公网访问 `http://<entry-host>:8000/`（入口节点 nginx → SSH 隧道 18044 → 部署机 NodePort 30444；2026-12-10 起该入口由 yulin 切换为 lawquery，yulin 集群资源保留但不再对外）。如果入口代理终止 HTTPS，将 `SESSION_COOKIE_SECURE` 设为 `true`。配置修改后重建 Pod 以加载环境变量。

## 失败处理与回滚

迁移失败时先看 Job 日志和目标库的 `schema_migrations`。MySQL DDL 可能已部分提交，先核对版本和表再处理脏状态。重新运行发布会创建新的 Job，版本已达标的库跳过已执行脚本。

需要回退应用镜像时，先确认迁移后的结构兼容旧版本，然后执行：

```sh
kubectl -n apps rollout undo deployment/lawquery
kubectl -n apps rollout status deployment/lawquery
```

应用回滚保留数据库版本。需要回退数据结构时，以数据库备份和独立恢复流程处理。发版流程自 2026-12-11 起不再自动备份数据库（ds_ 数据集入库后全量 dump 达 844M，`kubectl exec` 长流式传输不稳定曾致发版中断）。需要备份时在 natvps 手动执行：

```sh
MY_PASS="$(k3s kubectl get secret lawquery-secret -n apps -o jsonpath='{.data.MYSQL_PASSWORD}' | base64 -d)"
k3s kubectl exec -n infra deploy/mysql -- sh -c \
  "MYSQL_PWD='$MY_PASS' mysqldump -u lawquery --single-transaction --databases lawquery | gzip > /tmp/lawquery-manual.sql.gz"
k3s kubectl exec -n infra deploy/mysql -- cat /tmp/lawquery-manual.sql.gz > /root/lawquery-manual-mysql.sql.gz
```
