package auth

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"math/rand"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jianboolee/d-auth/internal/apperr"
	"github.com/jianboolee/d-auth/internal/config"
	"github.com/jianboolee/d-auth/internal/idgen"
	"github.com/jianboolee/d-auth/internal/infra/mailer"
	"github.com/jianboolee/d-auth/internal/infra/password"
	"github.com/jianboolee/d-auth/internal/infra/secret"
	"github.com/jianboolee/d-auth/internal/infra/sms"
	"github.com/jianboolee/d-auth/internal/infra/tokens"
	"github.com/jianboolee/d-auth/internal/infra/wechat"
	"github.com/jianboolee/d-auth/internal/models"
	"github.com/jianboolee/d-auth/internal/modules/codes"
	"github.com/jianboolee/d-auth/internal/modules/dto"
	"github.com/jianboolee/d-auth/internal/modules/sessionstore"
	"github.com/jianboolee/d-auth/internal/modules/store"
	"github.com/jianboolee/d-auth/internal/modules/usercache"
	"github.com/jianboolee/d-auth/internal/normalize"
	"github.com/redis/go-redis/v9"
	"gorm.io/gorm"
)

type Service struct {
	cfg   *config.Config
	store *store.Store
	codes *codes.Service
	sms   sms.Sender
	mail  mailer.Sender
	jwt   *tokens.Manager
	// wxResolver 按 client 的凭据选实现（真实微信 / Mock）—— 见 wechat.Resolver。
	wxResolver *wechat.Resolver
	rdb        *redis.Client
	sessions   *sessionstore.Store
	// cache 缓存组装好的用户资料。登录会更新 last_login_at、提升超管会改角色，
	// 两处都要让缓存失效，否则 internal 接口会返回陈旧的「最近登录时间」。
	cache *usercache.Cache
}

func New(cfg *config.Config, st *store.Store, c *codes.Service, smsSender sms.Sender, mailSender mailer.Sender, jwt *tokens.Manager, wxResolver *wechat.Resolver, rdb *redis.Client, sessions *sessionstore.Store, cache *usercache.Cache) *Service {
	return &Service{cfg: cfg, store: st, codes: c, sms: smsSender, mail: mailSender, jwt: jwt, wxResolver: wxResolver, rdb: rdb, sessions: sessions, cache: cache}
}

type LoginMeta struct {
	IP        string
	UserAgent string
	ClientKey string
}

// 各渠道允许的验证码场景，只列出服务端真正会 Verify 的场景。
//
// scene 会进入验证码 key 与短信模板选择，必须白名单化：否则攻击者可以对同一个
// 号码不断更换 scene，每次拿到一份新的限流配额，而未知 scene 仍会发出真实短信。
//
// 注意：若要新增「短信重置密码」，需把 reset_password 加到 smsScenes，
// 否则会被当成非法场景拒绝。
var (
	smsScenes = map[string]struct{}{
		"login":      {},
		"bind_phone": {},
		// delete_account：注销账号前验证当前手机号。让「手机丢了但登录态还在」
		// 的人无法直接抹掉账号，需要证明自己掌握绑定的号码。
		"delete_account": {},
	}
	emailScenes = map[string]struct{}{
		"register":       {},
		"reset_password": {},
		"bind_email":     {},
	}
)

func sceneAllowed(allowed map[string]struct{}, scene, fallback string) (string, bool) {
	if scene == "" {
		scene = fallback
	}
	if _, ok := allowed[scene]; !ok {
		return "", false
	}
	return scene, true
}

func (s *Service) SendSMS(ctx context.Context, phoneRaw, scene, ip string) (string, error) {
	phone, ok := normalize.Phone(phoneRaw)
	if !ok {
		return "", apperr.New(apperr.ErrInvalidArgument, "INVALID_PHONE", "手机号不正确")
	}
	scene, ok = sceneAllowed(smsScenes, scene, "login")
	if !ok {
		return "", apperr.New(apperr.ErrInvalidArgument, "INVALID_SCENE", "不支持的场景")
	}
	code, err := s.codes.Issue(ctx, codes.IssueInput{Scene: scene, Target: phone, IP: ip, Channel: "sms"})
	if err != nil {
		return "", err
	}
	slog.Info("verification code sent", "channel", "sms", "scene", scene,
		"target", normalize.MaskTarget(phone), "ip", ip)
	s.logDevCode("sms", phone, scene, code)
	if err := s.sms.Send(ctx, phone, code, scene); err != nil {
		return "", apperr.New(err, "SMS_FAILED", "短信发送失败")
	}
	return code, nil
}

// SendSMSForUser 给指定用户「当前绑定」的手机号发验证码。
//
// 号码由服务端解析，前端只传 userID：/v1/me 返回的手机号是脱敏的
// （138****8000），前端拿不到真实号码，也无法把它交给 SendSMS。
// 供 delete_account 这类「证明自己掌握绑定号码」的场景使用。
func (s *Service) SendSMSForUser(ctx context.Context, userID, scene, ip string) (string, error) {
	idents, err := s.store.IdentitiesOf(userID)
	if err != nil {
		return "", err
	}
	phone := ""
	for _, id := range idents {
		if id.Type == models.IdentityPhone {
			phone = id.Identifier
			break
		}
	}
	if phone == "" {
		return "", apperr.New(apperr.ErrInvalidArgument, "NO_PHONE", "未绑定手机号")
	}
	return s.SendSMS(ctx, phone, scene, ip)
}

func (s *Service) SMSLogin(ctx context.Context, phoneRaw, code string, meta LoginMeta) (*dto.TokenResult, error) {
	phone, ok := normalize.Phone(phoneRaw)
	if !ok {
		return nil, apperr.New(apperr.ErrInvalidArgument, "INVALID_PHONE", "手机号不正确")
	}
	if err := s.codes.Verify(ctx, "login", phone, code); err != nil {
		return nil, err
	}
	// 自动建号关停时（DAUTH_SMS_AUTO_REGISTER_ENABLED=false），未注册手机号
	// 返回 INVALID_CREDENTIALS。存在性判定在验码之后，枚举仍需先持有该号的
	// 有效验证码，不构成免费枚举口。
	if !s.cfg.SMSAutoRegisterEnabled {
		ident, err := s.store.FindIdentity(models.IdentityPhone, phone)
		if err != nil {
			return nil, apperr.New(apperr.ErrUnauthorized, "INVALID_CREDENTIALS", "该手机号未注册或已停用")
		}
		user, err := s.store.UserByID(ident.UserID)
		if err != nil {
			return nil, err
		}
		return s.issueToken(user, meta, false)
	}
	user, created, err := s.findOrCreateByIdentity(models.IdentityPhone, phone, normalize.MaskPhoneDisplay(phone))
	if err != nil {
		return nil, err
	}
	return s.issueToken(user, meta, created)
}

func (s *Service) SendEmail(ctx context.Context, emailRaw, scene, ip string) (string, error) {
	email, ok := normalize.Email(emailRaw)
	if !ok {
		return "", apperr.New(apperr.ErrInvalidArgument, "INVALID_EMAIL", "邮箱不正确")
	}
	if normalize.EmailDomainBlocked(email, s.cfg.EmailBlockedDomains) {
		slog.Warn("disposable email domain blocked", "target", normalize.MaskTarget(email), "ip", ip)
		return "", apperr.New(apperr.ErrInvalidArgument, "EMAIL_DOMAIN_BLOCKED", "该邮箱域名暂不支持，请使用常用邮箱")
	}
	scene, ok = sceneAllowed(emailScenes, scene, "register")
	if !ok {
		return "", apperr.New(apperr.ErrInvalidArgument, "INVALID_SCENE", "不支持的场景")
	}
	code, err := s.codes.Issue(ctx, codes.IssueInput{Scene: scene, Target: email, IP: ip, Channel: "email"})
	if err != nil {
		return "", err
	}
	slog.Info("verification code sent", "channel", "email", "scene", scene,
		"target", normalize.MaskTarget(email), "ip", ip)
	s.logDevCode("email", email, scene, code)
	if err := s.mail.SendCode(ctx, email, code, scene); err != nil {
		return "", apperr.New(err, "MAIL_FAILED", "邮件发送失败")
	}
	return code, nil
}

func (s *Service) EmailRegister(ctx context.Context, emailRaw, code, pass, nickname string, meta LoginMeta) (*dto.TokenResult, error) {
	email, ok := normalize.Email(emailRaw)
	if !ok {
		return nil, apperr.New(apperr.ErrInvalidArgument, "INVALID_EMAIL", "邮箱不正确")
	}
	// 与 SendEmail 双重拦截：即使攻击者绕过发码端点直接拿旧码注册，也挡在这里。
	if normalize.EmailDomainBlocked(email, s.cfg.EmailBlockedDomains) {
		return nil, apperr.New(apperr.ErrInvalidArgument, "EMAIL_DOMAIN_BLOCKED", "该邮箱域名暂不支持，请使用常用邮箱")
	}
	if !password.ValidPlain(pass) {
		return nil, apperr.New(apperr.ErrInvalidArgument, "WEAK_PASSWORD", "密码至少 8 位")
	}
	if err := s.codes.Verify(ctx, "register", email, code); err != nil {
		return nil, err
	}
	if _, err := s.store.FindIdentity(models.IdentityEmail, email); err == nil {
		return nil, apperr.New(apperr.ErrEmailTaken, "EMAIL_TAKEN", "邮箱已被注册")
	} else if !errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, err
	}
	hash, err := password.Hash(pass)
	if err != nil {
		return nil, err
	}
	if nickname == "" {
		nickname = defaultNickname("用户", email)
	}
	now := time.Now()
	var user models.User
	err = s.store.DB.Transaction(func(tx *gorm.DB) error {
		user = models.User{Nickname: nickname, PasswordHash: &hash, Status: models.StatusActive}
		if err := s.store.CreateUser(tx, &user, models.RoleUser); err != nil {
			return err
		}
		return s.store.AddIdentity(tx, &models.Identity{
			UserID: user.ID, Type: models.IdentityEmail, Identifier: email, VerifiedAt: &now,
		})
	})
	if err != nil {
		return nil, err
	}
	s.maybePromoteAdmin(&user, "", email)
	return s.issueToken(&user, meta, true)
}

// PasswordLogin 用手机号或邮箱 + 密码登录。密码属于账号本身，因此绑定了手机号的
// 账号可以用任一已绑定标识登录。仅短信登录创建的账号没有设置密码，会返回凭据错误。
func (s *Service) PasswordLogin(_ context.Context, identifierRaw, pass string, meta LoginMeta) (*dto.TokenResult, error) {
	// 用 PasswordIdentifier 而不是 Identifier：密码登录不发验证码、也不建号，
	// 因此允许后台建的 12x 虚拟号用它登录（虚拟号收不到短信，只能走这条路）。
	typ, identifier, ok := normalize.PasswordIdentifier(identifierRaw)
	if !ok {
		return nil, apperr.New(apperr.ErrInvalidArgument, "INVALID_IDENTIFIER", "请输入正确的手机号或邮箱")
	}
	return s.passwordLoginByIdentity(typ, identifier, pass, meta)
}

func (s *Service) EmailLogin(_ context.Context, emailRaw, pass string, meta LoginMeta) (*dto.TokenResult, error) {
	email, ok := normalize.Email(emailRaw)
	if !ok {
		return nil, apperr.New(apperr.ErrInvalidArgument, "INVALID_EMAIL", "邮箱不正确")
	}
	return s.passwordLoginByIdentity(models.IdentityEmail, email, pass, meta)
}

// passwordLoginByIdentity 是密码登录的共用实现：按标识找到账号后校验密码。
// 找不到标识与密码错误返回同一种错误，避免暴露某个手机号/邮箱是否已注册。
func (s *Service) passwordLoginByIdentity(typ, identifier, pass string, meta LoginMeta) (*dto.TokenResult, error) {
	invalid := apperr.New(apperr.ErrUnauthorized, "INVALID_CREDENTIALS", "账号或密码不正确")
	ident, err := s.store.FindIdentity(typ, identifier)
	if err != nil {
		return nil, invalid
	}
	user, err := s.store.UserByID(ident.UserID)
	if err != nil {
		return nil, err
	}
	if user.PasswordHash == nil || !password.Verify(pass, *user.PasswordHash) {
		return nil, invalid
	}
	// 密码登录只校验已有账号，绝不建号，因此 is_new_user 恒为 false。
	return s.issueToken(user, meta, false)
}

func (s *Service) ForgotPassword(ctx context.Context, emailRaw, ip string) error {
	email, ok := normalize.Email(emailRaw)
	if !ok {
		return apperr.New(apperr.ErrInvalidArgument, "INVALID_EMAIL", "邮箱不正确")
	}
	if _, err := s.store.FindIdentity(models.IdentityEmail, email); err != nil {
		return nil
	}
	_, err := s.SendEmail(ctx, email, "reset_password", ip)
	return err
}

func (s *Service) ResetPassword(ctx context.Context, emailRaw, code, pass string) error {
	email, ok := normalize.Email(emailRaw)
	if !ok {
		return apperr.New(apperr.ErrInvalidArgument, "INVALID_EMAIL", "邮箱不正确")
	}
	if !password.ValidPlain(pass) {
		return apperr.New(apperr.ErrInvalidArgument, "WEAK_PASSWORD", "密码至少 8 位")
	}
	if err := s.codes.Verify(ctx, "reset_password", email, code); err != nil {
		return err
	}
	ident, err := s.store.FindIdentity(models.IdentityEmail, email)
	if err != nil {
		return apperr.New(apperr.ErrNotFound, "NOT_FOUND", "账号不存在")
	}
	hash, err := password.Hash(pass)
	if err != nil {
		return err
	}
	if err := s.store.DB.Model(&models.User{}).Where("id = ?", ident.UserID).Updates(map[string]any{
		"password_hash": hash, "updated_at": time.Now(),
	}).Error; err != nil {
		return err
	}
	return s.revokeUserSessions(ident.UserID, "")
}

// Refresh 用一枚 refresh token 换新的 access token，并轮换 refresh。
//
// 会话是否可续期完全由 Redis 白名单裁决（fail-closed）：命中才发新 token，
// 未命中（不存在/已过期/已吊销）统一返回「登录已失效」。轮换是原子的，
// 并发用同一枚旧 refresh 时只有一个成功。
func (s *Service) Refresh(refreshToken string, meta LoginMeta) (*dto.TokenResult, error) {
	if refreshToken == "" {
		return nil, apperr.New(apperr.ErrUnauthorized, "UNAUTHORIZED", "未登录")
	}
	// 先轮换（旧键删、新键写），拿到旧记录里的归属信息。
	// 轮换失败即视为无效 refresh，不区分原因。
	newRaw, err := secret.RandomToken(32)
	if err != nil {
		return nil, err
	}
	entry, err := s.sessions.Rotate(context.Background(), refreshToken, newRaw)
	if err != nil {
		return nil, apperr.New(apperr.ErrUnauthorized, "UNAUTHORIZED", "登录已失效")
	}
	user, err := s.store.UserByID(entry.UserID)
	if err != nil {
		return nil, apperr.New(apperr.ErrUnauthorized, "UNAUTHORIZED", "登录已失效")
	}
	if user.Status != models.StatusActive {
		return nil, apperr.New(apperr.ErrDisabled, "DISABLED", "账号已停用")
	}
	roles, _ := s.store.RoleCodes(user.ID)
	cid := uuid.Nil
	if entry.ClientID != "" {
		cid, _ = uuid.Parse(entry.ClientID)
	}
	access, _, err := s.jwt.Sign(user.ID, cid, roles)
	if err != nil {
		return nil, err
	}
	// 续期不可能是登录：账号在拿到 refresh 之前就已存在，is_new_user 恒为 false。
	return s.pack(user, roles, access, newRaw, false), nil
}

// RevokeSession 吊销一枚 refresh token（登出）。幂等：token 为空或本就不存在时
// 直接返回 nil。登出只「停止续期」，已签发的 access token 在 TTL 内仍可用。
func (s *Service) RevokeSession(refreshToken string) error {
	return s.sessions.RevokeByToken(context.Background(), refreshToken)
}

// wxImplName 给诊断日志用：返回实际使用的微信客户端实现名。
func wxImplName(c wechat.Client) string {
	switch c.(type) {
	case *wechat.Live:
		return "live"
	case *wechat.Mock:
		return "mock"
	}
	return "unknown"
}

// 微信扫码登录（WeChatQRStart / WeChatQRStatus / WeChatCallback / MockWeChatConfirm）
// 已于 2026-10-31 整组删除。理由：
//   - 前端从未接通：LoginPage 里只有一块占位灰块，没有任何地方调 wechatQrStart；
//   - 生产从未配置 web 应用的 AppID/Secret（两个环境变量都是空值）；
//   - 它带一整套 Mock/Live 双实现、Redis ticket 状态机与三条路由，
//     却一天都没有对外可用过 —— 留着只是让人误以为有这个能力。
//
// 现在微信登录只剩**小程序登录**一条路径（WeChatMini），凭据按 client 从库里读。

// maxMiniCodeLen 限制 jsCode 长度。真实微信 jsCode 约 32 字符，128 已很宽松；
// Mock 会把它拼进 openid 存库，不设上限等于允许往 identifier 里写任意长串。
const maxMiniCodeLen = 128

// mockWechatAllowed 判断「凭据不全时能否降级到 Mock 微信客户端」。
// dev 环境默认允许（本地调试小程序登录）；其它环境必须显式开启
// DAUTH_WECHAT_MOCK=true —— 否则生产上任何没配凭据的 client 都成了一个
// 「传个字符串就建号」的公开注册接口。
func (s *Service) mockWechatAllowed() bool {
	return s.cfg.IsDev() || s.cfg.WechatMock
}

func (s *Service) WeChatMini(ctx context.Context, clientKey, jsCode string, meta LoginMeta) (*dto.TokenResult, error) {
	clientKey = strings.TrimSpace(clientKey)
	if clientKey == "" {
		return nil, apperr.New(apperr.ErrInvalidArgument, "UNKNOWN_CLIENT", "未知应用")
	}
	// jsCode 是微信一次性的临时登录凭证（真实值长约 32 字符）。Mock 会把它
	// 原样拼进 openid，所以**必须先校验**：空串曾经能建出 identifier='mock-open-'
	// 的账号，超长串则可以直接把垃圾数据塞进 auth_identities.identifier。
	jsCode = strings.TrimSpace(jsCode)
	if jsCode == "" || len(jsCode) > maxMiniCodeLen {
		return nil, apperr.New(apperr.ErrInvalidArgument, "INVALID_CODE", "小程序登录凭证不正确")
	}
	cl, err := s.store.ClientByKey(clientKey)
	if err != nil {
		return nil, apperr.New(apperr.ErrInvalidArgument, "UNKNOWN_CLIENT", "未知应用")
	}
	secretPlain, err := secret.Decrypt(s.cfg.MasterKey, cl.WechatAppSecretEnc)
	if err != nil {
		return nil, err
	}
	// 凭据不全（appID 或 secret 缺一个）只能走 Mock，而 Mock 会把调用方随手传的
	// code 当成 openid 建号 —— 等于一个不需要任何验证的公开注册接口。所以：
	//   dev 环境（本地调试小程序登录）默认允许降级；
	//   生产默认拒绝，必须显式 DAUTH_WECHAT_MOCK=true 才降级（小程序还没申请
	//   凭据、又要先跑通登录链路的过渡期）。
	// 2026-12-19 的垃圾账号就是生产上悄悄降级 Mock 造出来的，见
	// docs/security-hardening.md。
	hasCredentials := cl.WechatAppID != "" && secretPlain != ""
	if !hasCredentials && !s.mockWechatAllowed() {
		slog.Warn("wechat mini login rejected: credentials not configured",
			"client", clientKey, "has_appid", cl.WechatAppID != "")
		return nil, apperr.New(apperr.ErrInvalidArgument, "WECHAT_NOT_CONFIGURED", "该应用未开通小程序登录")
	}
	// 按这个 client 的凭据选实现（2026-10-31 统一到数据库后）：
	//   配了 appID + secret → 真实微信
	//   没配              → Mock（仅 dev / 显式开启时，见上面的闸门）
	wx := s.wxResolver.For(cl.WechatAppID, secretPlain)
	// 一行诊断日志：排查"为什么登录走了真实微信/为什么报 WECHAT_FAILED"时，
	// 光看代码看不出这个 client 到底配没配凭据（凭据在库里、且 secret 是加密的）。
	// 只打"有没有配"与选中的实现，不打凭据本身。
	// 注意 has_secret 必须用补齐占位之前的真实值：以前这里先给空 secret 填了
	// "mock"，日志恒为 has_secret=true，反而掩盖了"没配凭据"这个关键事实。
	slog.Info("wechat mini login",
		"client", clientKey,
		"has_appid", cl.WechatAppID != "",
		"has_secret", secretPlain != "",
		"impl", wxImplName(wx))
	// 走 Mock 时给 secret 一个非空占位：Mock 不看它，但空串会让日志里的调用
	// 看起来像配置错误。真实微信那条路上 secret 一定非空。
	if secretPlain == "" {
		secretPlain = "mock"
	}
	info, err := wx.MiniCode2Session(ctx, cl.WechatAppID, secretPlain, jsCode)
	if err != nil {
		// 原始错误一定要进日志：微信那边返回什么（invalid code / invalid appid /
		// secret 不匹配）是排查登录失败的唯一线索，而回给客户端的
		// WECHAT_FAILED 为了不泄露内部细节已经把它抹平了。
		slog.Warn("wechat mini code2session failed",
			"client", clientKey, "err", err.Error())
		return nil, apperr.New(err, "WECHAT_FAILED", "小程序登录失败")
	}
	info.AppID = cl.WechatAppID
	user, created, err := s.upsertWechatUser(models.IdentityWechatMini, info)
	if err != nil {
		return nil, err
	}
	meta.ClientKey = clientKey
	return s.issueToken(user, meta, created)
}

func (s *Service) JWKS() map[string]any { return s.jwt.JWKS() }

func (s *Service) ParseAccess(token string) (*tokens.Claims, error) {
	return s.jwt.Parse(token)
}

// findOrCreateByIdentity 按「标识类型 + 标识」找到账号，找不到就建号。
// 第二个返回值表示本次调用是否真的建了号——调用方要拿它填 is_new_user，
// 不能用创建时间之类的间接指标去猜。
func (s *Service) findOrCreateByIdentity(typ, identifier, nickname string) (*models.User, bool, error) {
	ident, err := s.store.FindIdentity(typ, identifier)
	if err == nil {
		user, uerr := s.store.UserByID(ident.UserID)
		return user, false, uerr
	}
	if !errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, false, err
	}
	now := time.Now()
	var user models.User
	err = s.store.DB.Transaction(func(tx *gorm.DB) error {
		user = models.User{Nickname: nickname, Status: models.StatusActive}
		if err := s.store.CreateUser(tx, &user, models.RoleUser); err != nil {
			return err
		}
		return s.store.AddIdentity(tx, &models.Identity{
			UserID: user.ID, Type: typ, Identifier: identifier, VerifiedAt: &now,
		})
	})
	if err != nil {
		return nil, false, err
	}
	phone, email := "", ""
	if typ == models.IdentityPhone {
		phone = identifier
	}
	if typ == models.IdentityEmail {
		email = identifier
	}
	s.maybePromoteAdmin(&user, phone, email)
	return &user, true, nil
}

// upsertWechatUser 同上：第二个返回值是「本次是否建号」。
func (s *Service) upsertWechatUser(typ string, info wechat.UserInfo) (*models.User, bool, error) {
	ident, err := s.store.FindWechat(info.UnionID, info.AppID, info.OpenID)
	if err == nil {
		user, uerr := s.store.UserByID(ident.UserID)
		return user, false, uerr
	}
	if !errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, false, err
	}
	now := time.Now()
	identifier := info.OpenID
	if info.AppID != "" {
		identifier = info.AppID + ":" + info.OpenID
	}
	extra := models.JSONMap{"union_id": info.UnionID, "app_id": info.AppID}
	var user models.User
	err = s.store.DB.Transaction(func(tx *gorm.DB) error {
		user = models.User{Nickname: "微信用户", Status: models.StatusActive}
		if err := s.store.CreateUser(tx, &user, models.RoleUser); err != nil {
			return err
		}
		return s.store.AddIdentity(tx, &models.Identity{
			UserID: user.ID, Type: typ, Identifier: identifier, Extra: extra, VerifiedAt: &now,
		})
	})
	if err != nil {
		return nil, false, err
	}
	return &user, true, nil
}

// issueToken 完成一次登录：签发 access JWT 并把 refresh token 登记进 Redis 白名单。
// 不再写任何会话表——会话状态只存在于 Redis。
//
// isNewUser 由建号那一步给出（见 findOrCreateByIdentity / upsertWechatUser），
// 这里只负责透传，不要在这里用创建时间反推。
func (s *Service) issueToken(user *models.User, meta LoginMeta, isNewUser bool) (*dto.TokenResult, error) {
	if user.Status != models.StatusActive {
		return nil, apperr.New(apperr.ErrDisabled, "DISABLED", "账号已停用")
	}
	// 演示登录：触发账号完成真实鉴权后，把签发的登录态替换成种子池里随机一个
	// 用户。替换发生在登记会话/签 JWT 之前，因此 refresh 续期、/v1/me、下游验签
	// 全部自然落在种子身份上。未配置或池为空时原样放行，不影响正常登录。
	if seed := s.demoLoginSeed(user); seed != nil {
		slog.Info("demo login: issued seed identity", "trigger_user", user.ID, "seed_user", seed.ID, "seed_nickname", seed.Nickname)
		user = seed
		isNewUser = false
	}
	// 没有会话存储就无法登记 refresh，等于发不出可续期的会话。生产环境必须配好
	// Redis；这里显式挡下（非 coded 错误 → 500），而不是静默发一枚永远续不了期的
	// access token。
	if s.sessions == nil {
		return nil, fmt.Errorf("sessionstore not configured")
	}
	if meta.ClientKey == "" {
		meta.ClientKey = models.ClientKeyConsole
	}
	var clientID *uuid.UUID
	if cl, err := s.store.ClientByKey(meta.ClientKey); err == nil {
		id := cl.ID
		clientID = &id
	}
	refreshRaw, err := secret.RandomToken(32)
	if err != nil {
		return nil, err
	}
	cid := uuid.Nil
	entry := sessionstore.Entry{UserID: user.ID, Family: idgen.NewString()}
	if clientID != nil {
		cid = *clientID
		entry.ClientID = cid.String()
	}
	// 先登记 refresh 再签 access：若 Redis 不可用，这里直接失败（非 coded 错误 → 500），
	// 不会发出一枚「永远续不了期」的 access（fail-closed）。
	if err := s.sessions.Issue(context.Background(), refreshRaw, entry); err != nil {
		return nil, fmt.Errorf("session store issue: %w", err)
	}
	roles, _ := s.store.RoleCodes(user.ID)
	access, _, err := s.jwt.Sign(user.ID, cid, roles)
	if err != nil {
		return nil, err
	}
	now := time.Now()
	_ = s.store.DB.Model(user).Updates(map[string]any{"last_login_at": now, "last_login_ip": meta.IP, "updated_at": now}).Error
	user.LastLoginAt = &now
	// last_login_at 会出现在用户资料里，登录后必须让缓存失效。
	s.cache.Del(context.Background(), user.ID)
	return s.pack(user, roles, access, refreshRaw, isNewUser), nil
}

// demoLoginSeed 判断登录者是否为「演示登录」触发账号，是则从种子池随机取一个
// 用户返回；否则返回 nil（正常登录）。护栏：
//   - 未配置触发列表 → 关闭；
//   - 触发账号带管理角色 → 忽略该项（防止拿管理员当演示入口）；
//   - 池内只取 active 且无管理角色的用户（store.DemoPoolUsers 已过滤）；
//   - 池为空或查询出错 → 回退正常登录，不挡登录。
func (s *Service) demoLoginSeed(user *models.User) *models.User {
	if len(s.cfg.DemoLoginUserIDs) == 0 {
		return nil
	}
	trigger := false
	for _, id := range s.cfg.DemoLoginUserIDs {
		if id == user.ID {
			trigger = true
			break
		}
	}
	if !trigger {
		return nil
	}
	roles, _ := s.store.RoleCodes(user.ID)
	if dto.IsAdminRoles(roles) {
		slog.Warn("demo login: trigger user has admin role, ignored", "trigger_user", user.ID)
		return nil
	}
	pool, err := s.store.DemoPoolUsers(s.cfg.DemoLoginPool)
	if err != nil {
		slog.Warn("demo login: pool query failed, fallback to normal login", "err", err)
		return nil
	}
	if len(pool) == 0 {
		slog.Warn("demo login: seed pool empty, fallback to normal login", "pattern", s.cfg.DemoLoginPool)
		return nil
	}
	seed := pool[rand.Intn(len(pool))]
	return &seed
}

// pack 组装响应。isNewUser 由调用方给出：只有登录路径可能为 true，
// 续期（Refresh）永远是 false。
func (s *Service) pack(user *models.User, roles []string, access, refresh string, isNewUser bool) *dto.TokenResult {
	idents, _ := s.store.IdentitiesOf(user.ID)
	return &dto.TokenResult{
		AccessToken:  access,
		RefreshToken: refresh,
		TokenType:    "Bearer",
		ExpiresIn:    int(s.cfg.JWTAccessTTL.Seconds()),
		IsNewUser:    isNewUser,
		// 登录响应属于自助接口，手机号/邮箱脱敏后再返回。
		User: dto.Masked(dto.FromUser(user, roles, idents, s.cfg.AvatarURL)),
	}
}

// PublicUser 返回「本人视角」的用户信息，手机号/邮箱脱敏。
// 后台与 internal 接口不用它——那些走 admin.GetUser，保留明文供管理员核对与编辑。
func (s *Service) PublicUser(userID string) (dto.User, error) {
	user, err := s.store.UserByID(userID)
	if err != nil {
		return dto.User{}, err
	}
	roles, _ := s.store.RoleCodes(userID)
	idents, _ := s.store.IdentitiesOf(userID)
	return dto.Masked(dto.FromUser(user, roles, idents, s.cfg.AvatarURL)), nil
}

func (s *Service) maybePromoteAdmin(user *models.User, phone, email string) {
	wantPhone := s.cfg.InitAdminPhone
	wantEmail := s.cfg.InitAdminEmail
	if wantPhone == "" && wantEmail == "" {
		return
	}
	match := (wantPhone != "" && phone == wantPhone) || (wantEmail != "" && email == wantEmail)
	if !match {
		return
	}
	var n int64
	s.store.DB.Raw(`SELECT COUNT(1) FROM auth_user_roles ur JOIN auth_roles r ON r.id = ur.role_id WHERE r.code = 'superadmin'`).Scan(&n)
	if n > 0 {
		return
	}
	_ = s.store.AddRoles(nil, user.ID, models.RoleSuperAdmin, models.RoleAdmin)
	// 角色变了，缓存里的 is_admin / roles 立即作废。
	s.cache.Del(context.Background(), user.ID)
}

// RevokeUserSessions 供其它模块（改密、停用、注销）吊销某用户全部 refresh token。
// keepRaw 非空时保留该枚，用于「改密但留在当前设备」。
func (s *Service) RevokeUserSessions(userID, keepRaw string) error {
	return s.revokeUserSessions(userID, keepRaw)
}

// revokeUserSessions 吊销某用户的全部 refresh token（改密 / 重置密码 / 停用 / 注销），
// 即「停止续期」。keepRaw 非空时保留该枚（改密场景留下当前设备）。
// access token 在 TTL 内仍可用，这是纯验签方案的既定窗口。
func (s *Service) revokeUserSessions(userID, keepRaw string) error {
	return s.sessions.RevokeUserAllExcept(context.Background(), userID, keepRaw)
}

func defaultNickname(prefix, ident string) string {
	if len(ident) >= 4 {
		return prefix + ident[len(ident)-4:]
	}
	return prefix
}

func HashAPIKey(full string) string {
	sum := sha256.Sum256([]byte(full))
	return hex.EncodeToString(sum[:])
}

func (s *Service) Store() *store.Store { return s.store }

func ClientKeyFrom(header string) string {
	if header == "" {
		return models.ClientKeyConsole
	}
	return strings.TrimSpace(header)
}

func (s *Service) DebugCodeEnabled() bool { return s.cfg.IsDev() }

func (s *Service) logDevCode(channel, target, scene, code string) {
	if !s.DebugCodeEnabled() {
		return
	}
	slog.Info("dev verification code", "channel", channel, "target", target, "scene", scene, "code", code)
}

func DebugHashHint(scene, target, code string) string {
	return fmt.Sprintf("%s/%s", scene, target)
}
