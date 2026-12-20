package captcha

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// 用 httptest 冒充阿里云端点：验证 V3 签名的请求形态与三种返回路径
// （通过 / 风险拦截 / API 层失败）。不依赖真实凭据。
func TestAliyunVerifyRequestShapeAndResults(t *testing.T) {
	var gotAuth, gotAction, gotVersion, gotParam, gotScene, gotCT string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotAction = r.Header.Get("x-acs-action")
		gotVersion = r.Header.Get("x-acs-version")
		gotCT = r.Header.Get("Content-Type")
		_ = r.ParseForm()
		gotParam = r.PostFormValue("CaptchaVerifyParam")
		gotScene = r.PostFormValue("SceneId")
		switch gotParam {
		case "pass-token":
			_, _ = w.Write([]byte(`{"Code":"Success","Success":true,"Result":{"VerifyResult":true,"VerifyCode":"T001"}}`))
		case "risk-token":
			_, _ = w.Write([]byte(`{"Code":"Success","Success":true,"Result":{"VerifyResult":false,"VerifyCode":"F001"}}`))
		case "replay-token":
			_, _ = w.Write([]byte(`{"Code":"Success","Success":true,"Result":{"VerifyResult":false,"VerifyCode":"F008"}}`))
		default:
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"Code":"InternalError","Success":false,"Message":"boom"}`))
		}
	}))
	defer srv.Close()

	a := NewAliyun("ak-id", "ak-secret", "scene-1", srv.URL, 3*time.Second)

	res, err := a.Verify(context.Background(), "pass-token")
	if err != nil || !res.Pass || res.Code != "T001" {
		t.Fatalf("pass: res=%+v err=%v", res, err)
	}
	if gotAction != "VerifyIntelligentCaptcha" || gotVersion != "2023-03-05" {
		t.Fatalf("action/version: %s %s", gotAction, gotVersion)
	}
	if !strings.HasPrefix(gotAuth, "ACS3-HMAC-SHA256 Credential=ak-id,SignedHeaders=") || !strings.Contains(gotAuth, ",Signature=") {
		t.Fatalf("authorization shape: %s", gotAuth)
	}
	if !strings.Contains(gotAuth, "host;x-acs-action;x-acs-content-sha256;x-acs-date;x-acs-signature-nonce;x-acs-version") {
		t.Fatalf("signed headers: %s", gotAuth)
	}
	if gotCT != "application/x-www-form-urlencoded" {
		t.Fatalf("content-type: %s", gotCT)
	}
	if gotScene != "scene-1" {
		t.Fatalf("scene id not passed: %q", gotScene)
	}
	// token 必须原样透传（这里是普通字符串；真实 token 是 base64/JSON，不得改动）
	if gotParam != "pass-token" {
		t.Fatalf("param mutated: %q", gotParam)
	}

	for _, tok := range []string{"risk-token", "replay-token"} {
		res, err := a.Verify(context.Background(), tok)
		if err != nil {
			t.Fatalf("%s: unexpected api error: %v", tok, err)
		}
		if res.Pass {
			t.Fatalf("%s: must not pass", tok)
		}
	}

	// API 层失败（5xx / 非 Success）必须返回 error，而不是「不通过」——
	// 调用方据此做 fail-closed/open 决策，两者语义不能混。
	if _, err := a.Verify(context.Background(), "api-error-token"); err == nil {
		t.Fatal("api failure must surface as error")
	}
}

func TestMockOnlyAcceptsDevToken(t *testing.T) {
	m := Mock{}
	if res, err := m.Verify(context.Background(), DevToken); err != nil || !res.Pass {
		t.Fatalf("dev token: %+v %v", res, err)
	}
	if res, _ := m.Verify(context.Background(), "anything-else"); res.Pass {
		t.Fatal("mock must reject other tokens")
	}
}

func TestRegionForEndpoint(t *testing.T) {
	if RegionForEndpoint("captcha.cn-shanghai.aliyuncs.com") != "cn" {
		t.Fatal("cn")
	}
	if RegionForEndpoint("captcha.ap-southeast-1.aliyuncs.com") != "sgp" {
		t.Fatal("sgp")
	}
}
