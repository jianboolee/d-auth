package authguard

import (
	"context"
	"crypto/rand"
	"fmt"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/jianboolee/d-auth/internal/apperr"
	"github.com/redis/go-redis/v9"
)

// 与 codes 包同款约定：需要真实 redis（REDIS_TEST_ADDR），否则跳过。
// 封禁/限流的正确性取决于 Redis 原子脚本，用真 redis 验证才有意义。
func newTestGuard(t *testing.T, opts Options) (*Guard, *redis.Client) {
	t.Helper()
	addr := os.Getenv("REDIS_TEST_ADDR")
	if addr == "" {
		t.Skip("REDIS_TEST_ADDR not set")
	}
	rdb := redis.NewClient(&redis.Options{Addr: addr})
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := rdb.Ping(ctx).Err(); err != nil {
		t.Fatalf("redis ping: %v", err)
	}
	t.Cleanup(func() { _ = rdb.Close() })
	return New(rdb, opts), rdb
}

var (
	uniqMu sync.Mutex
	uniq   int
	// 每轮运行随机的命名空间：封禁/锁定 key 的 TTL 长达 1h，重复跑测试时
	// 固定 IP/号码会撞上上一轮的残留状态。用随机段隔离每轮运行。
	runA, runB = func() (int, int) {
		var b [2]byte
		_, _ = rand.Read(b[:])
		return int(b[0]), int(b[1])
	}()
)

func uniqN() int {
	uniqMu.Lock()
	defer uniqMu.Unlock()
	uniq++
	return uniq
}

func testIP(name string) string {
	n := uniqN()
	return fmt.Sprintf("198.18.%d.%d", (runA+n)%256, runB)
}

func testTarget(name string) string {
	return fmt.Sprintf("139%02d%02d%04d", runA%100, runB%100, uniqN()%10000)
}

func codeOf(err error) string {
	if err == nil {
		return ""
	}
	if c, _, ok := apperr.CodeOf(err); ok {
		return c
	}
	return "UNC0DED"
}

func failErr() error {
	return apperr.New(apperr.ErrUnauthorized, "INVALID_CREDENTIALS", "账号或密码不正确")
}

// 宽松频率档位：让封禁/锁定类测试不被请求频率限制干扰。
func looseTiers() Options {
	return Options{
		Login:     Tier{Name: TierLogin, PerMinute: 1000, PerHour: 1000},
		Sensitive: Tier{Name: TierSensitive, PerMinute: 1000, PerHour: 1000},
	}
}

// IP 频率限制：达到每分钟上限后拒绝，不同 IP 各自计数。
func TestRateLimitPerIP(t *testing.T) {
	opts := looseTiers()
	opts.Login.PerMinute = 3
	g, _ := newTestGuard(t, opts)
	ctx := context.Background()
	ip := testIP("rate")

	for i := 0; i < 3; i++ {
		if err := g.Check(ctx, ip, "", TierLogin); err != nil {
			t.Fatalf("check %d should pass, got %v", i, err)
		}
	}
	if got := codeOf(g.Check(ctx, ip, "", TierLogin)); got != "AUTH_TOO_MANY" {
		t.Fatalf("after cap: got %q, want AUTH_TOO_MANY", got)
	}
	// 另一个 IP 不受影响
	if err := g.Check(ctx, testIP("rate-other"), "", TierLogin); err != nil {
		t.Fatalf("different ip should have its own budget, got %v", err)
	}
	// sensitive 档位独立计数
	if err := g.Check(ctx, ip, "", TierSensitive); err != nil {
		t.Fatalf("sensitive tier should have its own budget, got %v", err)
	}
}

// 失败封禁：累计失败达到阈值后该 IP 被拒；成功登录清零失败计数。
func TestFailureBanAndSuccessReset(t *testing.T) {
	opts := looseTiers()
	opts.FailLimit = 3
	opts.BanBase = time.Hour // 测试期内不会自然过期
	g, _ := newTestGuard(t, opts)
	ctx := context.Background()
	ip := testIP("ban")
	tgt := testTarget("ban")

	// 2 次失败 + 1 次成功 → 计数清零，再 2 次失败不应封禁
	g.Report(ctx, ip, tgt, failErr())
	g.Report(ctx, ip, tgt, failErr())
	g.Report(ctx, ip, tgt, nil)
	g.Report(ctx, ip, tgt, failErr())
	g.Report(ctx, ip, tgt, failErr())
	if err := g.Check(ctx, ip, tgt, TierLogin); err != nil {
		t.Fatalf("success should reset the failure counter, got %v", err)
	}
	// 第 3 次失败（累计）触发封禁
	g.Report(ctx, ip, tgt, failErr())
	if got := codeOf(g.Check(ctx, ip, tgt, TierLogin)); got != "AUTH_LOCKED" {
		t.Fatalf("after %d failures: got %q, want AUTH_LOCKED", opts.FailLimit, got)
	}
}

// 封禁指数升级：第一次封 base，第二次封 2*base（封顶 BanMax）。
func TestBanEscalation(t *testing.T) {
	opts := looseTiers()
	opts.FailLimit = 2
	opts.BanBase = time.Second // EX 只支持整秒，最小 1s
	opts.BanMax = time.Hour
	g, rdb := newTestGuard(t, opts)
	ctx := context.Background()
	ip := testIP("escalate")
	tgt := testTarget("escalate")

	g.Report(ctx, ip, tgt, failErr())
	g.Report(ctx, ip, tgt, failErr())
	ttl1, err := rdb.TTL(ctx, banKey(ip)).Result()
	if err != nil || ttl1 <= 0 {
		t.Fatalf("first ban should exist, ttl=%v err=%v", ttl1, err)
	}
	// 等第一次封禁过期
	time.Sleep(1100 * time.Millisecond)
	if err := g.Check(ctx, ip, tgt, TierLogin); err != nil {
		t.Fatalf("ban should have expired, got %v", err)
	}
	g.Report(ctx, ip, tgt, failErr())
	g.Report(ctx, ip, tgt, failErr())
	ttl2, err := rdb.TTL(ctx, banKey(ip)).Result()
	if err != nil || ttl2 <= 0 {
		t.Fatalf("second ban should exist, ttl=%v err=%v", ttl2, err)
	}
	if ttl2 <= ttl1 {
		t.Fatalf("second ban should be longer: first=%v second=%v", ttl1, ttl2)
	}
}

// 目标锁定：同一目标跨 IP 累计失败达阈值后，任何 IP 都不能再试该目标；
// 其它目标不受影响。防「分布式猜单号」。
func TestTargetLockAcrossIPs(t *testing.T) {
	opts := looseTiers()
	opts.TargetFailLimit = 3
	g, _ := newTestGuard(t, opts)
	ctx := context.Background()
	tgt := testTarget("tlock")

	for i := 0; i < 3; i++ {
		g.Report(ctx, testIP(fmt.Sprintf("tlock-%d", i)), tgt, failErr())
	}
	if got := codeOf(g.Check(ctx, testIP("tlock-new"), tgt, TierLogin)); got != "AUTH_LOCKED" {
		t.Fatalf("locked target should be rejected from any ip, got %q", got)
	}
	if err := g.Check(ctx, testIP("tlock-other"), testTarget("tlock-other"), TierLogin); err != nil {
		t.Fatalf("other targets should not be affected, got %v", err)
	}
}

// 目标规范化：同一号码的不同写法（+86 / 空格）共用失败计数，不能绕过目标锁。
func TestTargetNormalization(t *testing.T) {
	opts := looseTiers()
	opts.TargetFailLimit = 3
	g, _ := newTestGuard(t, opts)
	ctx := context.Background()
	tgt := testTarget("normalize") // 形如 13900001234

	g.Report(ctx, testIP("norm-1"), tgt, failErr())
	g.Report(ctx, testIP("norm-2"), "+86"+tgt, failErr())
	g.Report(ctx, testIP("norm-3"), " "+tgt+" ", failErr())
	if got := codeOf(g.Check(ctx, testIP("norm-new"), tgt, TierLogin)); got != "AUTH_LOCKED" {
		t.Fatalf("phone variants must share the failure counter, got %q", got)
	}
}

// 只有认证失败码才计数：参数错误、发码限流等不触发封禁。
func TestNonAuthErrorsNotCounted(t *testing.T) {
	opts := looseTiers()
	opts.FailLimit = 2
	g, _ := newTestGuard(t, opts)
	ctx := context.Background()
	ip := testIP("nonauth")
	tgt := testTarget("nonauth")

	other := apperr.New(apperr.ErrInvalidArgument, "INVALID_PHONE", "手机号不正确")
	rate := apperr.New(apperr.ErrRateLimited, "SEND_LIMIT", "发送次数已达上限")
	for i := 0; i < 5; i++ {
		g.Report(ctx, ip, tgt, other)
		g.Report(ctx, ip, tgt, rate)
	}
	if err := g.Check(ctx, ip, tgt, TierLogin); err != nil {
		t.Fatalf("non-auth errors must not trigger a ban, got %v", err)
	}
}

// 并发失败计数不丢：N 个并发失败恰好累计 N 次（原子 INCR），封禁只触发一次阈值。
func TestConcurrentFailuresAreAtomic(t *testing.T) {
	opts := looseTiers()
	opts.FailLimit = 5
	opts.BanBase = time.Hour
	g, rdb := newTestGuard(t, opts)
	ctx := context.Background()
	ip := testIP("concurrent")
	tgt := testTarget("concurrent")

	const goroutines = 20
	var wg sync.WaitGroup
	for i := 0; i < goroutines; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			g.Report(ctx, ip, tgt, failErr())
		}()
	}
	wg.Wait()

	// 20 次失败 / 阈值 5：封禁必然已触发，且 strikes 记录封禁次数
	if got := codeOf(g.Check(ctx, ip, tgt, TierLogin)); got != "AUTH_LOCKED" {
		t.Fatalf("concurrent failures should trigger the ban, got %q", got)
	}
	strikes, err := rdb.Get(ctx, strikesKey(ip)).Int()
	if err != nil || strikes < 1 {
		t.Fatalf("strikes should be recorded, got %d err=%v", strikes, err)
	}
}

// nil Guard（未接线）必须安全放行，不影响登录主流程。
func TestNilGuardIsSafe(t *testing.T) {
	var g *Guard
	ctx := context.Background()
	if err := g.Check(ctx, "203.0.113.1", "13800000000", TierLogin); err != nil {
		t.Fatalf("nil guard Check should pass, got %v", err)
	}
	g.Report(ctx, "203.0.113.1", "13800000000", failErr())
	g.Report(ctx, "203.0.113.1", "13800000000", nil)
}
