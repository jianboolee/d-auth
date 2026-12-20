// 发码端点人机验证（阿里云验证码 2.0）的前端接入。
//
// 契约（docs/captcha.md）：
//   - 页面挂载时 loadConfig() 问一次 GET /v1/auth/captcha-config；
//     enabled=false 时什么都不做，页面保持原 @click 直发流程（行为与从前一致）；
//   - enabled=true 时尽早动态加载官方 JS 并 bind() 到发送按钮：SDK 接管点击，
//     无痕/智能判定，可疑才弹滑块；通过后回调 biz(captchaVerifyParam)，
//     业务请求（发码）在回调里带 token 发出；
//   - 服务端是最终闸门：前端探针失败按关闭处理不影响可用性，但开关真开着时
//     不带 token 的发码会被 400 CAPTCHA_REQUIRED 拒绝。
//
// 初始化同时提供 V2（captchaVerifyCallback）与 V3（success/fail）两套回调，
// 兼容两种架构的实例；biz 返回业务是否成功，失败时 SDK 刷新验证（V3 重新初始化）。
import { ref } from "vue";
import type { DAuthClient } from "@donktech/d-auth-sdk";

declare global {
  interface Window {
    AliyunCaptchaConfig?: { region: string; prefix: string };
    initAliyunCaptcha?: (opts: Record<string, unknown>) => void;
  }
}

const SDK_URL = "https://o.alicdn.com/captcha-frontend/aliyunCaptcha/AliyunCaptcha.js";

let sdkPromise: Promise<void> | null = null;

function loadSdk(): Promise<void> {
  if (window.initAliyunCaptcha) return Promise.resolve();
  if (!sdkPromise) {
    sdkPromise = new Promise<void>((resolve, reject) => {
      const s = document.createElement("script");
      s.src = SDK_URL;
      s.onload = () => resolve();
      s.onerror = () => {
        sdkPromise = null;
        reject(new Error("captcha sdk load failed"));
      };
      document.head.appendChild(s);
    });
  }
  return sdkPromise;
}

export type CaptchaChannel = "sms" | "email" | "any";

export function useCaptcha(client: DAuthClient, channel: CaptchaChannel = "any") {
  const enabled = ref(false);
  let sceneId = "";
  let prefix = "";
  let region = "cn";
  let configLoaded = false;

  async function loadConfig(): Promise<void> {
    if (configLoaded) return;
    configLoaded = true;
    try {
      const cfg = await client.getCaptchaConfig();
      // 分通道生效值；旧服务端无字段时回退总开关。
      const emailOn = cfg.email_enabled ?? cfg.enabled;
      const smsOn = cfg.sms_enabled ?? cfg.enabled;
      enabled.value =
        channel === "sms" ? !!smsOn : channel === "email" ? !!emailOn : !!(emailOn || smsOn);
      sceneId = cfg.scene_id ?? "";
      prefix = cfg.prefix ?? "";
      region = cfg.region ?? "cn";
    } catch {
      // 探针失败按关闭处理：页面仍可直发，服务端开关才是最终闸门。
      enabled.value = false;
    }
  }

  /**
   * 把验证码绑定到发送按钮。biz(param) 执行真实发码请求并返回业务是否成功。
   * 调用前页面 DOM 里必须已存在 buttonSelector / elementSelector 指向的元素。
   * enabled=false 时为空操作。
   */
  async function bind(
    buttonSelector: string,
    elementSelector: string,
    biz: (captchaVerifyParam: string) => Promise<boolean>,
  ): Promise<void> {
    if (!enabled.value) return;
    // 官方要求：先设全局配置，再动态引入 JS，且初始化尽量前置（与验证间隔 > 2s）。
    window.AliyunCaptchaConfig = { region, prefix };
    await loadSdk();
    const init = () => {
      window.initAliyunCaptcha?.({
        SceneId: sceneId,
        mode: "popup",
        element: elementSelector,
        button: buttonSelector,
        slideStyle: { width: 360, height: 40 },
        language: "cn",
        // V2 架构：业务请求在回调内发出，返回验证/业务结果。
        captchaVerifyCallback: async (captchaVerifyParam: string) => {
          const ok = await biz(captchaVerifyParam);
          return { captchaResult: ok, bizResult: ok };
        },
        onBizResultCallback: () => {},
        // V3 架构：验证通过后回调 success；业务失败需要重新初始化才能再次验证。
        success: async (captchaVerifyParam: string) => {
          const ok = await biz(captchaVerifyParam);
          if (!ok) init();
        },
        fail: () => {},
        getInstance: () => {},
      });
    };
    init();
  }

  return { enabled, loadConfig, bind };
}
