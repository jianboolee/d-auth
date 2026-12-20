package app

import (
	"fmt"
	"log/slog"
	"os"
	"path/filepath"

	"github.com/gin-gonic/gin"
	"github.com/jianboolee/d-auth/internal/config"
	"github.com/jianboolee/d-auth/internal/httpx"
	"github.com/jianboolee/d-auth/internal/infra/captcha"
	"github.com/jianboolee/d-auth/internal/infra/database"
	"github.com/jianboolee/d-auth/internal/infra/mailer"
	"github.com/jianboolee/d-auth/internal/infra/ossstore"
	"github.com/jianboolee/d-auth/internal/infra/rdb"
	"github.com/jianboolee/d-auth/internal/infra/sms"
	"github.com/jianboolee/d-auth/internal/infra/tokens"
	"github.com/jianboolee/d-auth/internal/infra/wechat"
	"github.com/jianboolee/d-auth/internal/modules/admin"
	"github.com/jianboolee/d-auth/internal/modules/auth"
	"github.com/jianboolee/d-auth/internal/modules/authguard"
	"github.com/jianboolee/d-auth/internal/modules/codes"
	"github.com/jianboolee/d-auth/internal/modules/legal"
	"github.com/jianboolee/d-auth/internal/modules/profile"
	"github.com/jianboolee/d-auth/internal/modules/sessionstore"
	"github.com/jianboolee/d-auth/internal/modules/store"
	"github.com/jianboolee/d-auth/internal/modules/usercache"
	"github.com/jianboolee/d-auth/internal/modules/usersvc"
)

func New(cfg *config.Config) (*gin.Engine, error) {
	db, err := database.Open(cfg.PostgresDSN)
	if err != nil {
		return nil, err
	}
	migDir := findMigrations()
	if err := database.Migrate(db, migDir); err != nil {
		return nil, fmt.Errorf("migrate: %w", err)
	}
	redis, err := rdb.Open(cfg.RedisAddr, cfg.RedisPassword, cfg.RedisDB)
	if err != nil {
		return nil, err
	}
	jwt, err := tokens.NewManager(tokens.Options{
		Issuer:    cfg.JWTIssuer,
		Alg:       cfg.JWTAlg,
		Secret:    cfg.JWTSecret,
		KeyPath:   cfg.JWTPrivateKeyPath,
		AccessTTL: cfg.JWTAccessTTL,
		Dev:       cfg.IsDev(),
	})
	if err != nil {
		return nil, err
	}
	slog.Info("jwt signer ready", "alg", jwt.Alg())

	var smsSender sms.Sender = &sms.Mock{}
	if !cfg.UseMockSMS() {
		smsSender = sms.NewAliyun(cfg)
	} else {
		slog.Warn("using mock SMS sender")
	}
	var mailSender mailer.Sender = &mailer.Mock{}
	if !cfg.UseMockMail() {
		mailSender = mailer.NewAliyun(cfg)
	} else {
		slog.Warn("using mock mail sender")
	}
	var oss ossstore.Store = ossstore.NewMock(cfg)
	if !cfg.UseMockOSS() {
		oss = ossstore.NewAliyun(cfg)
	} else {
		slog.Warn("using local mock OSS")
	}
	// 微信客户端不再按环境变量二选一（2026-10-31）：
	// 凭据在 auth_clients 表里、每个应用一份，配了的走真实微信、没配的降级 Mock。
	// 所以这里只造一个 Resolver，判断推迟到「真的要用某个 client 登录」那一刻。
	wxResolver := wechat.NewResolver()

	st := store.New(db)
	userCache := usercache.New(redis, cfg.UserCacheTTL)
	if userCache.Enabled() {
		slog.Info("user profile cache enabled", "ttl", userCache.TTL())
	} else {
		slog.Info("user profile cache disabled")
	}
	codeSvc := codes.New(redis, codes.Options{
		TTL:             cfg.CodeTTL,
		Cooldown:        cfg.CodeCooldown,
		PerTargetHr:     cfg.CodePerTargetHr,
		PerIPMinute:     cfg.CodePerIPMinute,
		PerIPHour:       cfg.CodePerIPHour,
		SMSGlobalHour:   cfg.SMSGlobalHour,
		SMSGlobalDay:    cfg.SMSGlobalDay,
		EmailGlobalHour: cfg.EmailGlobalHour,
		EmailGlobalDay:  cfg.EmailGlobalDay,
	})
	// 发码端点人机验证（阿里云验证码 2.0）：生产走真实校验；dev 默认用 Mock
	// （固定 token dev-captcha-pass），但 dev 显式配了 AccessKey+SceneID 时同样
	// 走真实校验——本地联调真实验证码流程用。总开关 DAUTH_CAPTCHA_ENABLED
	// 默认关，关闭时行为与从前一致。
	captchaReal := !cfg.IsDev() || (cfg.CaptchaAccessKeyID != "" && cfg.CaptchaSceneID != "")
	var captchaVerifier captcha.Verifier = &captcha.Mock{}
	if captchaReal {
		captchaVerifier = captcha.NewAliyun(cfg.CaptchaAccessKeyID, cfg.CaptchaAccessKeySecret,
			cfg.CaptchaSceneID, cfg.CaptchaEndpoint, cfg.CaptchaTimeout)
	}
	if cfg.CaptchaEnabled {
		slog.Info("captcha enabled on code-send endpoints", "real_verifier", captchaReal, "fail_open", cfg.CaptchaFailOpen)
		if captchaReal && (cfg.CaptchaAccessKeyID == "" || cfg.CaptchaSceneID == "") {
			slog.Error("captcha enabled but AccessKey/SceneID missing: sends will fail closed",
				"has_ak", cfg.CaptchaAccessKeyID != "", "has_scene", cfg.CaptchaSceneID != "")
		}
	}
	// refresh token 白名单（会话状态）存 Redis。fail-closed：Redis 不可用时
	// 登录/续期直接失败，这与 usercache 的 fail-open 不同（那是可选缓存）。
	sessionStore := sessionstore.New(redis, cfg.JWTRefreshTTL)
	// 认证端点防爆破（验码/验密侧）：IP 频率限制 + 失败指数封禁 + 目标失败锁定。
	// 与发码限流（codes）互补；Redis 故障时 fail-open，不挡正常登录。
	guard := authguard.New(redis, authguard.Options{
		Login:           authguard.Tier{Name: authguard.TierLogin, PerMinute: cfg.AuthLoginPerIPMinute, PerHour: cfg.AuthLoginPerIPHour},
		Sensitive:       authguard.Tier{Name: authguard.TierSensitive, PerMinute: cfg.AuthSensitivePerIPMinute, PerHour: cfg.AuthSensitivePerIPHour},
		Wechat:          authguard.Tier{Name: authguard.TierWechat, PerMinute: cfg.AuthWechatPerIPMinute, PerHour: cfg.AuthWechatPerIPHour},
		FailLimit:       cfg.AuthFailLimit,
		BanBase:         cfg.AuthBanBase,
		BanMax:          cfg.AuthBanMax,
		TargetFailLimit: cfg.AuthTargetFailLimit,
		TargetLock:      cfg.AuthTargetLock,
	})
	authSvc := auth.New(cfg, st, codeSvc, smsSender, mailSender, jwt, wxResolver, redis, sessionStore, userCache)
	userSvc := usersvc.New(cfg, st, codeSvc, oss, authSvc, userCache)
	adminSvc := admin.New(cfg, st, sessionStore, userCache)
	legalSvc := legal.New(st)
	profileSvc := profile.New(cfg, st, userCache)
	return httpx.NewRouter(cfg, authSvc, userSvc, adminSvc, legalSvc, profileSvc, guard, captchaVerifier), nil
}

func findMigrations() string {
	candidates := []string{
		"migrations",
		filepath.Join("api", "migrations"),
		filepath.Join("..", "migrations"),
	}
	for _, c := range candidates {
		if st, err := os.Stat(c); err == nil && st.IsDir() {
			return c
		}
	}
	return "migrations"
}
