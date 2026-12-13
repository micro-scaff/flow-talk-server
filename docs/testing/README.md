# 服务端测试

从本仓根目录运行。按 [go.mod](../../go.mod) 的 `go` 声明和项目工具链要求选择 Go 版本，运行 `go version` 确认当前版本符合要求。

```sh
make test
make vet
```

`*_test.go` 放在根目录 `__test__/`，保留生产包的相对目录。比如 `models/message_model.go` 对应 `__test__/models/` 下的消息测试。测试显式导入生产包，使用可观察行为验证结果。

模型单测覆盖单聊键、群成员权限、发送消息的输入校验以及正常和撤回消息的正文可见性。这些用例可以在未配置 MySQL 和 Redis 时运行。

`make test` 和 `make vet` 显式纳入每个镜像测试目录，也检查生产包。用 `make -s test-packages` 查看测试目录。Go 的递归通配会跳过以下划线开头的目录，覆盖指定包时请传完整路径。

`make test` 默认提供可读日志。Go 核验通过且至少有一个具名用例通过时，命令才返回成功。用 `GO_TEST_FLAGS` 传递 `-run` 等参数，或加入 `-json` 输出 Go 的事件流。

```sh
make test GO_TEST_FLAGS='-count=1 -v -run TestMessage'
```

## 覆盖率

从服务端根目录运行以下命令。`make test` 会执行镜像测试包，`-coverpkg` 使用本模块的生产包名生成语句覆盖率报告。

```sh
set -o pipefail
coverage_dir=$(mktemp -d "${TMPDIR:-/tmp}/flow-talk-coverage.XXXXXXXX")
production_packages=$(GOCACHE="$PWD/.gocache" GOMODCACHE="$PWD/.gomodcache" \
  GOTOOLCHAIN=local go list ./... | paste -sd ',' -)
make test GO_TEST_FLAGS="-count=1 -coverpkg=$production_packages -coverprofile=$coverage_dir/coverage.out"
GOCACHE="$PWD/.gocache" GOTOOLCHAIN=local go tool cover -func "$coverage_dir/coverage.out"
```

结合本次变更的业务分支检查测试断言。需要统计集成用例的覆盖率时，先配置下方所述的测试服务，再用同一命令生成报告。

## MySQL 和 Redis 集成

准备隔离的空 MySQL 测试库，库名以 `flow_talk_test` 开头。使用 Python 3.9 或更新版本生成建表和迁移 SQL，再应用到该测试库。下例中的连接参数来自测试环境。

```sh
set -o pipefail
python3 -B __test__/schema.py |
  mysql --host="$MYSQL_TEST_HOST" --port="$MYSQL_TEST_PORT" \
    --user="$MYSQL_TEST_USER" -p "$MYSQL_TEST_DATABASE"
```

将 `FLOW_TALK_TEST_DSN` 指向这个已迁移的测试库，再运行 `make test GO_TEST_FLAGS='-count=1 -v'`。测试会写入夹具数据。未设置 DSN 时，会话生命周期、消息分页以及 HTTP/WebSocket 集成会显示跳过原因，其他单测照常运行。

配置隔离的 `FLOW_TALK_TEST_REDIS_ADDR`（如 `127.0.0.1:6379`）时，HTTP/WebSocket 用例通过两个路由实例确认 Redis 广播。只配置 MySQL 时，该用例验证单实例行为。

[GitHub Actions](../../.github/workflows/go-tests.yml) 使用临时 MySQL 和 Redis，在每次运行中迁移测试库、执行集成用例并确认测试实际通过，然后运行 `make vet`。
