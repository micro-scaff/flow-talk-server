# flow-talk-server

“流言”即时通讯后端，基于 Gin、GORM、MySQL 和 WebSocket；Redis 为可选的多实例实时通信组件。

业务能力、架构和接口说明见 [项目总览](./docs/OVERVIEW.md)。

## 环境要求

- Go 1.26.11+
- MySQL 8+
- Redis（可选，默认关闭）

## 快速启动

1. 修改 [conf/app.ini](./conf/app.ini) 的连接地址和数据库名，通过环境变量提供 `FLOW_TALK_MYSQL_PASSWORD` 和 `FLOW_TALK_JWT_SECRET`。
2. 创建数据库并按[数据库落地执行指南](./docs/数据库/数据库落地执行指南.md)建表和迁移。
3. 整理依赖并启动服务：

```bash
make tidy
make run
```

默认地址：

```text
HTTP      http://localhost:8080
WebSocket ws://localhost:8080/api/ws?ticket={ticket}&device_id={device_id}
```

通过 `POST /api/ws/ticket` 使用登录 JWT 获取 60 秒握手票据。`release` 模式要求至少 32 字节的签名密钥，通过 HTTPS 对外提供服务。需要本地 Demo 时，在 `debug` 模式中显式设置 `[auth] enable_demo = true`。真实外部身份提供方通过 `FLOW_TALK_USER_CENTER_PROFILE_URL` 配置。

## 常用命令

```text
make run             启动服务
make fresh           热重载启动
make install-fresh   安装 fresh
make tidy            整理依赖
make test            运行测试（配置测试库后也运行 MySQL 集成测试）
make vet             Go 静态检查
make build           本机编译，输出 ./flow-talk-server
make package         Linux 发布包，输出 ./dist/flow-talk-server-linux-amd64.tar.gz
```

如需更换 Go module 代理：

```bash
make run GO_PROXY=https://proxy.golang.org,direct
```

## 文档

- [项目总览](./docs/OVERVIEW.md)：能力、架构、数据模型和业务流程
- [OpenAPI](./docs/openapi.json)：接口定义
- [测试指南](./docs/testing/README.md)：测试命令、目录和集成环境
- [前端对接文档](./docs/前端对接文档.md)：客户端接入说明
- [数据库文档](./docs/数据库)：建表与数据关系
- [部署指南](./docs/部署指南.md)：生产部署参考

运行时路由以 [routers/router.go](./routers/router.go) 为准。
