<script setup lang="ts">
import { onMounted, ref } from "vue";
import { useRoute, useRouter } from "vue-router";
import { NForm, NFormItem, NInput, NButton, useMessage } from "naive-ui";
import { useAdminClient } from "../../client";
import { useAuthSession } from "../../session";
import { useAuthPaths } from "../../paths";
import { resolveReturnTo } from "../../returnto";
import { errMessage } from "../../labels";
import { useCaptcha } from "../../captcha";
import { useAuthFeatures } from "../../features";
import AuthShell from "./AuthShell.vue";

const router = useRouter();
const route = useRoute();
const client = useAdminClient();
const session = useAuthSession();
const paths = useAuthPaths();
const message = useMessage();
const email = ref("");
const code = ref("");
const password = ref("");
const nickname = ref("");
const sending = ref(false);
const loading = ref(false);

// 人机验证：服务端开关开启时 SDK 接管发送按钮，关闭时走原 @click 直发。
const captcha = useCaptcha(client, "email");
const captchaEnabled = captcha.enabled;
// 注册入口关停时整页提示（后端 API 同样 403，前端只是不让用户白填表）。
const { features, load: loadFeatures } = useAuthFeatures(client);

async function bizSend(captchaVerifyParam: string): Promise<boolean> {
  sending.value = true;
  try {
    await client.sendEmail(email.value, "register", captchaVerifyParam || undefined);
    message.success("验证码已发送");
    return true;
  } catch (e: unknown) {
    message.error(errMessage(e));
    return false;
  } finally {
    sending.value = false;
  }
}

async function send() {
  await bizSend("");
}

onMounted(async () => {
  await loadFeatures();
  if (!features.value.email_register) return;
  await captcha.loadConfig();
  await captcha.bind("#dauth-register-send-btn", "#dauth-register-captcha", bizSend);
});

async function submit() {
  loading.value = true;
  try {
    const res = await client.emailRegister(email.value, code.value, password.value, nickname.value);
    session.setUser(res.user);
    // 注册也可能由子系统 SSO 流程带进来（return_to 命中白名单则回跳）
    const back = await resolveReturnTo(route);
    if (back) window.location.replace(back);
    else router.push(paths.profile());
  } catch (e: unknown) {
    message.error(errMessage(e));
  } finally {
    loading.value = false;
  }
}
</script>

<template>
  <AuthShell title="邮箱注册">
    <div v-if="!features.email_register" class="closed-tip">
      <p>邮箱注册暂时关闭，恢复时间另行通知。</p>
      <n-button text type="primary" @click="router.push(paths.login())">返回登录</n-button>
    </div>
    <n-form v-else :show-label="false" :show-feedback="false" class="form">
      <n-form-item>
        <n-input v-model:value="nickname" size="large" round placeholder="昵称：怎么称呼你" />
      </n-form-item>
      <n-form-item>
        <n-input v-model:value="email" size="large" round placeholder="请输入邮箱" />
      </n-form-item>
      <n-form-item>
        <div class="dauth-code-row">
          <n-input v-model:value="code" size="large" round placeholder="请输入验证码" />
          <n-button
            id="dauth-register-send-btn"
            size="large"
            round
            :loading="sending"
            @click="captchaEnabled ? undefined : send"
          >
            发送验证码
          </n-button>
        </div>
        <!-- 验证码弹窗挂载点（仅服务端开关开启时由 SDK 使用） -->
        <div id="dauth-register-captcha"></div>
      </n-form-item>
      <n-form-item>
        <n-input
          v-model:value="password"
          size="large"
          round
          type="password"
          show-password-on="click"
          placeholder="密码：至少 8 位"
        />
      </n-form-item>
    </n-form>
    <div v-if="features.email_register" class="primary-action">
      <n-button type="primary" size="large" round block :loading="loading" @click="submit">
        注册
      </n-button>
    </div>
    <div class="alt-row">
      <n-button text type="primary" @click="router.push(paths.login())">返回登录</n-button>
    </div>
  </AuthShell>
</template>

<style scoped>
.closed-tip {
  text-align: center;
  color: var(--dauth-text-secondary, #6b6b6b);
  padding: 24px 0;
}
.form {
  margin-bottom: 16px;
}
.primary-action {
  min-height: 48px;
}
.alt-row {
  display: flex;
  justify-content: center;
  margin-top: 24px;
}
</style>
