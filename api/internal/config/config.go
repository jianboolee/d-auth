package config

import (
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/joho/godotenv"
)

type Config struct {
	Env       string
	HTTPAddr  string
	PublicURL string
	WebOrigin string

	PostgresDSN string

	RedisAddr     string
	RedisPassword string
	RedisDB       int

	CookieDomain string
	CookieSecure bool
	// CookieName 是承载 access token（RS256 JWT）的 cookie 名。Path=/ ，
	// 跨子域可见，业务后端据此验签判断登录态。
	CookieName string
	// CookieRefreshName 是承载 refresh token 的 cookie 名。它的 Path 被限制在
	// CookieRefreshPath（默认 /v1/auth），因此只有 d-auth 自己的续期接口能收到，
	// 业务系统任何路径都不会被携带——refresh 永远不外流。
	CookieRefreshName string
	CookieRefreshPath string
	AllowedOrigins    []string
	// ReturnOrigins 是登录回跳（/login?return_to=）允许的 origin 白名单，环境级、
	// 不区分 client（硬化到 per-client 的路径见 docs/sso-return-to.md）。条目应是
	// scheme://host[:port] 形式的 origin，匹配时同样只比 origin，URL 其余部分原样回跳。
	ReturnOrigins []string

	JWTIssuer         string
	JWTAlg            string
	JWTSecret         string
	JWTPrivateKeyPath string
	JWTAccessTTL      time.Duration
	// JWTRefreshTTL 是 refresh token（= 会话）寿命，同时是 Redis 白名单键的 TTL。
	// refresh 每次轮换都会重置这个 TTL，所以「持续活跃就不掉线」由轮换实现，
	// 不再需要单独的滑动续期间隔。
	JWTRefreshTTL time.Duration

	// UserCacheTTL 是用户资料在 Redis 中的缓存有效期。读取用户资料的接口
	// （公开资料 / internal）命中缓存可省掉数据库往返，写路径会显式失效，
	// TTL 只是兜底。配 0 即关闭缓存（回源数据库，功能不受影响）。
	UserCacheTTL time.Duration

	InitAdminPhone string
	InitAdminEmail string
	// CodeTTL 是短信/邮件验证码的有效期，同时用于短信模板里的「X 分钟内有效」。
	CodeTTL time.Duration
	// 验证码发送限流。按「目标」（手机号/邮箱）与「来源 IP」两个维度各自限流：
	// 目标维度是硬上限（换 scene 也会共用同一配额），IP 维度用于挡住批量枚举。
	CodeCooldown    time.Duration
	CodePerTargetHr int
	CodePerIPMinute int
	CodePerIPHour   int
	// 全局发送熔断（P1-2）：按渠道（sms/email）各自的小时/自然窗口总量硬顶，
	// 分布式攻击下短信/邮件费用的最后兜底。0 = 关闭该维度。命中打 slog.Error。
	SMSGlobalHour   int
	SMSGlobalDay    int
	EmailGlobalHour int
	EmailGlobalDay  int
	// 自助入口关停开关（2026-12-20 批量注册止血，docs/self-service-switches.md）。
	// 默认全开；生产遇批量注册/轰炸时在 env 设 false 即 API 级关停（前端入口同步隐藏）。
	// EmailRegisterEnabled 关 /email/register 与 send-code scene=register；
	// PasswordResetEnabled 关 /password/forgot、/password/reset 与 send-code scene=reset_password；
	// SMSAutoRegisterEnabled 关短信登录的自动建号（未注册手机号返回 INVALID_CREDENTIALS）。
	EmailRegisterEnabled   bool
	PasswordResetEnabled   bool
	SMSAutoRegisterEnabled bool
	// EmailBlockedDomains 在内置一次性邮箱域名清单之外追加的黑名单（逗号分隔）。
	EmailBlockedDomains []string
	// CaptchaEnabled 是发码端点人机验证（阿里云验证码 2.0）的总开关，默认关。
	// 开启后 /sms/send、/email/send-code、/password/forgot 必须携带有效
	// captcha_token；关闭时行为与从前完全一致。随时可开关（重启生效）。
	CaptchaEnabled bool
	// 分通道开关：默认继承总开关。生产可「总开关开 + 短信通道关」，
	// 先保护 web 邮箱通道，不碰小程序 BFF（gosdk 尚未透传 token）。
	CaptchaEmailEnabled bool
	CaptchaSmsEnabled   bool
	// CaptchaSceneID 是验证码控制台创建的场景 ID，服务端校验时显式传入防篡改。
	CaptchaSceneID string
	// CaptchaPrefix 是验证码实例的身份标（控制台概览页），前端 SDK 初始化必需。
	CaptchaPrefix string
	// CaptchaFailOpen 是校验接口调用异常（网络/5xx）时的逃生口：true=放行+告警。
	// 默认 false（fail-closed）：校验不通过（VerifyResult=false）永远拦截，不受此开关影响。
	CaptchaFailOpen bool
	CaptchaEndpoint string
	CaptchaTimeout  time.Duration
	// 认证端点（验码/验密侧）防线，见 modules/authguard。与上面的发码限流互补：
	// 发码限流防短信轰炸，这里防爆破——IP 请求频率、失败指数封禁、目标失败锁定。
	// BFF 代理会让 IP 塌缩成子系统出口 IP，阈值按真实流量调（gosdk README 有述）。
	AuthLoginPerIPMinute     int
	AuthLoginPerIPHour       int
	AuthSensitivePerIPMinute int
	AuthSensitivePerIPHour   int
	// 微信小程序登录（/v1/auth/wechat/mini）单独一档：小程序端是「一次登录一个
	// code」，正常用户频率比密码登录还低，但共享出口（企业网 NAT）下整栋楼会
	// 塌缩成一个 IP，所以配额比 login 档略宽。
	AuthWechatPerIPMinute int
	AuthWechatPerIPHour   int
	AuthFailLimit         int
	AuthBanBase           time.Duration
	AuthBanMax            time.Duration
	AuthTargetFailLimit   int
	AuthTargetLock        time.Duration
	// TrustedProxies 是可信代理地址，决定 gin 是否采信 X-Forwarded-For。
	// 只有来自这些地址的请求，ClientIP() 才会取 XFF，否则用直连地址——
	// 配错会让所有请求塌缩成同一个 IP，IP 限流会误封所有人。
	TrustedProxies []string
	// MasterKey 用于加密数据库中保存的各应用微信 AppSecret（AES-256-GCM，密钥为 SHA256(MasterKey)）。
	// 上线后不应更改，否则已加密的 AppSecret 将无法解密。
	MasterKey string
	// WechatMock 允许「未配置微信凭据的 client」降级到 Mock 微信客户端。
	// 默认只有 dev 环境允许（IsDev()）；生产要显式打开 DAUTH_WECHAT_MOCK=true。
	//
	// 为什么默认在生产关掉：Mock 会把调用方随手传的 jsCode 直接当成 openid
	// （`mock-open-<code>`）落库建号，等于给所有「没配微信凭据的 client」
	// 开了一个不需要任何验证的公开注册接口。2026-12-19 生产就被这样刷了
	// 44 个账号（控制台/笔记/参数配置这三个 web client 都没配微信凭据）。
	WechatMock bool

	// 通用密钥，作为下列各服务未单独配置时的兜底。
	AliyunAccessKeyID     string
	AliyunAccessKeySecret string
	// 短信、邮件、OSS 可各自使用不同的 AccessKey；留空则回退到通用密钥。
	AliyunSMSAccessKeyID     string
	AliyunSMSAccessKeySecret string
	AliyunDMAccessKeyID      string
	AliyunDMAccessKeySecret  string
	// 验证码 2.0 的 AccessKey，留空回退通用密钥。RAM 需授 AliyunYundunAFSFullAccess。
	CaptchaAccessKeyID     string
	CaptchaAccessKeySecret string
	OSSAccessKeyID           string
	OSSAccessKeySecret       string
	SMSSignName              string
	SMSTemplateLogin         string
	SMSTemplateBind          string
	SMSTemplateReset         string
	DMAccount                string
	DMFromAlias              string
	DMRegion                 string

	OSSEndpoint string
	OSSBucket   string
	OSSCDNBase  string
	// OSSRootDir 是对象键在 bucket 中的根目录，例如 uploads。
	OSSRootDir string
	// OSSAvatarSuffix 是头像 URL 末尾统一追加的图片处理后缀，例如阿里云 160x160
	// 正方形裁剪并转 WebP。后缀里带 format 时，对外返回的 Content-Type 恒为 WebP，
	// 与上传时的原图格式无关（原图仍按原格式存放在 OSS）。
	OSSAvatarSuffix string

	// DemoLoginUserIDs 是「演示登录」的触发账号 ID 列表（逗号分隔）。
	// 列表中的账号完成真实鉴权后，签发的登录态会被替换成种子池里随机一个
	// 用户（见 auth.issueToken）。空列表 = 功能关闭（默认）。
	DemoLoginUserIDs []string
	// DemoLoginPool 用 SQL LIKE 模式按邮箱身份圈定种子池，例如 seed%@x-rv.com。
	// 池内只取 active 且无管理角色的用户；为空时回退正常登录。
	DemoLoginPool string

	// 微信凭据**不在 Config 里**（2026-10-31 迁走）：
	// 每个 auth_clients 行自带 wechat_app_id / wechat_app_secret_enc，
	// 由 auth.Service 按 client 读取。这里原来有三个全局字段
	// （WeChatWebAppID / Secret / RedirectURL），只为扫码登录服务 ——
	// 那套流程已删除，凭据也早已在库里，留着的只是噪音。
}

func Load() *Config {
	_ = loadDotEnv()

	httpAddr := env("DAUTH_HTTP_ADDR", "")
	if httpAddr == "" {
		httpAddr = ":" + env("HTTP_PORT", "8681")
	}

	publicURL := firstNonEmpty(
		env("DAUTH_PUBLIC_URL", ""),
		env("PUBLIC_URL", ""),
		"http://localhost:8681",
	)
	webOrigin := env("DAUTH_WEB_ORIGIN", "http://localhost:8682")
	origins := splitCSV(env("DAUTH_ALLOWED_ORIGINS", "http://localhost:8682,http://127.0.0.1:8682,http://localhost:8680,http://127.0.0.1:8680"))
	returnOrigins := splitCSV(env("DAUTH_ALLOWED_RETURN_ORIGINS", "http://localhost:5200,http://127.0.0.1:5200"))

	dsn := firstNonEmpty(
		env("DAUTH_POSTGRES_DSN", ""),
		env("DATABASE_URL", ""),
		"postgres://dauth:dauth@localhost:5432/dauth?sslmode=disable",
	)
	redisAddr := firstNonEmpty(env("DAUTH_REDIS_ADDR", ""), env("REDIS_ADDR", ""), "localhost:6379")

	// 通用密钥；短信、邮件、OSS 可用各自的 ACCESS_KEY 覆盖，未配置时回退到这里。
	aliyunKeyID := env("DAUTH_ALIYUN_ACCESS_KEY_ID", "")
	aliyunKeySecret := env("DAUTH_ALIYUN_ACCESS_KEY_SECRET", "")
	smsKeyID := firstNonEmpty(env("DAUTH_ALIYUN_SMS_ACCESS_KEY_ID", ""), aliyunKeyID)
	smsKeySecret := firstNonEmpty(env("DAUTH_ALIYUN_SMS_ACCESS_KEY_SECRET", ""), aliyunKeySecret)
	dmKeyID := firstNonEmpty(env("DAUTH_ALIYUN_DM_ACCESS_KEY_ID", ""), aliyunKeyID)
	dmKeySecret := firstNonEmpty(env("DAUTH_ALIYUN_DM_ACCESS_KEY_SECRET", ""), aliyunKeySecret)
	captchaKeyID := firstNonEmpty(env("DAUTH_CAPTCHA_ACCESS_KEY_ID", ""), aliyunKeyID)
	captchaKeySecret := firstNonEmpty(env("DAUTH_CAPTCHA_ACCESS_KEY_SECRET", ""), aliyunKeySecret)
	ossKeyID := firstNonEmpty(env("DAUTH_OSS_ACCESS_KEY_ID", ""), aliyunKeyID)
	ossKeySecret := firstNonEmpty(env("DAUTH_OSS_ACCESS_KEY_SECRET", ""), aliyunKeySecret)
	// DAUTH_OSS_PREFIX 是旧名字，保留兼容；新名字是 DAUTH_OSS_ROOT_DIR。
	ossRootDir := strings.Trim(
		firstNonEmpty(env("DAUTH_OSS_ROOT_DIR", ""), env("DAUTH_OSS_PREFIX", ""), "uploads"),
		"/",
	)
	if ossRootDir == "" {
		ossRootDir = "uploads"
	}
	// 头像统一追加的图片处理后缀，默认阿里云 160x160 正方形裁剪并转 WebP。
	ossAvatarSuffix := strings.TrimSpace(env("DAUTH_OSS_AVATAR_SUFFIX", "?x-oss-process=image/resize,m_fill,w_160,h_160"))
	if ossAvatarSuffix != "" {
		if !strings.HasPrefix(ossAvatarSuffix, "?") {
			ossAvatarSuffix = "?" + ossAvatarSuffix
		}
		// 无论上传的是什么格式（jpeg/png/webp），对外一律输出 WebP。老部署的
		// .env 里存的是不含 format 的后缀，在这里统一补齐，改代码即可生效，
		// 不必逐台改配置。若要输出别的格式，显式写 format,xxx 即可（不覆盖）。
		ossAvatarSuffix = ensureWebPFormat(ossAvatarSuffix)
	}

	return &Config{
		Env:                      firstNonEmpty(env("DAUTH_ENV", ""), env("APP_ENV", ""), "dev"),
		HTTPAddr:                 httpAddr,
		PublicURL:                strings.TrimRight(publicURL, "/"),
		WebOrigin:                webOrigin,
		PostgresDSN:              dsn,
		RedisAddr:                redisAddr,
		RedisPassword:            env("DAUTH_REDIS_PASSWORD", env("REDIS_PASSWORD", "")),
		RedisDB:                  envInt("DAUTH_REDIS_DB", envInt("REDIS_DB", 0)),
		CookieDomain:             env("DAUTH_COOKIE_DOMAIN", ""),
		CookieSecure:             envBool("DAUTH_COOKIE_SECURE", false),
		CookieName:               env("DAUTH_COOKIE_NAME", "dauth_access"),
		CookieRefreshName:        env("DAUTH_COOKIE_REFRESH_NAME", "dauth_refresh"),
		CookieRefreshPath:        env("DAUTH_COOKIE_REFRESH_PATH", "/v1/auth"),
		AllowedOrigins:           origins,
		ReturnOrigins:            returnOrigins,
		JWTIssuer:                firstNonEmpty(env("DAUTH_JWT_ISSUER", ""), strings.TrimRight(publicURL, "/")),
		JWTAlg:                   env("DAUTH_JWT_ALG", env("JWT_ALG", "")),
		JWTSecret:                firstNonEmpty(env("DAUTH_JWT_SECRET", ""), env("JWT_SECRET", "")),
		JWTPrivateKeyPath:        env("DAUTH_JWT_PRIVATE_KEY_PATH", ""),
		JWTAccessTTL:             envDuration("DAUTH_JWT_ACCESS_TTL", time.Hour),
		JWTRefreshTTL:            envDuration("DAUTH_JWT_REFRESH_TTL", 30*24*time.Hour),
		UserCacheTTL:             envDuration("DAUTH_USER_CACHE_TTL", 60*time.Second),
		InitAdminPhone:           env("DAUTH_INIT_ADMIN_PHONE", ""),
		InitAdminEmail:           strings.ToLower(strings.TrimSpace(env("DAUTH_INIT_ADMIN_EMAIL", ""))),
		CodeTTL:                  envDuration("DAUTH_CODE_TTL", 5*time.Minute),
		CodeCooldown:             envDuration("DAUTH_CODE_COOLDOWN", 60*time.Second),
		CodePerTargetHr:          envInt("DAUTH_CODE_PER_TARGET_HOUR", 10),
		CodePerIPMinute:          envInt("DAUTH_CODE_PER_IP_MINUTE", 10),
		CodePerIPHour:            envInt("DAUTH_CODE_PER_IP_HOUR", 100),
		SMSGlobalHour:            envInt("DAUTH_SMS_GLOBAL_HOUR", 500),
		SMSGlobalDay:             envInt("DAUTH_SMS_GLOBAL_DAY", 5000),
		EmailGlobalHour:          envInt("DAUTH_EMAIL_GLOBAL_HOUR", 500),
		EmailGlobalDay:           envInt("DAUTH_EMAIL_GLOBAL_DAY", 5000),
		EmailRegisterEnabled:   envBool("DAUTH_EMAIL_REGISTER_ENABLED", true),
		PasswordResetEnabled:   envBool("DAUTH_PASSWORD_RESET_ENABLED", true),
		SMSAutoRegisterEnabled: envBool("DAUTH_SMS_AUTO_REGISTER_ENABLED", true),
		EmailBlockedDomains:    splitCSV(env("DAUTH_EMAIL_BLOCKED_DOMAINS", "")),
		CaptchaEnabled:           envBool("DAUTH_CAPTCHA_ENABLED", false),
		CaptchaEmailEnabled:      envBool("DAUTH_CAPTCHA_EMAIL_ENABLED", envBool("DAUTH_CAPTCHA_ENABLED", false)),
		CaptchaSmsEnabled:        envBool("DAUTH_CAPTCHA_SMS_ENABLED", envBool("DAUTH_CAPTCHA_ENABLED", false)),
		CaptchaSceneID:           strings.TrimSpace(env("DAUTH_CAPTCHA_SCENE_ID", "")),
		CaptchaPrefix:            strings.TrimSpace(env("DAUTH_CAPTCHA_PREFIX", "")),
		CaptchaFailOpen:          envBool("DAUTH_CAPTCHA_FAIL_OPEN", false),
		CaptchaEndpoint:          env("DAUTH_CAPTCHA_ENDPOINT", "captcha.cn-shanghai.aliyuncs.com"),
		CaptchaTimeout:           envDuration("DAUTH_CAPTCHA_TIMEOUT", 5*time.Second),
		AuthLoginPerIPMinute:     envInt("DAUTH_AUTH_LOGIN_PER_IP_MINUTE", 10),
		AuthLoginPerIPHour:       envInt("DAUTH_AUTH_LOGIN_PER_IP_HOUR", 60),
		AuthSensitivePerIPMinute: envInt("DAUTH_AUTH_SENSITIVE_PER_IP_MINUTE", 5),
		AuthSensitivePerIPHour:   envInt("DAUTH_AUTH_SENSITIVE_PER_IP_HOUR", 30),
		AuthWechatPerIPMinute:    envInt("DAUTH_AUTH_WECHAT_PER_IP_MINUTE", 30),
		AuthWechatPerIPHour:      envInt("DAUTH_AUTH_WECHAT_PER_IP_HOUR", 300),
		AuthFailLimit:            envInt("DAUTH_AUTH_FAIL_LIMIT", 10),
		AuthBanBase:              envDuration("DAUTH_AUTH_BAN_BASE", 15*time.Minute),
		AuthBanMax:               envDuration("DAUTH_AUTH_BAN_MAX", 6*time.Hour),
		AuthTargetFailLimit:      envInt("DAUTH_AUTH_TARGET_FAIL_LIMIT", 10),
		AuthTargetLock:           envDuration("DAUTH_AUTH_TARGET_LOCK", time.Hour),
		TrustedProxies:           splitCSV(env("DAUTH_TRUSTED_PROXIES", "127.0.0.1,::1")),
		MasterKey:                env("DAUTH_MASTER_KEY", "dev-master-key-change-me-32b!!!!!!!!"),
		WechatMock:               envBool("DAUTH_WECHAT_MOCK", false),
		AliyunAccessKeyID:        aliyunKeyID,
		AliyunAccessKeySecret:    aliyunKeySecret,
		AliyunSMSAccessKeyID:     smsKeyID,
		AliyunSMSAccessKeySecret: smsKeySecret,
		AliyunDMAccessKeyID:      dmKeyID,
		AliyunDMAccessKeySecret:  dmKeySecret,
		CaptchaAccessKeyID:       captchaKeyID,
		CaptchaAccessKeySecret:   captchaKeySecret,
		OSSAccessKeyID:           ossKeyID,
		OSSAccessKeySecret:       ossKeySecret,
		SMSSignName:              env("DAUTH_ALIYUN_SMS_SIGN_NAME", ""),
		SMSTemplateLogin:         env("DAUTH_ALIYUN_SMS_TEMPLATE_LOGIN", ""),
		SMSTemplateBind:          env("DAUTH_ALIYUN_SMS_TEMPLATE_BIND", ""),
		SMSTemplateReset:         env("DAUTH_ALIYUN_SMS_TEMPLATE_RESET", ""),
		DMAccount:                env("DAUTH_ALIYUN_DM_ACCOUNT", ""),
		DMFromAlias:              env("DAUTH_ALIYUN_DM_FROM_ALIAS", "d-auth"),
		DMRegion:                 env("DAUTH_ALIYUN_DM_REGION", "cn-hangzhou"),
		OSSEndpoint:              env("DAUTH_OSS_ENDPOINT", ""),
		OSSBucket:                env("DAUTH_OSS_BUCKET", ""),
		OSSCDNBase:               strings.TrimRight(env("DAUTH_OSS_CDN_BASE", "http://localhost:8682/static"), "/"),
		OSSRootDir:               ossRootDir,
		OSSAvatarSuffix:          ossAvatarSuffix,
		DemoLoginUserIDs:         splitCSV(env("DAUTH_DEMO_LOGIN_USER_IDS", "")),
		DemoLoginPool:            strings.TrimSpace(env("DAUTH_DEMO_LOGIN_POOL", "seed%@x-rv.com")),
	}
}

func (c *Config) IsDev() bool { return c.Env != "prod" && c.Env != "production" }

func (c *Config) UseMockSMS() bool {
	return c.AliyunSMSAccessKeyID == "" || c.SMSSignName == ""
}

func (c *Config) UseMockMail() bool {
	return c.AliyunDMAccessKeyID == "" || c.DMAccount == ""
}

func (c *Config) UseMockOSS() bool {
	return c.OSSEndpoint == "" || c.OSSBucket == "" || c.OSSAccessKeyID == ""
}

// AvatarURL 返回头像的公开访问地址，并按 OSSAvatarSuffix 追加图片处理后缀。
// objectKey 为空返回空串；已是完整 URL 的键原样返回（不追加后缀，避免影响外部地址）。
func (c *Config) AvatarURL(objectKey string) string {
	if objectKey == "" {
		return ""
	}
	if strings.HasPrefix(objectKey, "http://") || strings.HasPrefix(objectKey, "https://") {
		return objectKey
	}
	u := strings.TrimRight(c.OSSCDNBase, "/") + "/" + strings.TrimPrefix(objectKey, "/")
	if c.OSSAvatarSuffix != "" {
		u += c.OSSAvatarSuffix
	}
	return u
}

// ensureWebPFormat 保证阿里云图片处理后缀里带有 /format,webp，让对外头像
// 恒为 WebP。传入的后缀形如 "?x-oss-process=image/resize,..."。
//
// 已显式声明 format 的一律尊重（可能就是要 png/jpeg）；不是 x-oss-process
// 的自定义后缀（如 CDN 自己的查询参数）不碰，避免拼出无效地址。
func ensureWebPFormat(suffix string) string {
	const key = "x-oss-process="
	if !strings.Contains(suffix, key) || strings.Contains(suffix, "format,") {
		return suffix
	}
	return suffix + "/format,webp"
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func env(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

func envInt(key string, fallback int) int {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return fallback
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return fallback
	}
	return n
}

func envBool(key string, fallback bool) bool {
	v := strings.ToLower(strings.TrimSpace(os.Getenv(key)))
	if v == "" {
		return fallback
	}
	return v == "1" || v == "true" || v == "yes"
}

func envDuration(key string, fallback time.Duration) time.Duration {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return fallback
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		return fallback
	}
	return d
}

func splitCSV(s string) []string {
	parts := strings.Split(s, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

func loadDotEnv() error {
	candidates := []string{".env", "../.env", "../../.env"}
	for _, p := range candidates {
		if _, err := os.Stat(p); err == nil {
			return godotenv.Load(p)
		}
	}
	return nil
}
