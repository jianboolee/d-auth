package auth

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jianboolee/d-auth/internal/models"
)

// demoTestEmail 把池模式里的 % 换成具体编号，得到种子邮箱。
// 不用 fmt.Sprintf：模式里的 %@ 不是合法动词，Sprintf 不会替换。
func demoTestEmail(pattern, n string) string {
	return strings.Replace(pattern, "%", n, 1)
}

// 演示登录：触发账号完成真实鉴权后，签发的登录态替换成种子池随机用户。
// 用例覆盖命中/未命中/池空/管理员护栏/随机分布，以及 refresh 跟随种子身份。
//
// 需要 PG_TEST_DSN + REDIS_TEST_ADDR；缺任一项即跳过（复用 newLoginTestService）。

// demoTestUser 建一个带邮箱身份的测试用户，返回 user 并注册清理。
// roleCodes 为空时只给 user 角色。
func demoTestUser(t *testing.T, svc *Service, email, nickname string, roleCodes ...string) *models.User {
	t.Helper()
	if len(roleCodes) == 0 {
		roleCodes = []string{models.RoleUser}
	}
	u := &models.User{Nickname: nickname, Status: models.StatusActive}
	if err := svc.store.CreateUser(nil, u, roleCodes...); err != nil {
		t.Fatalf("create user %s: %v", email, err)
	}
	now := time.Now()
	if err := svc.store.AddIdentity(nil, &models.Identity{
		ID: uuid.New(), UserID: u.ID, Type: models.IdentityEmail,
		Identifier: email, VerifiedAt: &now, CreatedAt: now,
	}); err != nil {
		t.Fatalf("add identity %s: %v", email, err)
	}
	cleanupUser(t, svc.store, models.IdentityEmail, email)
	return u
}

// 命中触发列表：签发的 access token sub 与返回资料都是种子用户，而非触发账号。
func TestDemoLoginSwapsToSeedIdentity(t *testing.T) {
	svc, _ := newLoginTestService(t)
	pattern := fmt.Sprintf("demo-test-%s-%%@example.test", uuid.NewString()[:8])
	svc.cfg.DemoLoginPool = pattern

	trigger := demoTestUser(t, svc, "trigger-"+uuid.NewString()[:8]+"@example.test", "触发账号")
	seed := demoTestUser(t, svc, demoTestEmail(pattern, "001"), "种子用户")
	svc.cfg.DemoLoginUserIDs = []string{trigger.ID}

	res, err := svc.issueToken(trigger, LoginMeta{}, false)
	if err != nil {
		t.Fatalf("issueToken: %v", err)
	}
	if res.User.ID != seed.ID {
		t.Fatalf("login returned user %s, want seed %s", res.User.ID, seed.ID)
	}
	claims, err := svc.ParseAccess(res.AccessToken)
	if err != nil {
		t.Fatalf("parse access: %v", err)
	}
	if claims.Subject != seed.ID {
		t.Fatalf("token sub = %s, want seed %s", claims.Subject, seed.ID)
	}
	if res.IsNewUser {
		t.Fatal("demo login must not report is_new_user=true")
	}
}

// 未命中触发列表：正常登录，返回本人。
func TestDemoLoginNonTriggerUnaffected(t *testing.T) {
	svc, _ := newLoginTestService(t)
	svc.cfg.DemoLoginPool = "demo-test-none-%@example.test"
	normal := demoTestUser(t, svc, "normal-"+uuid.NewString()[:8]+"@example.test", "普通用户")
	svc.cfg.DemoLoginUserIDs = []string{"some-other-id"}

	res, err := svc.issueToken(normal, LoginMeta{}, false)
	if err != nil {
		t.Fatalf("issueToken: %v", err)
	}
	if res.User.ID != normal.ID {
		t.Fatalf("non-trigger login returned %s, want self %s", res.User.ID, normal.ID)
	}
}

// 未配置触发列表（默认关闭）：即使池里有种子也不替换。
func TestDemoLoginDisabledByDefault(t *testing.T) {
	svc, _ := newLoginTestService(t)
	pattern := fmt.Sprintf("demo-test-%s-%%@example.test", uuid.NewString()[:8])
	svc.cfg.DemoLoginPool = pattern
	svc.cfg.DemoLoginUserIDs = nil
	_ = demoTestUser(t, svc, demoTestEmail(pattern, "001"), "种子用户")
	normal := demoTestUser(t, svc, "normal-"+uuid.NewString()[:8]+"@example.test", "普通用户")

	res, err := svc.issueToken(normal, LoginMeta{}, false)
	if err != nil {
		t.Fatalf("issueToken: %v", err)
	}
	if res.User.ID != normal.ID {
		t.Fatalf("disabled demo login returned %s, want self %s", res.User.ID, normal.ID)
	}
}

// 池为空：回退正常登录而不是报错。
func TestDemoLoginEmptyPoolFallsBack(t *testing.T) {
	svc, _ := newLoginTestService(t)
	svc.cfg.DemoLoginPool = "demo-test-empty-%@example.test"
	trigger := demoTestUser(t, svc, "trigger-"+uuid.NewString()[:8]+"@example.test", "触发账号")
	svc.cfg.DemoLoginUserIDs = []string{trigger.ID}

	res, err := svc.issueToken(trigger, LoginMeta{}, false)
	if err != nil {
		t.Fatalf("empty pool must not fail login: %v", err)
	}
	if res.User.ID != trigger.ID {
		t.Fatalf("empty pool returned %s, want trigger self %s", res.User.ID, trigger.ID)
	}
}

// 触发账号带管理角色：忽略替换，返回本人（防止拿管理员当演示入口）。
func TestDemoLoginAdminTriggerIgnored(t *testing.T) {
	svc, _ := newLoginTestService(t)
	pattern := fmt.Sprintf("demo-test-%s-%%@example.test", uuid.NewString()[:8])
	svc.cfg.DemoLoginPool = pattern
	_ = demoTestUser(t, svc, demoTestEmail(pattern, "001"), "种子用户")
	admin := demoTestUser(t, svc, "admin-"+uuid.NewString()[:8]+"@example.test", "管理员", models.RoleAdmin, models.RoleUser)
	svc.cfg.DemoLoginUserIDs = []string{admin.ID}

	res, err := svc.issueToken(admin, LoginMeta{}, false)
	if err != nil {
		t.Fatalf("issueToken: %v", err)
	}
	if res.User.ID != admin.ID {
		t.Fatalf("admin trigger returned %s, want self %s", res.User.ID, admin.ID)
	}
}

// 池内混入管理员/停用用户：查询必须把它们排除，只返回可用种子。
func TestDemoPoolExcludesAdminAndInactive(t *testing.T) {
	svc, _ := newLoginTestService(t)
	pattern := fmt.Sprintf("demo-test-%s-%%@example.test", uuid.NewString()[:8])
	good := demoTestUser(t, svc, demoTestEmail(pattern, "good"), "可用种子")
	_ = demoTestUser(t, svc, demoTestEmail(pattern, "admin"), "池内管理员", models.RoleAdmin, models.RoleUser)
	inactive := demoTestUser(t, svc, demoTestEmail(pattern, "inactive"), "停用种子")
	if err := svc.store.DB.Model(&models.User{}).Where("id = ?", inactive.ID).Update("status", "disabled").Error; err != nil {
		t.Fatalf("disable user: %v", err)
	}

	pool, err := svc.store.DemoPoolUsers(pattern)
	if err != nil {
		t.Fatalf("pool query: %v", err)
	}
	if len(pool) != 1 || pool[0].ID != good.ID {
		ids := make([]string, len(pool))
		for i, u := range pool {
			ids[i] = u.Nickname
		}
		t.Fatalf("pool = %v, want only [%s]", ids, good.Nickname)
	}
}

// 多次登录随机取种子：覆盖到池内不同用户（概率性断言，30 次 3 个种子几乎必然全覆盖）。
func TestDemoLoginRandomAcrossPool(t *testing.T) {
	svc, _ := newLoginTestService(t)
	pattern := fmt.Sprintf("demo-test-%s-%%@example.test", uuid.NewString()[:8])
	svc.cfg.DemoLoginPool = pattern
	trigger := demoTestUser(t, svc, "trigger-"+uuid.NewString()[:8]+"@example.test", "触发账号")
	svc.cfg.DemoLoginUserIDs = []string{trigger.ID}

	want := map[string]bool{}
	for i := 0; i < 3; i++ {
		s := demoTestUser(t, svc, demoTestEmail(pattern, fmt.Sprintf("%03d", i)), fmt.Sprintf("种子%d", i))
		want[s.ID] = true
	}
	seen := map[string]bool{}
	for i := 0; i < 30; i++ {
		res, err := svc.issueToken(trigger, LoginMeta{}, false)
		if err != nil {
			t.Fatalf("issueToken #%d: %v", i, err)
		}
		if !want[res.User.ID] {
			t.Fatalf("login #%d returned non-seed %s", i, res.User.ID)
		}
		seen[res.User.ID] = true
	}
	if len(seen) < 2 {
		t.Fatalf("30 logins only hit %d distinct seeds, want >= 2 (random broken?)", len(seen))
	}
}

// refresh 续期跟随种子身份：演示登录拿到的 refresh 续期后仍是同一个种子。
func TestDemoLoginRefreshKeepsSeedIdentity(t *testing.T) {
	svc, _ := newLoginTestService(t)
	pattern := fmt.Sprintf("demo-test-%s-%%@example.test", uuid.NewString()[:8])
	svc.cfg.DemoLoginPool = pattern
	trigger := demoTestUser(t, svc, "trigger-"+uuid.NewString()[:8]+"@example.test", "触发账号")
	seed := demoTestUser(t, svc, demoTestEmail(pattern, "001"), "种子用户")
	svc.cfg.DemoLoginUserIDs = []string{trigger.ID}

	res, err := svc.issueToken(trigger, LoginMeta{}, false)
	if err != nil {
		t.Fatalf("issueToken: %v", err)
	}
	refreshed, err := svc.Refresh(res.RefreshToken, LoginMeta{})
	if err != nil {
		t.Fatalf("refresh: %v", err)
	}
	if refreshed.User.ID != seed.ID {
		t.Fatalf("refresh returned %s, want seed %s", refreshed.User.ID, seed.ID)
	}
}
