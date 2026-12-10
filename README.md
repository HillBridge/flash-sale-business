# 抢购系统

当前处于业务规则确认与后端骨架阶段，尚未实现抢购或支付。

在项目根目录启动本地 PostgreSQL：

```sh
docker compose up -d postgres
```

默认使用本机 `127.0.0.1:15432`，如有冲突可设置 `POSTGRES_PORT`。在 `backend` 目录配置连接、执行基线迁移并启动服务：

```sh
export DATABASE_URL='postgres://flash_sale:local_development_only@127.0.0.1:15432/flash_sale?sslmode=disable'
go run ./cmd/migrate
go run ./cmd/server
```

如果自定义了 `POSTGRES_PORT`，也要同步修改 `DATABASE_URL` 的端口。示例凭据仅用于本地开发。服务监听地址默认 `:8080`，可通过 `LISTEN_ADDR` 修改。

`GET /health/live` 返回存活状态；`GET /health/ready` 检查数据库和基线迁移，未就绪时返回 503。服务不会自动执行迁移。

在 `backend` 目录执行 `go test ./...` 和 `go vet ./...` 验证代码。
# flash-sale-business
