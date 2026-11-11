package httpx

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/jianboolee/d-auth/internal/config"
)

func TestOriginMatcherExact(t *testing.T) {
	m := newOriginMatcher([]string{"https://note.x-rv.com", "http://localhost:5200", "https://note.x-rv.com/"})
	cases := map[string]bool{
		"https://note.x-rv.com":         true,
		"https://note.x-rv.com/":        true,
		"https://NOTE.x-rv.com":         true,
		"http://localhost:5200":         true,
		"http://localhost:5201":         false,
		"https://auth.x-rv.com":         false,
		"http://note.x-rv.com":          false, // scheme 不同
		"https://note.x-rv.com:8443":    false, // 端口不同
		"https://note.x-rv.com.evil.io": false,
		"https://evil.io":               false,
		"":                              false,
		"not a url":                     false,
	}
	for origin, want := range cases {
		if got := m.Match(origin); got != want {
			t.Fatalf("Match(%q) = %v，期望 %v", origin, got, want)
		}
	}
}

func TestOriginMatcherWildcardSubdomain(t *testing.T) {
	m := newOriginMatcher([]string{"https://*.x-rv.com"})
	if !m.HasWildcard() {
		t.Fatal("应识别出通配条目")
	}
	cases := map[string]bool{
		"https://note.x-rv.com":      true,
		"https://specs.x-rv.com":     true,
		"https://a.b.x-rv.com":       true,  // 多级子域同样命中
		"https://NOTE.X-RV.COM":      true,  // 大小写归一
		"https://x-rv.com":           false, // 裸域不命中
		"http://note.x-rv.com":       false, // scheme 不同
		"https://note.x-rv.com:8443": false, // 端口不同
		"https://evilx-rv.com":       false, // 标签边界：不能是 evilx-rv.com
		"https://x-rv.com.evil.io":   false, // 后缀必须顶到末尾
		"https://x-rv.com.cn":        false,
		"https://evil.io":            false,
	}
	for origin, want := range cases {
		if got := m.Match(origin); got != want {
			t.Fatalf("Match(%q) = %v，期望 %v", origin, got, want)
		}
	}
}

func TestOriginMatcherWildcardWithPort(t *testing.T) {
	m := newOriginMatcher([]string{"https://*.x-rv.com:8443"})
	cases := map[string]bool{
		"https://app.x-rv.com:8443": true,
		"https://a.b.x-rv.com:8443": true,
		"https://app.x-rv.com":      false, // 通配带端口时，默认端口不命中
		"https://app.x-rv.com:8444": false,
		"http://app.x-rv.com:8443":  false,
	}
	for origin, want := range cases {
		if got := m.Match(origin); got != want {
			t.Fatalf("Match(%q) = %v，期望 %v", origin, got, want)
		}
	}
}

func TestOriginMatcherDefaultPortNormalized(t *testing.T) {
	m := newOriginMatcher([]string{"https://*.x-rv.com", "http://note.x-rv.com:80"})
	if !m.Match("https://note.x-rv.com:443") {
		t.Fatal("https 默认端口应归一化后命中通配")
	}
	if !m.Match("http://note.x-rv.com") {
		t.Fatal("http 默认端口 80 应归一化后命中精确条目")
	}
	if m.Match("https://note.x-rv.com:80") {
		t.Fatal("非默认端口不应命中")
	}
}

// 非法通配条目必须被忽略（fail-closed），不能退化成全放行
func TestOriginMatcherRejectsInvalidWildcards(t *testing.T) {
	invalid := []string{
		"https://*",               // 只有星号
		"https://*.com",           // 顶级域通配，过宽
		"https://*.*.x-rv.com",    // 多个星号
		"https://x*.x-rv.com",     // 星号不是完整标签
		"https://*.x-rv.com/path", // 带 path
		"https://*.*.com",
		"ftp://*.x-rv.com", // 非 http(s)
		"*.x-rv.com",       // 缺 scheme
	}
	for _, entry := range invalid {
		m := newOriginMatcher([]string{entry})
		if got := m.Match("https://anything.x-rv.com"); got {
			t.Fatalf("非法条目 %q 不应放行任何 origin", entry)
		}
	}
}

func TestOriginMatcherReportsInvalidEntries(t *testing.T) {
	m := newOriginMatcher([]string{"https://*.x-rv.com", "https://*.com", "https://*.*.x-rv.com"})
	invalid := m.Invalid()
	if len(invalid) != 2 {
		t.Fatalf("应报告 2 条非法条目，实际 %v", invalid)
	}
	if !m.HasWildcard() {
		t.Fatal("合法通配条目应被保留")
	}
	if !m.Match("https://note.x-rv.com") {
		t.Fatal("合法通配条目应正常放行子域")
	}
}

func TestOriginMatcherEmptyAllowlist(t *testing.T) {
	m := newOriginMatcher(nil)
	if m.Match("https://note.x-rv.com") {
		t.Fatal("空白名单不应放行")
	}
	var nilMatcher *originMatcher
	if nilMatcher.Match("https://note.x-rv.com") {
		t.Fatal("nil 匹配器不应放行")
	}
}

func TestCORSMiddlewareWithWildcard(t *testing.T) {
	gin.SetMode(gin.TestMode)
	// 必须显式声明生产环境：IsDev() 非 prod 时对所有 Origin 放行，会掩盖匹配逻辑
	cfg := &config.Config{Env: "production", AllowedOrigins: []string{"https://*.x-rv.com"}}
	r := gin.New()
	r.Use(CORS(cfg))
	r.GET("/ping", func(c *gin.Context) { c.String(http.StatusOK, "ok") })

	cases := []struct {
		origin      string
		wantAllowed bool
	}{
		{"https://note.x-rv.com", true},
		{"https://a.b.x-rv.com", true},
		{"https://evilx-rv.com", false},
		{"http://note.x-rv.com", false},
	}
	for _, tc := range cases {
		req := httptest.NewRequest(http.MethodGet, "/ping", nil)
		req.Header.Set("Origin", tc.origin)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)

		got := rec.Header().Get("Access-Control-Allow-Origin")
		if tc.wantAllowed {
			if got != tc.origin {
				t.Fatalf("Origin %q 应被放行并回显，实际 Allow-Origin=%q", tc.origin, got)
			}
			if rec.Header().Get("Access-Control-Allow-Credentials") != "true" {
				t.Fatalf("Origin %q 放行时应返回 Allow-Credentials", tc.origin)
			}
		} else if got != "" {
			t.Fatalf("Origin %q 不应放行，实际 Allow-Origin=%q", tc.origin, got)
		}
	}
}

func TestReturnTargetSupportsWildcard(t *testing.T) {
	allowed := []string{"https://note.x-rv.com", "https://*.x-rv.com"}
	cases := map[string]bool{
		"https://camp.x-rv.com/notes/1?x=1": true,  // 通配命中，path/query 被忽略
		"https://note.x-rv.com/dashboard":   true,  // 精确命中
		"https://x-rv.com/":                 false, // 裸域
		"http://camp.x-rv.com":              false, // scheme
		"https://evilx-rv.com":              false, // 标签边界
		"https://x-rv.com.evil.io":          false,
		"http://evil.io":                    false,
	}
	for returnTo, want := range cases {
		if got := matchReturnTarget(returnTo, allowed); got != want {
			t.Fatalf("matchReturnTarget(%q) = %v，期望 %v", returnTo, got, want)
		}
	}
}
