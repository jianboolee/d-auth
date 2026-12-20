# 自助入口关停开关与邮箱域名黑名单

> 2026-12-20 批量注册事件（euploading.com 一次性邮箱，curl/Python 直调 API）
> 后的止血机制。取证见 incident-2026-12-19-wechat-mock-accounts.md 与入口
> nginx access log（UA=curl/7.88.1、Python-urllib/3.12，IP 与微信 Mock 事件相同）。

## 一、为什么是 API 级开关，不是藏前端入口

攻击者脚本直调 `/v1/auth/email/send-code` + `/v1/auth/email/register`，
不经过前端。**只隐藏前端入口对脚本零效果**。开关做在 handler 层，
脚本与 UI 一视同仁；前端读同一事实源（`GET /v1/auth/features`）隐藏入口，
只是不让真实用户点死按钮。

## 二、开关清单（默认全开，env 改后重启生效）

| env | 关停范围 | 关停响应 |
| --- | --- | --- |
| `DAUTH_EMAIL_REGISTER_ENABLED=false` | `/email/register`、`/email/send-code` scene=register（含缺省 scene） | 403 `REGISTRATION_DISABLED` |
| `DAUTH_PASSWORD_RESET_ENABLED=false` | `/password/forgot`、`/password/reset`、`/email/send-code` scene=reset_password | 403 `PASSWORD_RESET_DISABLED` |
| `DAUTH_SMS_AUTO_REGISTER_ENABLED=false` | 短信登录的自动建号：未注册手机号验码后返回 `INVALID_CREDENTIALS`，不建号 | 401 `INVALID_CREDENTIALS` |

边界：
- 不影响已有用户登录（密码/短信/微信）、已登录用户的自助绑定
  （`bind_email`/`bind_phone` 场景不受注册/重置开关影响）。
- 短信自动建号关停后，存在性判定在**验码之后**，枚举仍需先持有该号有效验证码。
- 前端：LoginPage 隐藏「注册/忘记密码」按钮并调整自动注册文案；
  RegisterPage/ForgotPage 整页提示「暂时关闭」。探针失败按开放处理（后端是闸门）。

## 三、一次性邮箱域名黑名单（默认生效，独立于开关）

- 内置清单：`api/internal/normalize/disposable.go`（euploading.com、mailinator、
  yopmail 等约 50 个明确以一次性邮箱为业务的域名），匹配根域及子域。
- 追加：`DAUTH_EMAIL_BLOCKED_DOMAINS=a.com,b.com`（与内置取并集）。
- 拦截点：`SendEmail`（全场景，含绑定）与 `EmailRegister` 双重拦截，
  400 `EMAIL_DOMAIN_BLOCKED`，命中打 Warn 日志。
- 定位：低成本第一道摩擦，不是治本——攻击者可换域名。治本靠发码 CAPTCHA
  （docs/captcha.md）+ 全局发送熔断。

## 四、止血 → 恢复的标准节奏

1. **止血**（生产 `.env.prod`）：
   ```
   DAUTH_EMAIL_REGISTER_ENABLED=false
   DAUTH_PASSWORD_RESET_ENABLED=false
   DAUTH_SMS_AUTO_REGISTER_ENABLED=false
   ```
   重启容器；`GET /v1/auth/features` 应返回三个 false；
   curl `/email/register` 应 403。
2. **取证冻结**：按域名/时间窗/IP 圈出批量账号，备份 CSV 后
   `auth_users.status='disabled'` + 吊销其 Redis refresh（`dauth:urt:v1:<uid>`
   索引 → `dauth:rt:v1:*`）。access token 在 TTL（默认 1h）内仍可用，属既定窗口。
3. **恢复前置**：域名黑名单已生效；邮箱通道 CAPTCHA 开启
   （`DAUTH_CAPTCHA_ENABLED=true` + `DAUTH_CAPTCHA_EMAIL_ENABLED=true`，
   短信通道保持 false 直到小程序 BFF 透传完成）；确认控制台场景策略正常。
4. **恢复**：开关改回 true 重启，观察 `authguard` / `GLOBAL budget` /
   `disposable email domain blocked` 日志与新账号速率。
