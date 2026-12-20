// Package authguard 给公开认证端点（短信登录、密码登录、注册、重置密码）提供
// 「验码/验密」侧的防线：IP 请求频率限制、失败指数封禁、目标维度失败锁定。
//
// 与 codes 包的分工：codes 限的是「发验证码」（防短信轰炸），authguard 限的是
// 「尝试验证」（防爆破）。发码限流管不到「不发码只试码」的请求，两者缺一不可。
//
// 设计约束（2026-12 安全加固，见 docs/security-hardening.md）：
//   - 不依赖「短信登录是否自动建号」：后续注册流程改造（短信登录不再自动注册、
//     注册走独立流程）不影响本模块——失败计数只认错误码，不查账号是否存在。
//   - Redis 故障时 fail-open（放行 + 告警日志）：限流是附加防线，不能让它把
//     全部登录挡死；真正的 fail-closed 点在会话存储（sessionstore）。
//   - BFF 代理场景 IP 会塌缩成子系统出口 IP（见 packages/gosdk README），
//     阈值需按真实流量调；任一次成功登录会清零该 IP 的失败计数，降低误封。
package authguard

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/jianboolee/d-auth/internal/apperr"
	"github.com/jianboolee/d-auth/internal/normalize"
	"github.com/redis/go-redis/v9"
)

// Tier 是一组端点的请求频率档位。login = 登录类；sensitive = 注册/重置密码类
// （更低的配额：这些端点被滥用时危害更大且正常用户频率更低）。
type Tier struct {
	Name      string
	PerMinute int
	PerHour   int
}

const (
	TierLogin = "login"
	// TierSensitive 是注册/重置密码类端点。TierWechat 是小程序登录：一次登录
	// 一个 code，正常频率低，但共享出口（企业网 NAT）下会塌缩成同一 IP，
	// 因此默认配额比 login 档略宽。
	TierSensitive = "sensitive"
	TierWechat    = "wechat"
)

type Options struct {
	Login     Tier
	Sensitive Tier
	Wechat    Tier
	// FailLimit 是同一 IP 累计认证失败多少次后触发封禁。
	FailLimit int
	// BanBase / BanMax：封禁时长按封禁次数指数增长（15m → 30m → 1h → …），封顶 BanMax。
	BanBase time.Duration
	BanMax  time.Duration
	// TargetFailLimit / TargetLock：同一目标（手机号/邮箱）1 小时内失败达到
	// TargetFailLimit 次后锁定 TargetLock。跨验证码生命周期计数，防分布式猜单号。
	TargetFailLimit int
	TargetLock      time.Duration
}

func (o Options) withDefaults() Options {
	if o.Login.PerMinute <= 0 {
		o.Login.PerMinute = 10
	}
	if o.Login.PerHour <= 0 {
		o.Login.PerHour = 60
	}
	if o.Sensitive.PerMinute <= 0 {
		o.Sensitive.PerMinute = 5
	}
	if o.Sensitive.PerHour <= 0 {
		o.Sensitive.PerHour = 30
	}
	if o.Wechat.PerMinute <= 0 {
		o.Wechat.PerMinute = 30
	}
	if o.Wechat.PerHour <= 0 {
		o.Wechat.PerHour = 300
	}
	if o.FailLimit <= 0 {
		o.FailLimit = 10
	}
	if o.BanBase <= 0 {
		o.BanBase = 15 * time.Minute
	}
	if o.BanMax <= 0 {
		o.BanMax = 6 * time.Hour
	}
	if o.TargetFailLimit <= 0 {
		o.TargetFailLimit = 10
	}
	if o.TargetLock <= 0 {
		o.TargetLock = time.Hour
	}
	return o
}

type Guard struct {
	rdb  *redis.Client
	opts Options
}

func New(rdb *redis.Client, opts Options) *Guard {
	return &Guard{rdb: rdb, opts: opts.withDefaults()}
}

func (g *Guard) tier(name string) Tier {
	switch name {
	case TierSensitive:
		return g.opts.Sensitive
	case TierWechat:
		return g.opts.Wechat
	}
	return g.opts.Login
}

// Check 在 credential 校验之前调用：封禁/锁定检查 + IP 频率限制。
// target 传请求里的原始手机号/邮箱/标识（内部规范化）；为空则跳过目标维度。
// 被拦时返回 429 语义的 coded 错误（AUTH_LOCKED / AUTH_TOO_MANY）。
// nil receiver 安全（未接线时直接放行），Redis 故障 fail-open。
func (g *Guard) Check(ctx context.Context, ip, target, tier string) error {
	if g == nil || g.rdb == nil {
		return nil
	}
	tgt := normalizeTarget(target)
	if ip != "" {
		banned, err := g.rdb.Exists(ctx, banKey(ip)).Result()
		if err != nil {
			slog.Warn("authguard: redis unavailable, fail-open", "op", "ban-check", "err", err)
			return nil
		}
		if banned > 0 {
			slog.Warn("authguard: banned ip rejected", "ip", ip, "tier", tier)
			return apperr.New(apperr.ErrRateLimited, "AUTH_LOCKED", "尝试过于频繁，请稍后再试")
		}
		t := g.tier(tier)
		hit, err := g.consumeRate(ctx, ip, t)
		if err != nil {
			slog.Warn("authguard: redis unavailable, fail-open", "op", "rate", "err", err)
			return nil
		}
		if hit != "" {
			slog.Warn("authguard: rate limited", "ip", ip, "tier", tier, "bucket", hit)
			return apperr.New(apperr.ErrRateLimited, "AUTH_TOO_MANY", "请求过于频繁，请稍后再试")
		}
	}
	if tgt != "" {
		locked, err := g.rdb.Exists(ctx, targetLockKey(tgt)).Result()
		if err != nil {
			slog.Warn("authguard: redis unavailable, fail-open", "op", "target-check", "err", err)
			return nil
		}
		if locked > 0 {
			slog.Warn("authguard: locked target rejected", "target", normalize.MaskTarget(tgt), "tier", tier)
			return apperr.New(apperr.ErrRateLimited, "AUTH_LOCKED", "尝试过于频繁，请稍后再试")
		}
	}
	return nil
}

// Report 在 credential 校验之后调用，按结果记账：
//   - err == nil：成功，清零该 IP 与目标的失败计数（共享出口下正常登录可自救）；
//   - INVALID_CODE / CODE_LOCKED / INVALID_CREDENTIALS：认证失败，累计并可能触发封禁/锁定；
//   - 其它错误（参数错误、手机号已绑定、发码限流等）：不算认证失败，不计数。
//
// nil receiver 安全。计数失败只打日志，不影响主流程响应。
func (g *Guard) Report(ctx context.Context, ip, target string, err error) {
	if g == nil || g.rdb == nil {
		return
	}
	tgt := normalizeTarget(target)
	if err == nil {
		if ip != "" {
			_ = g.rdb.Del(ctx, failsKey(ip)).Err()
		}
		if tgt != "" {
			_ = g.rdb.Del(ctx, targetFailsKey(tgt)).Err()
		}
		return
	}
	code, _, ok := apperr.CodeOf(err)
	if !ok || !authFailureCode(code) {
		return
	}
	if ip != "" {
		strikes, rerr := g.recordIPFailure(ctx, ip)
		if rerr != nil {
			slog.Warn("authguard: record ip failure failed", "ip", ip, "err", rerr)
		} else if strikes > 0 {
			slog.Warn("authguard: ip banned", "ip", ip, "strikes", strikes)
		}
	}
	if tgt != "" {
		locked, rerr := g.recordTargetFailure(ctx, tgt)
		if rerr != nil {
			slog.Warn("authguard: record target failure failed", "target", normalize.MaskTarget(tgt), "err", rerr)
		} else if locked {
			slog.Warn("authguard: target locked", "target", normalize.MaskTarget(tgt))
		}
	}
}

func authFailureCode(code string) bool {
	switch code {
	case "INVALID_CODE", "CODE_LOCKED", "INVALID_CREDENTIALS":
		return true
	}
	return false
}

// consumeRate 原子地检查并递增两个固定窗口桶（分钟/小时）。
// 返回命中的桶名；"" 表示放行。与 codes.consume 同构：先全查再全写，超限无副作用。
func (g *Guard) consumeRate(ctx context.Context, ip string, t Tier) (string, error) {
	keys := []string{
		fmt.Sprintf("auth:rate:min:%s:%s", t.Name, ip),
		fmt.Sprintf("auth:rate:hr:%s:%s", t.Name, ip),
	}
	res, err := rateScript.Run(ctx, g.rdb, keys,
		t.PerMinute, 60, t.PerHour, 3600).Int()
	if err != nil {
		return "", err
	}
	switch res {
	case 0:
		return "minute", nil
	case 1:
		return "hour", nil
	default:
		return "", nil
	}
}

// recordIPFailure 递增 IP 失败计数；达到阈值时清零计数、累计封禁次数（strikes），
// 并按 base * 2^(strikes-1) 设置封禁 TTL（封顶 BanMax）。返回 strikes（0 = 未封禁）。
func (g *Guard) recordIPFailure(ctx context.Context, ip string) (int, error) {
	keys := []string{failsKey(ip), strikesKey(ip), banKey(ip)}
	res, err := ipFailScript.Run(ctx, g.rdb, keys,
		g.opts.FailLimit, 3600, 86400,
		int(g.opts.BanBase.Seconds()), int(g.opts.BanMax.Seconds())).Int()
	if err != nil {
		return 0, err
	}
	return res, nil
}

// recordTargetFailure 递增目标失败计数（1 小时窗口）；达到阈值设置目标锁。
func (g *Guard) recordTargetFailure(ctx context.Context, tgt string) (bool, error) {
	keys := []string{targetFailsKey(tgt), targetLockKey(tgt)}
	res, err := targetFailScript.Run(ctx, g.rdb, keys,
		g.opts.TargetFailLimit, 3600, int(g.opts.TargetLock.Seconds())).Int()
	if err != nil {
		return false, err
	}
	return res == 1, nil
}

func banKey(ip string) string        { return "auth:ban:" + ip }
func failsKey(ip string) string      { return "auth:fails:" + ip }
func strikesKey(ip string) string    { return "auth:strikes:" + ip }
func targetFailsKey(t string) string { return "auth:tfails:" + t }
func targetLockKey(t string) string  { return "auth:tlock:" + t }

// normalizeTarget 把请求里的原始标识规范化成限流 key：手机号/邮箱走与登录一致
// 的规范化（否则攻击者用 +86/空格/大小写变体就能绕过目标计数），其余小写兜底。
func normalizeTarget(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if _, ident, ok := normalize.PasswordIdentifier(s); ok {
		return ident
	}
	return strings.ToLower(s)
}

// rateScript：KEYS = [分钟桶, 小时桶]，ARGV = [limit1, window1, limit2, window2]。
// 返回 -1 放行；0/1 表示命中第几个桶（不做任何写入）。
var rateScript = redis.NewScript(`
for i = 1, 2 do
  local limit = tonumber(ARGV[(i - 1) * 2 + 1])
  local count = tonumber(redis.call('GET', KEYS[i]) or '0')
  if count >= limit then return i - 1 end
end
for i = 1, 2 do
  local window = tonumber(ARGV[(i - 1) * 2 + 2])
  local c = redis.call('INCR', KEYS[i])
  if c == 1 then redis.call('EXPIRE', KEYS[i], window) end
end
return -1
`)

// ipFailScript：KEYS = [fails, strikes, ban]，
// ARGV = [failLimit, failsTTL, strikesTTL, banBaseSec, banMaxSec]。
// 返回 0 = 未达阈值；>0 = 触发封禁，值为累计封禁次数。
var ipFailScript = redis.NewScript(`
local c = redis.call('INCR', KEYS[1])
if c == 1 then redis.call('EXPIRE', KEYS[1], ARGV[2]) end
if c < tonumber(ARGV[1]) then return 0 end
redis.call('DEL', KEYS[1])
local s = redis.call('INCR', KEYS[2])
if s == 1 then redis.call('EXPIRE', KEYS[2], ARGV[3]) end
local ban = tonumber(ARGV[4]) * (2 ^ (math.min(s, 20) - 1))
local cap = tonumber(ARGV[5])
if ban > cap then ban = cap end
if ban < 1 then ban = 1 end
redis.call('SET', KEYS[3], s, 'EX', ban)
return s
`)

// targetFailScript：KEYS = [tfails, tlock]，ARGV = [limit, failsTTL, lockTTL]。
// 返回 1 = 触发目标锁。
var targetFailScript = redis.NewScript(`
local c = redis.call('INCR', KEYS[1])
if c == 1 then redis.call('EXPIRE', KEYS[1], ARGV[2]) end
if c < tonumber(ARGV[1]) then return 0 end
redis.call('DEL', KEYS[1])
redis.call('SET', KEYS[2], 1, 'EX', ARGV[3])
return 1
`)
