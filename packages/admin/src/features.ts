// 自助入口开关（GET /v1/auth/features）的前端读取：注册/忘记密码入口据此隐藏，
// 与后端 API 闸门同一事实源。探针失败按开放处理——后端开关才是最终闸门，
// 前端只是不让用户点死按钮。模块级缓存：一次 SPA 会话只问一次。
import { ref } from "vue";
import type { AuthFeatures, DAuthClient } from "@donktech/d-auth-sdk";

const OPEN: AuthFeatures = { email_register: true, password_reset: true, sms_auto_register: true };

let cached: Promise<AuthFeatures> | null = null;

export function useAuthFeatures(client: DAuthClient) {
  const features = ref<AuthFeatures>({ ...OPEN });
  async function load(): Promise<void> {
    if (!cached) {
      cached = client.getAuthFeatures().catch(() => ({ ...OPEN }));
    }
    features.value = await cached;
  }
  return { features, load };
}
