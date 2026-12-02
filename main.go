package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"runtime/debug"
	"syscall"
	"time"

	"flow-talk/middlewares"
	"flow-talk/models"
	"flow-talk/routers"

	"github.com/gin-gonic/gin"
)

// main 是服务入口。
// 启动顺序保持清晰：读取配置 -> 初始化数据库 -> 创建 Gin 引擎 -> 注册路由 -> 启动 HTTP 服务。
func main() {
	// 1. 读取 conf/app.ini。
	// 配置读取集中放在 models.LoadConfig，main 只关心最终的结构化配置。
	cfg, err := models.LoadConfig(models.DefaultConfigPath)
	if err != nil {
		log.Fatalf("加载配置失败: %v", err)
	}

	cfgJSON, err := json.MarshalIndent(cfg.LogFields(), "", "  ")
	if err != nil {
		log.Fatalf("格式化配置日志失败: %v", err)
	}
	log.Printf("当前配置:\n%s", cfgJSON)

	// 2. 设置 Gin 运行模式。
	// debug 模式会打印详细路由和请求日志，release 模式更适合线上环境。
	gin.SetMode(cfg.HTTP.Mode)

	// 3. 初始化数据库连接。
	// InitDB 内部会创建 GORM 连接并 Ping 数据库，保证服务启动时就能暴露数据库配置问题。
	if err := models.InitDB(cfg.MySQL); err != nil {
		log.Fatalf("初始化数据库失败: %v", err)
	}
	if err := models.InitRedis(cfg.Redis); err != nil {
		log.Fatalf("初始化 Redis 失败: %v", err)
	}
	// 4. main 退出时关闭数据库连接池。
	// 正常运行时这里一般只会在进程停止时触发。
	defer func() {
		if err := models.CloseRedis(); err != nil {
			log.Printf("关闭 Redis 连接失败: %v", err)
		}
		if err := models.CloseDB(); err != nil {
			log.Printf("关闭数据库连接失败: %v", err)
		}
	}()

	// 5. 创建 Gin 引擎。
	// 只记录路径，确保 WS 握手凭据和其它查询参数不会写入应用访问日志。
	engine := gin.New()
	engine.Use(gin.LoggerWithConfig(gin.LoggerConfig{SkipQueryString: true}),
		gin.CustomRecoveryWithWriter(io.Discard, func(c *gin.Context, recovered any) {
			// 只记录栈与类型，避免默认恢复逻辑输出请求查询串、Cookie 或正文。
			log.Printf("请求发生 panic: type=%T\n%s", recovered, debug.Stack())
			c.AbortWithStatus(http.StatusInternalServerError)
		}))
	// 默认不采信请求方提供的代理头。仅显式列出的部署代理可提供来源 IP。
	if err := engine.SetTrustedProxies(cfg.HTTP.TrustedProxies); err != nil {
		log.Fatalf("设置 Gin trusted proxies 失败: %v", err)
	}
	// 必须在业务路由之前注册 CORS 中间件，才能处理浏览器发出的 OPTIONS 预检请求。
	engine.Use(middlewares.CORS(cfg.HTTP.AllowedOrigins))

	// 6. 注册业务路由。
	// 路由文件只负责把 URL 绑定到 controller，具体业务逻辑放在 controllers/models。
	routers.InitRouter(engine, cfg)

	// 显式设置 HTTP 时间限制。取消根上下文也会通知已升级的 WS 连接退出。
	root, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	// 附件超过保留窗口后才进入后台清理。退出时根上下文停止定时器。
	go func() {
		ticker := time.NewTicker(10 * time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-root.Done():
				return
			case <-ticker.C:
				if err := models.PurgeAbandonedResources(); err != nil {
					log.Printf("清理过期未绑定附件失败: %v", err)
				}
			}
		}
	}()
	server := &http.Server{
		Addr: cfg.HTTP.Addr, Handler: engine, ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout: 2 * time.Minute, IdleTimeout: 75 * time.Second,
		BaseContext: func(net.Listener) context.Context { return root },
	}
	stopped := make(chan error, 1)
	go func() { stopped <- server.ListenAndServe() }()
	log.Printf("flow-talk server listening on %s", cfg.HTTP.Addr)
	select {
	case err := <-stopped:
		if !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("HTTP 服务停止: %v", err)
		}
	case <-root.Done():
		shutdown, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if err := server.Shutdown(shutdown); err != nil {
			log.Printf("HTTP 服务退出超时: %v", err)
		}
	}
}
