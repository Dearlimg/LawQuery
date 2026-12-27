# LawQuery 性能排查 · 2026-12-27

基线 947dfbe，Windows amd64，Go 1.26.1，Ryzen 7 7840H，GOMAXPROCS=16。仅在本地测量，集群只读检查。LawQuery 0/1，拉镜像时 127.0.0.1:30500 拒绝连接，registry 为 ErrImageNeverPull，Loki 为 ImagePullBackOff。无可用线上 P99。未变更部署。

## 咨询接口

POST /api/v1/consultations，Gin 内存会话，httptest 单请求串行，每次新建会话，模拟服务连续发送 128 条文本增量。QPC 计时从 POST ServeHTTP 到返回。下表单位毫秒，最近秩分位数。每轮同时采集 CPU 和内存 profile。

|版本|样本|P50|P95|P99|每次分配量（含建路由和会话）|
|---|---:|---:|---:|---:|---:|
|基线 1|4839|0.250|0.793|1.169|394763 B|
|基线 2|5377|0.249|0.802|1.340|394139 B|
|优化 1|6069|0.282|0.781|0.997|316027 B|
|优化 2|5335|0.277|0.795|1.041|315898 B|

两轮 P99 均较低，P95 接近，P50 增加约 30 微秒。只有两轮，不能断言稳定提升。修复前有最终结果抢在尾帧前写出的可能，修复后先排空尾帧。新增 128 帧完整性断言。生产启用 WithWorkspace，仅共享 SSE 编码，内存续传日志不在该路径。网络、慢客户端、模型、数据库和检索耗时均未纳入。

## 火焰图与分配

本地 tmp/perf 下 baseline.html、after.html 由 go tool pprof -traces 生成，点击栈帧放大。宽度为累计 CPU 样本，分别共 18.59 和 19.89 CPU 秒。基准按时间运行，前后完成工作量不同，不能以栈宽直接推算加速比。

- 基线混合负载中 gcBgMarkWorker.func2 累计 39.21%，streamLog.After 10.22%，writeConsultationPart 11.08%。alloc_space 中 After 占 84.95%，含独立日志压力基准。
- 每次追加后读一帧，连续 600 帧，原来按历史长度分配快照，超过 512 帧后每次整体搬移。改为环形覆盖、倒查增量和共享通知后，每轮 29.90–32.14 ms 降至 0.433–0.449 ms，92.66 MB 降至 0.866 MB。优化后 After 仍占混合 CPU 6.99%，GC 后台标记分支仍占 41.18%。SSE 编码分支占 12.02%，每连接复用编码缓冲，保留逐帧刷新。
- 工作区访客每 400 ms 查一次 Redis。23 条历史加当前请求，152405 B 合成 JSON，解码全部字段 1.60–1.65 ms、约 178 KB、205 次分配。只解码删除标志、运行 ID 和终态是否存在后 1.35–1.36 ms、3.6 KB、58 次分配。仍扫描整个 JSON，Redis 传输量不变。账号路径按用户和幂等键查 MySQL，未测 SQL 延迟。

## 协程边界

- 工作区每个执行中的请求一个 watchRun，受 slots 限制，ticker 退出时停止。上下文刻意脱离客户端断线，依靠显式停止、执行完成或总超时取消。每个活跃请求约 2.5 次轮询/秒，另有首次检查。轮询受阻期间取消测试通过 5 轮。真实驱动阻塞和慢客户端尚未验证。
- 内存版原连接断开会使已接入的续传者等不到终态。现在提前退出时广播取消，后台结果通道容量为 1，写入一次即可退出。32 个读者的退出测试和环形覆盖测试重复 100 轮通过。启动预热跟随进程上下文，HTTP 监听使用有缓冲的退出通道。未做生产长期堆栈采样，Windows 缺少可用 CGo 工具链，未完成 race 检查。

## 复现和线上观测

设置 GIN_MODE=release。测试生成物存入本地忽略目录 tmp/perf，先创建目录。比较旧版本时复制基准与计时文件，移除依赖新日志选项的测试。历史采样时只校验结果事件，最终基准额外校验帧数。

~~~sh
go test ./internal/controller -run '^$' -bench 'Benchmark(StreamLog|ConsultationHTTP)' -benchmem -benchtime=2s -count=2 -cpuprofile tmp/perf/run.cpu -memprofile tmp/perf/run.mem -o tmp/perf/run.exe
go tool pprof -http=127.0.0.1:8081 tmp/perf/run.exe tmp/perf/run.cpu
go tool pprof -alloc_space -top tmp/perf/run.exe tmp/perf/run.mem
go test ./internal/dao/workspace -run TestGuestRunning -bench BenchmarkGuestPoll -benchmem -count=2
~~~

新版本上线且 Loki 恢复后，按路由模板、方法、HTTP 状态、流式模式和连接取消标志分别统计。elapsed_us 是服务端完整请求耗时，含 SSE 等待，无法代表首字延迟。HTTP 200 仍可能含业务错误。先检查样本量，低流量时延长窗口，并排查日志重放。

~~~logql
quantile_over_time(0.99, {app="lawquery"} | json | msg="http_request" | unwrap elapsed_us | __error__="" [1h]) by (route,method,http_status,stream,disconnected) / 1000
sum by (route,method,http_status,stream,disconnected) (count_over_time({app="lawquery"} | json | msg="http_request" | __error__="" [1h]))
~~~
