<script setup lang="ts">
import { onMounted, ref } from "vue";
import { useRoute, useRouter } from "vue-router";
import { NForm, NFormItem, NInput, NButton, useMessage } from "naive-ui";
import { useAdminClient } from "../../client";
import { useAuthPaths } from "../../paths";
import { errMessage } from "../../labels";
import { useCaptcha } from "../../captcha";
import { useAuthFeatures } from "../../features";
import AuthShell from "./AuthShell.vue";

const router = useRouter();
const route = useRoute();
const client = useAdminClient();
const paths = useAuthPaths();
const message = useMessage();
const email = ref("");
const code = ref("");
const password = ref("");
const sending = ref(false);
const loading = ref(false);

// 回登录页透传 client/return_to：SSO 流程中重置完密码，登录成功仍能回跳子系统
function goLogin() {
  router.push({ path: paths.login(), query: route.query });
}

// 人机验证：服务端开关开启时 SDK 接管发送按钮，关闭时走原 @click 直发。
const captcha = useCaptcha(client, "email");
const captchaEnabled = captcha.enabled;
// 密码重置入口关停时整页提示（后端 API 同样 403）。
const { features, load: loadFeatures } = useAuthFeatures(client);

async function bizSend(captchaVerifyParam: string): Promise<boolean> {
  sending.value = true;
  try {
    await client.sendEmail(email.value, "reset_password", captchaVerifyParam || undefined);
    message.success("如邮箱存在将收到验证码");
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
  if (!features.value.password_reset) return;
  await captcha.loadConfig();
  await captcha.bind("#dauth-forgot-send-btn", "#dauth-forgot-captcha", bizSend);
});

async function submit() {
  loading.value = true;
  try {
    await client.resetPassword(email.value, code.value, password.value);
    message.success("密码已重置");
    goLogin();
  } catch (e: unknown) {
    message.error(errMessage(e));
  } finally {
    loading.value = false;
  }
}
</script>

<template>
  <AuthShell title="重置密码">
    <div v-if="!features.password_reset" class="closed-tip">
      <p>密码重置暂时关闭，恢复时间另行通知。</p>
      <n-button text type="primary" @click="goLogin">返回登录</n-button>
    </div>
    <n-form v-else :show-label="false" :show-feedback="false" class="form">
      <n-form-item>
        <n-input v-model:value="email" size="large" round placeholder="请输入邮箱" />
      </n-form-item>
      <n-form-item>
        <div class="dauth-code-row">
          <n-input v-model:value="code" size="large" round placeholder="请输入验证码" />
          <n-button
            id="dauth-forgot-send-btn"
            size="large"
            round
            :loading="sending"
            @click="captchaEnabled ? undefined : send"
          >
            发送验证码
          </n-button>
        </div>
        <!-- 验证码弹窗挂载点（仅服务端开关开启时由 SDK 使用） -->
        <div id="dauth-forgot-captcha"></div>
      </n-form-item>
      <n-form-item>
        <n-input
          v-model:value="password"
          size="large"
          round
          type="password"
          show-password-on="click"
          placeholder="新密码：至少 8 位"
        />
      </n-form-item>
    </n-form>
    <div v-if="features.password_reset" class="primary-action">
      <n-button type="primary" size="large" round block :loading="loading" @click="submit">
        重置密码
      </n-button>
    </div>
    <div class="alt-row">
      <n-button text type="primary" @click="goLogin">返回登录</n-button>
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
