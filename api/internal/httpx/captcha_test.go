package httpx

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/jianboolee/d-auth/internal/config"
	"github.com/jianboolee/d-auth/internal/infra/captcha"
)

type fakeVerifier struct {
	res captcha.Result
	err error
}

func (f fakeVerifier) Verify(context.Context, string) (captcha.Result, error) {
	return f.res, f.err
}

func captchaCtx(t *testing.T) (*gin.Context, *httptest.ResponseRecorder) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/auth/sms/send", nil)
	return c, w
}

// 发码人机验证的判定语义：开关关闭放行；缺 token / 校验不通过一律拒；
// 校验接口异常默认 fail-closed，逃生口打开时放行。
func TestRequireCaptchaSemantics(t *testing.T) {
	pass := fakeVerifier{res: captcha.Result{Pass: true, Code: "T001"}}
	risk := fakeVerifier{res: captcha.Result{Pass: false, Code: "F001"}}
	down := fakeVerifier{err: errors.New("network")}

	cases := []struct {
		name       string
		enabled    bool
		failOpen   bool
		verifier   captcha.Verifier
		token      string
		wantOK     bool
		wantStatus int
		wantCode   string
	}{
		{"开关关闭直接放行", false, false, down, "", true, 0, ""},
		{"缺token拒绝", true, false, pass, "", false, http.StatusBadRequest, "CAPTCHA_REQUIRED"},
		{"校验不通过拒绝", true, false, risk, "tok", false, http.StatusBadRequest, "CAPTCHA_INVALID"},
		{"校验不通过不受逃生口影响", true, true, risk, "tok", false, http.StatusBadRequest, "CAPTCHA_INVALID"},
		{"接口异常默认fail-closed", true, false, down, "tok", false, http.StatusServiceUnavailable, "CAPTCHA_UNAVAILABLE"},
		{"接口异常逃生口放行", true, true, down, "tok", true, 0, ""},
		{"通过放行", true, false, pass, "tok", true, 0, ""},
		{"verifier为nil放行", true, false, nil, "", true, 0, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := &Handlers{
				Cfg: &config.Config{
					CaptchaEnabled: tc.enabled, CaptchaFailOpen: tc.failOpen,
					CaptchaEmailEnabled: tc.enabled, CaptchaSmsEnabled: tc.enabled,
				},
				Captcha: tc.verifier,
			}
			c, w := captchaCtx(t)
			got := h.requireCaptcha(c, tc.token, "email")
			if got != tc.wantOK {
				t.Fatalf("ok=%v want %v (body=%s)", got, tc.wantOK, w.Body.String())
			}
			if tc.wantStatus != 0 && w.Code != tc.wantStatus {
				t.Fatalf("status=%d want %d", w.Code, tc.wantStatus)
			}
			if tc.wantCode != "" && !strings.Contains(w.Body.String(), tc.wantCode) {
				t.Fatalf("body missing %s: %s", tc.wantCode, w.Body.String())
			}
		})
	}
}

// 分通道：总开关开但短信通道关时，短信发码免 captcha、邮箱发码仍要。
func TestRequireCaptchaPerChannel(t *testing.T) {
	h := &Handlers{
		Cfg: &config.Config{
			CaptchaEnabled: true, CaptchaEmailEnabled: true, CaptchaSmsEnabled: false,
		},
		Captcha: fakeVerifier{res: captcha.Result{Pass: true, Code: "T001"}},
	}
	c, _ := captchaCtx(t)
	if !h.requireCaptcha(c, "", "sms") {
		t.Fatal("sms channel disabled must pass without token")
	}
	c2, w2 := captchaCtx(t)
	if h.requireCaptcha(c2, "", "email") {
		t.Fatal("email channel enabled must require token")
	}
	if w2.Code != http.StatusBadRequest {
		t.Fatalf("status=%d", w2.Code)
	}
}

// 入口关停闸门：关闭时 403，与 captcha 无关。
func TestFeatureGate(t *testing.T) {
	h := &Handlers{Cfg: &config.Config{}}
	c, w := captchaCtx(t)
	if h.featureGate(c, false, "REGISTRATION_DISABLED", "邮箱注册暂时关闭") {
		t.Fatal("disabled feature must not pass")
	}
	if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "REGISTRATION_DISABLED") {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	c2, _ := captchaCtx(t)
	if !h.featureGate(c2, true, "REGISTRATION_DISABLED", "") {
		t.Fatal("enabled feature must pass")
	}
}

// 配置探针：关闭时不暴露场景 ID；开启时给前端初始化所需字段。
func TestCaptchaConfigEndpoint(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, enabled := range []bool{false, true} {
		h := &Handlers{
			Cfg: &config.Config{
				CaptchaEnabled: enabled, CaptchaEmailEnabled: enabled, CaptchaSmsEnabled: enabled,
				CaptchaSceneID: "scene-x", CaptchaEndpoint: "captcha.cn-shanghai.aliyuncs.com",
			},
			Captcha: fakeVerifier{},
		}
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodGet, "/v1/auth/captcha-config", nil)
		h.CaptchaConfig(c)
		body := w.Body.String()
		if enabled && (!strings.Contains(body, "scene-x") || !strings.Contains(body, `"region":"cn"`)) {
			t.Fatalf("enabled body: %s", body)
		}
		if !enabled && strings.Contains(body, "scene-x") {
			t.Fatalf("disabled must not leak scene id: %s", body)
		}
	}
}
