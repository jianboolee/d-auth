# TODO


## 计划落地

## 待落实
- [ ] 上线微信小程序登录 fail-closed（`DAUTH_WECHAT_MOCK` 默认 false）与这批认证加固：`make docker-push` → 业务机 `deploy-prod.sh`；nginx `limit_req` 另需 `make nginx-push`。见 `docs/incident-2026-12-19-wechat-mock-accounts.md`
- [ ] 修正 `web_dask` 的 `wechat_app_id`（当前误填成手机号 `18610866643`），否则 fail-closed 上线后该应用登录会稳定报 `WECHAT_FAILED`
- [ ] 登录成功/建号事件落审计日志，并加「新账号创建速率」聚合告警（本次刷号只能靠 `impl=mock` 日志倒推）
- [ ] 修复 access cookie 到期后业务侧无法判断“还能续期”的问题（见 `docs/cookie.md`「已知缺口」）：优先增加非敏感 `dauth_signed_in` 标记 cookie，业务后端据此返回 401 触发续期；不要改 refresh cookie 的 Path
- [ ] 
- [ ] 
- [ ]

## 待定

## 已完成


- [x] 后台管理添加一个dashboard， 显示 用户总数、今日注册、昨日注册的基础统计数据

- [x] 账户安全里修改密码、更换手机号等交互改为弹窗而不是抽屉。

- [x] 注销账号的时候需要手机号短信验证。