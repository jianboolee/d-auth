package normalize

import "testing"

func TestEmailDomainBlocked(t *testing.T) {
	blocked := []string{
		"p166063e@euploading.com", // 2026-12-20 批量注册事件的实际域名
		"abc@mailinator.com",
		"x@sub.yopmail.com", // 子域同样命中
	}
	for _, e := range blocked {
		if !EmailDomainBlocked(e, nil) {
			t.Fatalf("should block: %s", e)
		}
	}
	allowed := []string{
		"someone@gmail.com",
		"someone@qq.com",
		"someone@x-rv.com",
		"someone@euploading.com.example.com", // 不是子域，是另一个根域
		"not-an-email",
	}
	for _, e := range allowed {
		if EmailDomainBlocked(e, nil) {
			t.Fatalf("should allow: %s", e)
		}
	}
	// 追加清单与内置取并集
	if !EmailDomainBlocked("a@custom-temp.test", []string{"custom-temp.test"}) {
		t.Fatal("extra domain must block")
	}
	if EmailDomainBlocked("a@custom-temp.test", nil) {
		t.Fatal("extra domain must not block without config")
	}
}
