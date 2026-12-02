package models

import (
	"fmt"
	"log"
	"net"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"
	"gopkg.in/ini.v1"
	"gorm.io/driver/mysql"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

const (
	// DefaultConfigPath 是项目默认配置文件位置，和 demo-gin-mvc 的 conf/app.ini 结构保持一致。
	DefaultConfigPath = "conf/app.ini"
	// defaultHTTPAddr 是 http.addr 缺省时使用的监听地址。
	defaultHTTPAddr = ":8080"
	// defaultGinMode 是 http.mode 缺省时使用的 Gin 模式。
	defaultGinMode = "debug"
	// defaultJWTTTL 是 jwt.ttl 缺省时使用的 token 有效期。
	defaultJWTTTL = 24 * time.Hour
)

// DB 是全局 GORM 数据库连接。
// 当前项目规模较小，使用全局连接可以让 controller/model 写法更贴近传统 Gin MVC 示例。
var DB *gorm.DB

// AppConfig 是服务启动时会用到的完整配置。
// 配置文件只在 main 里读取一次，之后作为参数传给路由和中间件。
type AppConfig struct {
	// MySQL 保存数据库相关配置，最终会转换成 GORM 可用的 DSN。
	MySQL MySQLConfig
	// HTTP 保存 Gin 服务的监听地址和运行模式。
	HTTP HTTPConfig
	// JWT 保存 token 签名密钥和有效期。
	JWT JWTConfig
	// Redis 保存跨节点实时投递和在线状态配置。默认关闭，关闭时继续使用单进程内存实现。
	Redis RedisConfig
	// DemoAuthEnabled 在本地显式启用演示身份，release 模式始终禁用。
	DemoAuthEnabled bool
	UserCenter      *UserCenterVerifier
	MediaQuotaBytes int64
}

// LogFields 返回适合启动日志打印的配置摘要。
// 注意：这里会隐藏 password 和 jwt.secret，避免本地调试日志泄露敏感信息。
func (cfg AppConfig) LogFields() map[string]any {
	return map[string]any{
		"mysql": map[string]any{
			"host":       cfg.MySQL.Host,
			"port":       cfg.MySQL.Port,
			"username":   cfg.MySQL.Username,
			"password":   maskSecret(cfg.MySQL.Password),
			"database":   cfg.MySQL.Database,
			"parse_time": cfg.MySQL.ParseTime,
			"dsn":        maskSecret(cfg.MySQL.DSN),
		},
		"http": map[string]any{
			"addr": cfg.HTTP.Addr,
			"mode": cfg.HTTP.Mode,
		},
		"jwt": map[string]any{
			"secret": maskSecret(cfg.JWT.Secret),
			"ttl":    cfg.JWT.TTL.String(),
		},
		"redis": map[string]any{
			"enabled":      cfg.Redis.Enabled,
			"addr":         cfg.Redis.Addr,
			"password":     maskSecret(cfg.Redis.Password),
			"db":           cfg.Redis.DB,
			"key_prefix":   cfg.Redis.KeyPrefix,
			"presence_ttl": cfg.Redis.PresenceTTL.String(),
			"channel":      cfg.Redis.Channel,
			"instance_id":  cfg.Redis.InstanceID,
		},
	}
}

// MySQLConfig 保存数据库连接配置。
type MySQLConfig struct {
	// Host / Port 对应 MySQL 连接地址，例如 127.0.0.1:3306。
	Host string
	Port string
	// Username / Password 对应 MySQL 账号密码。
	Username string
	Password string
	// Database 是当前服务使用的数据库名。
	Database string
	// ParseTime 控制 MySQL 时间类型是否解析为 Go 的 time.Time。
	ParseTime bool
	// DSN 是最终传给 GORM 的完整连接串；如果 app.ini 里直接配置了 dsn，会优先使用它。
	DSN string
}

// HTTPConfig 保存 Gin 服务监听配置。
type HTTPConfig struct {
	// Addr 是 HTTP 监听地址，例如 :8080。
	Addr string
	// Mode 是 Gin 模式：debug / release / test。
	Mode string
	// AllowedOrigins 是代理后允许访问 HTTP 和 WebSocket 的浏览器来源。
	AllowedOrigins []string
	TrustedProxies []string
}

// JWTConfig 保存本地登录 token 的签名密钥和有效期。
type JWTConfig struct {
	// Secret 是 HS256 签名密钥，必须保持稳定，否则已签发 token 会失效。
	Secret string
	// TTL 是 token 有效期，例如 24h。
	TTL time.Duration
}

// RedisConfig 保存 Redis 连接和实时能力相关配置。
type RedisConfig struct {
	Enabled     bool
	Addr        string
	Password    string
	DB          int
	KeyPrefix   string
	PresenceTTL time.Duration
	Channel     string
	InstanceID  string
}

// LoadConfig 使用 go-ini 从 conf/app.ini 读取配置。
// 如果配置了 mysql.dsn，会优先使用完整 DSN；否则用 host/port/username/password/database 组装。
func LoadConfig(path string) (AppConfig, error) {
	// 允许传空路径，方便调用方不关心配置文件具体位置。
	if path == "" {
		path = DefaultConfigPath
	}

	// ini.Load 会读取整个配置文件，并按 section/key 的方式取值。
	file, err := ini.Load(path)
	if err != nil {
		return AppConfig{}, fmt.Errorf("读取配置文件失败: %w", err)
	}

	// 每个 section 对应 app.ini 里的一个 [xxx] 块。
	// 这里先取出来，后面组装结构体时更清楚。
	mysqlSection := file.Section("mysql")
	httpSection := file.Section("http")
	jwtSection := file.Section("jwt")
	redisSection := file.Section("redis")

	// MustString / MustBool 用来提供默认值。
	// strings.TrimSpace 可以避免配置里多写空格导致连接失败。
	cfg := AppConfig{
		DemoAuthEnabled: file.Section("auth").Key("enable_demo").MustBool(false),
		MySQL: MySQLConfig{
			Host:      strings.TrimSpace(mysqlSection.Key("host").MustString("127.0.0.1")),
			Port:      strings.TrimSpace(mysqlSection.Key("port").MustString("3306")),
			Username:  strings.TrimSpace(mysqlSection.Key("username").String()),
			Password:  strings.TrimSpace(mysqlSection.Key("password").String()),
			Database:  strings.TrimSpace(mysqlSection.Key("database").String()),
			ParseTime: mysqlSection.Key("parse_time").MustBool(true),
			DSN:       strings.TrimSpace(mysqlSection.Key("dsn").String()),
		},
		HTTP: HTTPConfig{
			Addr:           strings.TrimSpace(httpSection.Key("addr").MustString(defaultHTTPAddr)),
			Mode:           strings.TrimSpace(httpSection.Key("mode").MustString(defaultGinMode)),
			AllowedOrigins: splitConfigList(httpSection.Key("allowed_origins").String()),
			TrustedProxies: splitConfigList(httpSection.Key("trusted_proxies").String()),
		},
		JWT: JWTConfig{
			Secret: strings.TrimSpace(jwtSection.Key("secret").String()),
		},
		Redis: RedisConfig{
			Enabled:    redisSection.Key("enabled").MustBool(false),
			Addr:       strings.TrimSpace(redisSection.Key("addr").MustString("127.0.0.1:6379")),
			Password:   strings.TrimSpace(redisSection.Key("password").String()),
			DB:         redisSection.Key("db").MustInt(0),
			KeyPrefix:  strings.TrimSpace(redisSection.Key("key_prefix").MustString("flow-talk")),
			Channel:    strings.TrimSpace(redisSection.Key("channel").MustString("flow-talk:message_deliver")),
			InstanceID: strings.TrimSpace(redisSection.Key("instance_id").String()),
		},
	}

	// 部署进程注入的凭据优先于文件。完整 DSN 单独覆盖，方便配置 TLS 和连接超时。
	if value, ok := os.LookupEnv("FLOW_TALK_MYSQL_DSN"); ok {
		cfg.MySQL.DSN = value
	}
	if value, ok := os.LookupEnv("FLOW_TALK_MYSQL_PASSWORD"); ok {
		cfg.MySQL.Password = value
	}
	if value, ok := os.LookupEnv("FLOW_TALK_JWT_SECRET"); ok {
		cfg.JWT.Secret = value
	}
	if value, ok := os.LookupEnv("FLOW_TALK_REDIS_PASSWORD"); ok {
		cfg.Redis.Password = value
	}
	if cfg.HTTP.Mode == "release" {
		cfg.DemoAuthEnabled = false
		if len(cfg.JWT.Secret) < 32 {
			return AppConfig{}, fmt.Errorf("release 模式要求至少 32 字节的 JWT 签名密钥")
		}
	}

	// 可信身份提供方来自进程配置，注册地址不会从登录请求读取。
	if endpoint := os.Getenv("FLOW_TALK_USER_CENTER_PROFILE_URL"); endpoint != "" {
		cfg.UserCenter, err = NewUserCenterVerifier(endpoint)
		if err != nil {
			return AppConfig{}, err
		}
	}

	if quota := os.Getenv("FLOW_TALK_MEDIA_USER_QUOTA_BYTES"); quota != "" {
		cfg.MediaQuotaBytes, err = strconv.ParseInt(quota, 10, 64)
		if err != nil || cfg.MediaQuotaBytes <= 0 {
			return AppConfig{}, fmt.Errorf("媒体配额必须为正数字节数")
		}
	}

	// 支持两种 MySQL 配置方式：
	// 1. 直接写 mysql.dsn，适合复杂连接参数；
	// 2. 拆分写 host/port/username/password/database，更适合本地开发阅读。
	if cfg.MySQL.DSN == "" {
		cfg.MySQL.DSN, err = cfg.MySQL.BuildDSN()
		if err != nil {
			return AppConfig{}, err
		}
	}
	// JWT 密钥没有安全默认值，必须显式配置。
	if cfg.JWT.Secret == "" {
		return AppConfig{}, fmt.Errorf("jwt.secret 不能为空")
	}

	// time.ParseDuration 支持 30m、2h、24h 这类 Go duration 字符串。
	cfg.JWT.TTL, err = time.ParseDuration(strings.TrimSpace(jwtSection.Key("ttl").MustString(defaultJWTTTL.String())))
	if err != nil || cfg.JWT.TTL <= 0 {
		return AppConfig{}, fmt.Errorf("jwt.ttl 必须是有效的正数时间，例如 24h")
	}
	// 再兜底一次，避免配置项写成空字符串。
	if cfg.HTTP.Addr == "" {
		cfg.HTTP.Addr = defaultHTTPAddr
	}
	if cfg.HTTP.Mode == "" {
		cfg.HTTP.Mode = defaultGinMode
	}
	if cfg.Redis.Enabled && cfg.Redis.Addr == "" {
		return AppConfig{}, fmt.Errorf("redis.addr 不能为空")
	}
	if cfg.Redis.KeyPrefix == "" {
		cfg.Redis.KeyPrefix = "flow-talk"
	}
	if cfg.Redis.Channel == "" {
		cfg.Redis.Channel = "flow-talk:message_deliver"
	}
	if cfg.Redis.InstanceID == "" {
		cfg.Redis.InstanceID = defaultInstanceID()
	}
	cfg.Redis.PresenceTTL, err = time.ParseDuration(strings.TrimSpace(redisSection.Key("presence_ttl").MustString("90s")))
	if err != nil || cfg.Redis.PresenceTTL <= 0 {
		return AppConfig{}, fmt.Errorf("redis.presence_ttl 必须是有效的正数时间，例如 90s")
	}

	return cfg, nil
}

func splitConfigList(value string) []string {
	return strings.FieldsFunc(value, func(r rune) bool { return r == ',' || r == ' ' || r == '\t' })
}

// BuildDSN 把拆分的 MySQL 配置组装成 GORM/MySQL 驱动可识别的 DSN。
func (cfg MySQLConfig) BuildDSN() (string, error) {
	// username 和 database 是连接数据库必须的信息。
	// password 可以为空，所以不在这里强制校验。
	if cfg.Username == "" {
		return "", fmt.Errorf("mysql.username 不能为空")
	}
	if cfg.Database == "" {
		return "", fmt.Errorf("mysql.database 不能为空")
	}

	// net.JoinHostPort 会正确处理 IPv4、IPv6 和端口拼接，比手写 host + ":" + port 更稳。
	addr := net.JoinHostPort(cfg.Host, cfg.Port)
	// charset=utf8mb4 支持 emoji 等完整 Unicode 字符。
	// loc=Local 让时间按本地时区解析，配合 parseTime 使用。
	return fmt.Sprintf("%s:%s@tcp(%s)/%s?charset=utf8mb4&parseTime=%t&loc=Local", cfg.Username, cfg.Password, addr, cfg.Database, cfg.ParseTime), nil
}

func maskSecret(value string) string {
	// 启动日志会打印配置摘要，但不能输出密码或 JWT secret。
	// 空值保留为空，方便判断“未配置”和“已配置但被隐藏”。
	if value == "" {
		return ""
	}
	return "******"
}

func defaultInstanceID() string {
	// Redis presence 需要区分不同服务实例写入的连接快照。
	// hostname + pid 对本地多进程和常见部署场景足够稳定，也不需要额外配置。
	hostname, err := os.Hostname()
	if err != nil || strings.TrimSpace(hostname) == "" {
		hostname = "unknown-host"
	}
	return fmt.Sprintf("%s-%d", hostname, os.Getpid())
}

// InitDB 创建并保存 GORM 数据库连接。
// main 启动时调用一次；后续 models 包中的方法都复用这个连接池。
func InitDB(cfg MySQLConfig) error {
	// gorm.Open 不一定会立刻完成真实网络连接，所以后面还会调用 Ping 做启动期检查。
	// SQL 日志仅记录占位符，避免明文密码和消息正文进入运行日志。
	dbLogger := logger.New(log.New(os.Stderr, "", log.LstdFlags), logger.Config{
		SlowThreshold: 200 * time.Millisecond, LogLevel: logger.Warn, ParameterizedQueries: true,
		IgnoreRecordNotFoundError: true,
	})
	db, err := gorm.Open(mysql.Open(cfg.DSN), &gorm.Config{Logger: dbLogger})
	if err != nil {
		return fmt.Errorf("连接 MySQL 失败: %w", err)
	}

	// db.DB() 可以拿到底层 database/sql 连接池。
	// GORM 的高级查询走 *gorm.DB，连接池关闭和 Ping 仍然通过 *sql.DB 完成。
	sqlDB, err := db.DB()
	if err != nil {
		return fmt.Errorf("获取底层数据库连接失败: %w", err)
	}
	// 主动 Ping 可以在启动阶段就发现账号、密码、数据库名或网络问题。
	if err := sqlDB.Ping(); err != nil {
		return fmt.Errorf("Ping MySQL 失败: %w", err)
	}

	// 保存到包级变量，models/user_model.go 里的查询方法会复用这个连接。
	// 启动时报告缺失的迁移，避免服务对外接流量后才在消息或媒体请求中失败。
	migrator := db.Migrator()
	if !migrator.HasColumn(&Conversation{}, "state_revision") || !migrator.HasColumn(&Conversation{}, "creation_key") ||
		!migrator.HasTable("conversation_audit") || !migrator.HasColumn(&UserDevice{}, "device_id") ||
		!migrator.HasTable(&storedResource{}) {
		_ = sqlDB.Close()
		return fmt.Errorf("数据库结构未准备好，请按编号执行 migrations 目录下的迁移")
	}
	sqlDB.SetMaxOpenConns(40)
	sqlDB.SetMaxIdleConns(10)
	sqlDB.SetConnMaxLifetime(5 * time.Minute)
	DB = db
	return nil
}

// RedisClient 是全局 Redis 客户端。只有 redis.enabled=true 时才会初始化。
var RedisClient *redis.Client

// InitRedis 创建 Redis 连接并在启动期 Ping，尽早暴露配置问题。
func InitRedis(cfg RedisConfig) error {
	if !cfg.Enabled {
		return nil
	}

	client := redis.NewClient(&redis.Options{
		Addr:     cfg.Addr,
		Password: cfg.Password,
		DB:       cfg.DB,
	})
	if err := client.Ping(redisContext()).Err(); err != nil {
		_ = client.Close()
		return fmt.Errorf("Ping Redis 失败: %w", err)
	}
	RedisClient = client
	return nil
}

// CloseRedis 关闭 Redis 连接池。
func CloseRedis() error {
	if RedisClient == nil {
		return nil
	}
	return RedisClient.Close()
}

// CloseDB 关闭 GORM 底层连接池。
func CloseDB() error {
	// 如果数据库还没初始化就调用 CloseDB，直接返回 nil，方便 defer 安全调用。
	if DB == nil {
		return nil
	}

	sqlDB, err := DB.DB()
	if err != nil {
		return err
	}
	return sqlDB.Close()
}
