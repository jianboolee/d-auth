# 发码人机验证（阿里云验证码 2.0）

> 2026-12-20 落地（security-hardening P1-1 / P1-2）。总开关 `DAUTH_CAPTCHA_ENABLED`
> 默认 **关**，随时可开关（重启生效）；关闭时所有行为与从前完全一致。

## 一、机制与取舍

**首次发码即校验**，不做「N 次后再开启」的渐进式。原因（讨论记录见当日会话）：

- 渐进式的免费窗口恰好是分布式轰炸/批量注册的盲区：代理池重置 IP 计数、
  低速慢打不触目标阈值、全部成功的攻击永远不触发「失败后开启」；
- 阿里云 2.0 的**无痕/智能验证**让「每次校验」≠「每次弹滑块」：正常用户无感通过，
  可疑请求才出交互。UX 代价被产品形态消解；
- BFF 代理（gosdk）场景 IP 塌缩，按 IP 计数的渐进式会误伤整个子系统；
  captcha token 随请求走，与 IP 无关，天然适配。

诚实的边界：打码平台可以代解，首次即校验不是绝对免疫，而是把攻击成本从免费变成
按条计费。因此配套**全局发送熔断**（P1-2）做费用硬顶，阿里云 SMS 控制台侧再设
单号日发送上限（厂商兜底）。

## 二、服务端

- 覆盖端点：`POST /v1/auth/sms/send`、`POST /v1/auth/email/send-code`、
  `POST /v1/auth/password/forgot`（三个公开发码路径）。已登录的自助发码
  （`/me/sms/self`）不校验——目标由服务端解析，且已有登录态摩擦。
- 请求体新增 `captcha_token`：前端 SDK 回调给出的 `captchaVerifyParam`，
  **原样透传，禁止任何修改**。阿里云侧一次性消费，重放返回 F008/F018。
- 校验实现：`api/internal/infra/captcha`（ACS3-HMAC-SHA256 签名，POST
  `VerifyIntelligentCaptcha`，version 2023-03-05）。不复用 aliyunrpc（那是
  RPC V1 签名且丢弃响应体）。服务端显式传 `SceneId` 防前端篡改场景（F012）。
- 判定语义（`httpx.requireCaptcha`）：
  | 情况 | 响应 |
  | --- | --- |
  | 开关关 / verifier 未装配 | 直接放行 |
  | 缺 token | 400 `CAPTCHA_REQUIRED` |
  | `VerifyResult=false`（风险/重放/交互失败） | 400 `CAPTCHA_INVALID`，**永远拦截** |
  | 校验接口调用异常（网络/5xx/非 Success） | 默认 503 `CAPTCHA_UNAVAILABLE`（fail-closed）；`DAUTH_CAPTCHA_FAIL_OPEN=true` 时放行 + Error 日志 |
  | `VerifyCode=T002`（阿里云 QPS 容灾自动放行） | 放行但打 Error 告警（该窗口无防护） |
- dev 环境默认用 Mock 校验器：固定 token `dev-captcha-pass`（`captcha.DevToken`），
  不依赖阿里云凭据；**dev 显式配了 `DAUTH_CAPTCHA_ACCESS_KEY_ID` + `SCENE_ID`
  时同样走真实阿里云校验**（本地联调真实验证码流程用，2026-12-20 实测通过）。
- 配置探针：`GET /v1/auth/captcha-config`（公开）→ `{enabled, scene_id, prefix, region}`；
  关闭时只返回 `{enabled:false}`，不暴露场景信息。

### 全局发送熔断（P1-2，独立于 captcha 开关，默认生效）

`codes.Issue` 新增按渠道的全局桶：`DAUTH_SMS_GLOBAL_HOUR=500`、
`DAUTH_SMS_GLOBAL_DAY=5000`、`DAUTH_EMAIL_GLOBAL_HOUR=500`、
`DAUTH_EMAIL_GLOBAL_DAY=5000`（0=关闭该维度；窗口为固定 24h，非自然日）。
命中返回 429 `GLOBAL_SEND_LIMIT` 并打 `slog.Error`（告警信号）。

## 三、前端（本仓库 web / packages/admin / packages/sdk）

- SDK：`getCaptchaConfig()`；`sendSms / sendEmail / forgotPassword` 追加可选
  `captchaToken` 参数（向后兼容，不传则不带字段）。
- `packages/admin/src/captcha.ts`（`useCaptcha`）：页面挂载时问一次配置探针；
  enabled 时设 `window.AliyunCaptchaConfig={region,prefix}` → 动态加载官方 JS
  （必须动态引入，不得本地化）→ `initAliyunCaptcha` popup 模式绑定发送按钮。
  初始化同时提供 V2（`captchaVerifyCallback`）与 V3（`success/fail`）回调兼容两代架构。
- 已接入页面：LoginPage（短信登录）、RegisterPage（邮箱注册）、ForgotPage（重置密码）、
  BindPhonePage（绑定手机）、SecurityPage（改绑手机/邮箱，弹窗内按钮用官方 FAQ Q1
  的「隐藏触发按钮 + 共享实例」模式）。
- **开关关闭时页面走原 @click 直发，行为与从前逐字节一致**；探针失败也按关闭处理
  （服务端开关才是最终闸门）。

## 四、控制台两个参数：prefix 与 ekey

- **prefix（身份标）：必需**。前端 SDK 初始化的全局参数
  （`AliyunCaptchaConfig.prefix`），已实现：`DAUTH_CAPTCHA_PREFIX` →
  `/v1/auth/captcha-config` → 前端。
- **ekey：当前不需要**。它只用于 **V3 架构的可选「加密模式」**：服务端用 ekey
  把 `sceneId&timestamp&expireTime` 做 AES-256-CBC 加密生成 `EncryptedSceneId`
  给前端初始化，防止 sceneId 泄露被盗用；V2 架构完全用不到。
  我们的服务端二次校验已显式传 SceneId 防篡改（F012），sceneId 本身类似 appid
  属公开信息，加密模式收益有限。**控制台不要开启场景的「加密模式」开关**；
  将来若要开，需补 `DAUTH_CAPTCHA_EKEY` + EncryptedSceneId 生成接口 + 前端传参。

## 五、开启步骤（生产）

1. 阿里云控制台开通验证码 2.0，创建 **Web/H5** 接入场景，记下 `SceneId` 与
   概览页「身份标」`prefix`；RAM 用户授 `AliyunYundunAFSFullAccess`。
2. `.env.prod` 填 `DAUTH_CAPTCHA_SCENE_ID` / `DAUTH_CAPTCHA_PREFIX`
   （AK 留空回退通用密钥），`DAUTH_CAPTCHA_ENABLED=true`。
3. 重启容器（`docker compose -f docker-compose.yml --env-file .env.prod up -d`）。
4. 验证：登录页发码正常（正常用户应无感）；不带 token  curl 发码 → 400
   `CAPTCHA_REQUIRED`；`/v1/auth/captcha-config` 返回 enabled=true。
5. 关闭回退：`DAUTH_CAPTCHA_ENABLED=false` 重启即可，无需回滚代码。

## 六、对其它项目的影响（待办，本次未动）

- **子系统 BFF（gosdk）**：`SendSMS` 签名未变（不带 token）。开关开启后，
  经 BFF 代理的发码会被 `CAPTCHA_REQUIRED` 拒绝。需要：gosdk `SendSMS` 增加
  captchaToken 透传参数，子系统前端（小程序用阿里云小程序 SDK / web-view H5）
  取 token 经后端透传。**在各子系统接入完成前，不要开启生产开关**，
  或先只在本仓库 web 直连路径灰度。
- TS SDK 为向后兼容变更，子系统升级依赖后按需传 token 即可。
- 登录失败 ≥3 次后渐进式 captcha（P1-1 的补充层）尚未实现，后续排期。
