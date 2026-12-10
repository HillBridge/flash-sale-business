# 数据库迁移

目前 `go run ./cmd/migrate` 在事务中创建 `flash_sale` schema 和 `schema_migrations` 版本记录，并写入基线版本 1。该命令可重复执行，并使用 PostgreSQL 事务级 advisory lock 序列化并发执行。当前没有业务表；后续新增业务迁移时需要扩展为按版本顺序执行的迁移机制，不能仅修改基线。
