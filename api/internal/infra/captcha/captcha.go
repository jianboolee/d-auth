// Package captcha 封装阿里云验证码 2.0 的服务端二次校验（VerifyIntelligentCaptcha）。
//
// 设计（2026-12-20，docs/captcha.md）：
//   - 发码端点（/sms/send、/email/send-code、/password/forgot）首次即校验，
//     前端用 2.0 无痕/智能模式，正常用户无感；
//   - 校验接口调用失败（网络/5xx）默认 fail-closed（拒绝发码），
//     逃生口 DAUTH_CAPTCHA_FAIL_OPEN=true；VerifyResult=false 一律拦截，不受逃生口影响；
//   - token（CaptchaVerifyParam）原样透传，禁止任何修改；阿里云侧一次性消费，
//     重放会返回 F008/F018；
//   - dev 环境用 Mock（固定 token），不依赖阿里云凭据。
package captcha

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"
)

// Result 是一次校验的结论。Code 是阿里云的 VerifyCode（T001 通过 / F001 风险拦截 /
// F008 重放 / T002 QPS 容灾自动放行 等），用于日志与告警，不参与放行判定——
// 放行只看 Pass。
type Result struct {
	Pass bool
	Code string
}

type Verifier interface {
	Verify(ctx context.Context, token string) (Result, error)
}

// DevToken 是 dev 环境 Mock 校验器接受的固定 token。本地联调时前端把它当
// captcha_token 传入即可（DAUTH_CAPTCHA_ENABLED=true 的 dev 场景）。
const DevToken = "dev-captcha-pass"

// Mock 是 dev 用校验器：只认固定 token，其余一律拒绝。
type Mock struct{}

func (Mock) Verify(_ context.Context, token string) (Result, error) {
	if token == DevToken {
		return Result{Pass: true, Code: "T001"}, nil
	}
	return Result{Pass: false, Code: "F001"}, nil
}

// Aliyun 走验证码 2.0 的 HTTPS 原生调用（ACS3-HMAC-SHA256 签名，POST 表单）。
// 不复用 infra/aliyunrpc：那是 RPC V1（GET + HMAC-SHA1）签名，验证码 2.0
// 文档只保证 V3 签名，且这里需要读响应体里的 Result.VerifyResult。
type Aliyun struct {
	AccessKeyID     string
	AccessKeySecret string
	// SceneID 是控制台创建的场景 ID。服务端显式传入，防止前端被篡改为其它场景
	// （不一致时阿里云返回 F012）。留空则不传（单场景可接受）。
	SceneID string
	// Endpoint 默认 captcha.cn-shanghai.aliyuncs.com（中国内地）。
	// 测试可指向 httptest server。
	Endpoint string
	Client   *http.Client
}

func NewAliyun(akID, akSecret, sceneID, endpoint string, timeout time.Duration) *Aliyun {
	if endpoint == "" {
		endpoint = "captcha.cn-shanghai.aliyuncs.com"
	}
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	return &Aliyun{
		AccessKeyID:     akID,
		AccessKeySecret: akSecret,
		SceneID:         sceneID,
		Endpoint:        endpoint,
		Client:          &http.Client{Timeout: timeout},
	}
}

func (a *Aliyun) Verify(ctx context.Context, token string) (Result, error) {
	form := url.Values{"CaptchaVerifyParam": {token}}
	if a.SceneID != "" {
		form.Set("SceneId", a.SceneID)
	}
	body := form.Encode()

	host := a.Endpoint
	scheme := "https"
	// 测试端点（httptest）带 http:// 前缀，剥掉后按原 scheme 走。
	if strings.HasPrefix(host, "http://") {
		host = strings.TrimPrefix(host, "http://")
		scheme = "http"
	} else if strings.HasPrefix(host, "https://") {
		host = strings.TrimPrefix(host, "https://")
	}

	now := time.Now().UTC().Format("2006-01-02T15:04:05Z")
	nonce, err := randomHex(16)
	if err != nil {
		return Result{}, err
	}
	payloadHash := sha256Hex([]byte(body))
	headers := map[string]string{
		"host":                  host,
		"x-acs-action":          "VerifyIntelligentCaptcha",
		"x-acs-version":         "2023-03-05",
		"x-acs-date":            now,
		"x-acs-signature-nonce": nonce,
		"x-acs-content-sha256":  payloadHash,
	}
	keys := make([]string, 0, len(headers))
	for k := range headers {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var canonicalHeaders strings.Builder
	for _, k := range keys {
		canonicalHeaders.WriteString(k + ":" + headers[k] + "\n")
	}
	signedHeaders := strings.Join(keys, ";")
	canonicalRequest := "POST\n/\n\n" + canonicalHeaders.String() + "\n" + signedHeaders + "\n" + payloadHash
	stringToSign := "ACS3-HMAC-SHA256\n" + sha256Hex([]byte(canonicalRequest))
	mac := hmac.New(sha256.New, []byte(a.AccessKeySecret))
	mac.Write([]byte(stringToSign))
	signature := hex.EncodeToString(mac.Sum(nil))

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, scheme+"://"+host+"/", strings.NewReader(body))
	if err != nil {
		return Result{}, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	for k, v := range headers {
		if k == "host" {
			req.Host = v
			continue
		}
		req.Header.Set(k, v)
	}
	req.Header.Set("Authorization", fmt.Sprintf(
		"ACS3-HMAC-SHA256 Credential=%s,SignedHeaders=%s,Signature=%s",
		a.AccessKeyID, signedHeaders, signature))

	resp, err := a.Client.Do(req)
	if err != nil {
		return Result{}, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var parsed struct {
		Code    string `json:"Code"`
		Success bool   `json:"Success"`
		Message string `json:"Message"`
		Result  struct {
			VerifyResult bool   `json:"VerifyResult"`
			VerifyCode   string `json:"VerifyCode"`
		} `json:"Result"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return Result{}, fmt.Errorf("captcha http %d: unparsable body", resp.StatusCode)
	}
	// API 层失败（非 Success / 非 200）属于「调用异常」，交给调用方做
	// fail-closed/open 决策；与「校验不通过」（VerifyResult=false）严格区分。
	if resp.StatusCode != http.StatusOK || parsed.Code != "Success" || !parsed.Success {
		return Result{}, fmt.Errorf("captcha api: http %d code=%s msg=%s", resp.StatusCode, parsed.Code, parsed.Message)
	}
	return Result{Pass: parsed.Result.VerifyResult, Code: parsed.Result.VerifyCode}, nil
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func randomHex(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// RegionForEndpoint 给前端 SDK 的 region 参数用：中国内地 cn，新加坡 sgp。
func RegionForEndpoint(endpoint string) string {
	if strings.Contains(endpoint, "ap-southeast-1") {
		return "sgp"
	}
	return "cn"
}
