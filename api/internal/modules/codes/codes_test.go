package codes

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

// 需要真实 redis：通过 REDIS_TEST_ADDR 提供地址，否则跳过。
// 限流的正确性完全取决于 Redis 里的原子脚本，用真 redis 验证才有意义。
func newTestService(t *testing.T, opts Options) (*Service, *redis.Client) {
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

// 每个用例用独立 target，避免相互干扰。
// runA/runB 是每轮运行的随机段：限流 key TTL 长达 1h，重复跑测试时固定
// 号码/IP 会撞上上一轮残留的计数，用随机命名空间隔离每轮运行。
var runA, runB = func() (int, int) {
	var b [2]byte
	_, _ = rand.Read(b[:])
	return int(b[0]), int(b[1])
}()

func target(name string) string {
	return fmt.Sprintf("138%02d%02d%04d", runA%100, runB%100, uniqueSuffix(name))
}

func testIP(last int) string {
	return fmt.Sprintf("198.19.%d.%d", runA, (runB+last)%256)
}

var (
	suffixMu sync.Mutex
	suffix   int
)

func uniqueSuffix(name string) int {
	suffixMu.Lock()
	defer suffixMu.Unlock()
	suffix++
	// 用名字长度做点区分，配合自增保证不重复
	return (len(name)*7 + suffix) % 10000
}

func issue(s *Service, scene, tgt, ip string) error {
	_, err := s.Issue(context.Background(), IssueInput{Scene: scene, Target: tgt, IP: ip, Channel: "test"})
	return err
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

// 核心回归：换 scene 不能绕过单目标上限。
// 修复前限流 key 含 scene，攻击者可对同一号码换 scene 拿到新配额。
func TestTargetLimitIsNotBypassableByScene(t *testing.T) {
	const perTarget = 3
	svc, _ := newTestService(t, Options{Cooldown: time.Millisecond, PerTargetHr: perTarget, PerIPMinute: 1000, PerIPHour: 1000})
	tgt := target("scene-bypass")

	scenes := []string{"login", "bind_phone", "login", "bind_phone", "login"}
	var blocked int
	for i, sc := range scenes {
		err := issue(svc, sc, tgt, testIP(10))
		if err != nil {
			blocked++
			if codeOf(err) != "SEND_LIMIT" {
				t.Fatalf("attempt %d (scene=%s): got %s, want SEND_LIMIT", i, sc, codeOf(err))
			}
		}
	}
	if blocked == 0 {
		t.Fatal("changing the scene bypassed the per-target limit: no attempt was blocked")
	}
	// 前 perTarget 次必须放行，之后一律拦截
	allowed := len(scenes) - blocked
	if allowed != perTarget {
		t.Fatalf("allowed %d sends, want exactly %d (per-target hour cap)", allowed, perTarget)
	}
}

// 冷却：同一目标在窗口内第二次发送应被 SEND_TOO_FAST 拦下。
func TestCooldownPerTarget(t *testing.T) {
	svc, _ := newTestService(t, Options{Cooldown: time.Minute, PerTargetHr: 100, PerIPMinute: 1000, PerIPHour: 1000})
	tgt := target("cooldown")

	if err := issue(svc, "login", tgt, testIP(11)); err != nil {
		t.Fatalf("first send should pass, got %v", err)
	}
	err := issue(svc, "login", tgt, testIP(11))
	if codeOf(err) != "SEND_TOO_FAST" {
		t.Fatalf("second send: got %q, want SEND_TOO_FAST", codeOf(err))
	}
	// 换 scene 也一样受冷却约束（冷却也按 target）
	err = issue(svc, "bind_phone", tgt, testIP(11))
	if codeOf(err) != "SEND_TOO_FAST" {
		t.Fatalf("second send with a different scene: got %q, want SEND_TOO_FAST", codeOf(err))
	}
}

// IP 维度：不同号码、同一 IP，达到每分钟上限后应被拦（挡批量枚举）。
func TestPerIPMinuteLimit(t *testing.T) {
	const perIP = 2
	svc, _ := newTestService(t, Options{Cooldown: time.Millisecond, PerTargetHr: 100, PerIPMinute: perIP, PerIPHour: 1000})
	ip := testIP(20)

	for i := 0; i < perIP; i++ {
		if err := issue(svc, "login", target(fmt.Sprintf("ip-ok-%d", i)), ip); err != nil {
			t.Fatalf("send %d should pass, got %v", i, err)
		}
	}
	err := issue(svc, "login", target("ip-blocked"), ip)
	if codeOf(err) != "SEND_TOO_FAST" {
		t.Fatalf("after %d sends from one IP: got %q, want SEND_TOO_FAST", perIP, codeOf(err))
	}
}

// 不同 IP 各自计数，互不影响（避免把所有人算作一个 IP）。
func TestDifferentIPsHaveSeparateBudgets(t *testing.T) {
	svc, _ := newTestService(t, Options{Cooldown: time.Millisecond, PerTargetHr: 100, PerIPMinute: 1, PerIPHour: 1000})

	if err := issue(svc, "login", target("ip-a"), testIP(31)); err != nil {
		t.Fatalf("ip A first send: %v", err)
	}
	if err := issue(svc, "login", target("ip-b"), testIP(32)); err != nil {
		t.Fatalf("ip B should have its own budget, got %v", err)
	}
}

// IP 为空时跳过 IP 维度，不应误判（用于内部调用等没有来源 IP 的场景）。
func TestEmptyIPSkipsIPBuckets(t *testing.T) {
	svc, _ := newTestService(t, Options{Cooldown: time.Millisecond, PerTargetHr: 100, PerIPMinute: 1, PerIPHour: 1})

	for i := 0; i < 5; i++ {
		if err := issue(svc, "login", target(fmt.Sprintf("noip-%d", i)), ""); err != nil {
			t.Fatalf("send %d without IP should pass, got %v", i, err)
		}
	}
}

// 原子性：并发打同一目标，放行次数不得超过上限，且验证码 key 只应存在一份状态。
func TestConcurrentSendsRespectLimit(t *testing.T) {
	const perTarget = 3
	svc, _ := newTestService(t, Options{Cooldown: time.Millisecond, PerTargetHr: perTarget, PerIPMinute: 1000, PerIPHour: 1000})
	tgt := target("concurrent")

	const goroutines = 20
	var wg sync.WaitGroup
	var mu sync.Mutex
	passed := 0
	for i := 0; i < goroutines; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := issue(svc, "login", tgt, testIP(40)); err == nil {
				mu.Lock()
				passed++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()

	if passed > perTarget {
		t.Fatalf("concurrent sends exceeded the limit: %d passed, cap is %d", passed, perTarget)
	}
	if passed == 0 {
		t.Fatal("no concurrent send passed; expected the limit to allow up to the cap")
	}
}

// 超限时不应写入验证码（避免攻击者通过被拒的请求覆盖受害者已有的有效验证码）。
func TestBlockedSendDoesNotOverwriteExistingCode(t *testing.T) {
	svc, rdb := newTestService(t, Options{Cooldown: time.Millisecond, PerTargetHr: 1, PerIPMinute: 1000, PerIPHour: 1000})
	tgt := target("nooverwrite")
	ctx := context.Background()

	if err := issue(svc, "login", tgt, testIP(50)); err != nil {
		t.Fatalf("first send: %v", err)
	}
	key := "code:login:" + tgt
	before, err := rdb.HGet(ctx, key, "hash").Result()
	if err != nil {
		t.Fatalf("read stored hash: %v", err)
	}

	if err := issue(svc, "login", tgt, testIP(50)); codeOf(err) != "SEND_LIMIT" {
		t.Fatalf("second send should be blocked, got %q", codeOf(err))
	}
	after, err := rdb.HGet(ctx, key, "hash").Result()
	if err != nil {
		t.Fatalf("read stored hash after block: %v", err)
	}
	if before != after {
		t.Fatal("a blocked send overwrote the existing verification code")
	}
}

// 验证码校验的既有行为不能被破坏：正确码通过、错误码失败、用后即弃。
func TestVerifyRoundTrip(t *testing.T) {
	svc, _ := newTestService(t, Options{Cooldown: time.Millisecond, PerTargetHr: 100, PerIPMinute: 1000, PerIPHour: 1000})
	ctx := context.Background()
	tgt := target("verify")

	code, err := svc.Issue(ctx, IssueInput{Scene: "login", Target: tgt, IP: testIP(60), Channel: "test"})
	if err != nil {
		t.Fatalf("issue: %v", err)
	}
	if err := svc.Verify(ctx, "login", tgt, "000000"); err == nil && code != "000000" {
		t.Fatal("a wrong code should not verify")
	}
	if err := svc.Verify(ctx, "login", tgt, code); err != nil {
		t.Fatalf("correct code should verify, got %v", err)
	}
	// 单次使用
	if err := svc.Verify(ctx, "login", tgt, code); codeOf(err) != "INVALID_CODE" {
		t.Fatalf("code should be single-use, got %q", codeOf(err))
	}
}

// 试错上限：5 次错误后整枚码作废（CODE_LOCKED），正确码也不再放行。
func TestVerifyLocksAfterMaxAttempts(t *testing.T) {
	svc, _ := newTestService(t, Options{Cooldown: time.Millisecond, PerTargetHr: 100, PerIPMinute: 1000, PerIPHour: 1000})
	ctx := context.Background()
	tgt := target("verify-lock")

	code, err := svc.Issue(ctx, IssueInput{Scene: "login", Target: tgt, IP: testIP(61), Channel: "test"})
	if err != nil {
		t.Fatalf("issue: %v", err)
	}
	wrong := "000000"
	if code == wrong {
		wrong = "111111"
	}
	for i := 0; i < maxVerifyAttempts; i++ {
		if got := codeOf(svc.Verify(ctx, "login", tgt, wrong)); got != "INVALID_CODE" {
			t.Fatalf("wrong attempt %d: got %q, want INVALID_CODE", i+1, got)
		}
	}
	if got := codeOf(svc.Verify(ctx, "login", tgt, wrong)); got != "CODE_LOCKED" {
		t.Fatalf("attempt after limit: got %q, want CODE_LOCKED", got)
	}
	// 码已作废：即使拿正确码来也进不去
	if err := svc.Verify(ctx, "login", tgt, code); err == nil {
		t.Fatal("correct code must not verify after the code was locked")
	}
}

// 核心回归（安全加固 P0-1）：并发错误试错时，真正参与哈希比较的次数不得超过
// maxVerifyAttempts。旧实现 HGetAll→比较→HIncrBy 非原子，并发下全部请求都能
// 读到 attempts < 5，上限被打穿。这里直接观察脚本返回值：1 = 参与了一次比较。
func TestVerifyAttemptsAreAtomicUnderConcurrency(t *testing.T) {
	svc, rdb := newTestService(t, Options{Cooldown: time.Millisecond, PerTargetHr: 100, PerIPMinute: 1000, PerIPHour: 1000})
	ctx := context.Background()
	tgt := target("verify-concurrent")

	if _, err := svc.Issue(ctx, IssueInput{Scene: "login", Target: tgt, IP: testIP(62), Channel: "test"}); err != nil {
		t.Fatalf("issue: %v", err)
	}
	key := "code:login:" + tgt
	wrongHash := hash("login", tgt, "000000")

	const goroutines = 100
	var wg sync.WaitGroup
	var mu sync.Mutex
	comparisons, locked := 0, 0
	for i := 0; i < goroutines; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			res, err := verifyScript.Run(ctx, rdb, []string{key}, wrongHash, maxVerifyAttempts).Int()
			if err != nil {
				t.Errorf("verify script: %v", err)
				return
			}
			mu.Lock()
			defer mu.Unlock()
			switch res {
			case verifyMismatch:
				comparisons++
			case verifyLocked:
				locked++
			}
		}()
	}
	wg.Wait()

	if comparisons > maxVerifyAttempts {
		t.Fatalf("concurrent wrong attempts broke the attempt cap: %d comparisons, cap is %d", comparisons, maxVerifyAttempts)
	}
	if locked == 0 {
		t.Fatal("expected at least one CODE_LOCKED result once the cap was reached")
	}
	// 码必须已作废（被锁定时删除），正确码不再放行
	if n, err := rdb.Exists(ctx, key).Result(); err != nil || n != 0 {
		t.Fatalf("code key should be deleted after lock, exists=%d err=%v", n, err)
	}
}

// 全局熔断（P1-2）：按渠道总量硬顶，与目标/IP 配额独立。
// 渠道名带本轮随机段，避免与上一轮运行残留的全局计数（TTL 1h/24h）互相干扰。
func TestGlobalBudgetCircuitBreaker(t *testing.T) {
	channel := fmt.Sprintf("sms-%d-%d", runA, runB)
	s, _ := newTestService(t, Options{
		Cooldown:      time.Millisecond,
		PerTargetHr:   100,
		PerIPMinute:   100,
		PerIPHour:     1000,
		SMSGlobalHour: 2,
	})
	ctx := context.Background()
	for i := 0; i < 2; i++ {
		if _, err := s.Issue(ctx, IssueInput{Scene: "login", Target: target(fmt.Sprintf("g%d", i)), IP: testIP(i), Channel: channel}); err != nil {
			t.Fatalf("issue %d within budget: %v", i, err)
		}
	}
	_, err := s.Issue(ctx, IssueInput{Scene: "login", Target: target("g-over"), IP: testIP(9), Channel: channel})
	if codeOf(err) != "GLOBAL_SEND_LIMIT" {
		t.Fatalf("over global hour budget: want GLOBAL_SEND_LIMIT, got %v", err)
	}
	// 不同渠道互不影响（email 走自己的预算，未配置则不限）
	if _, err := s.Issue(ctx, IssueInput{Scene: "register", Target: "g-other@example.test", IP: testIP(9), Channel: "email-" + channel}); err != nil {
		t.Fatalf("other channel must be independent: %v", err)
	}
}
