# 演示登录（随机种子身份）

运营演示用：指定的**触发账号**完成真实鉴权后，签发的登录态被替换成**种子池里
随机一个用户**。每次登录独立随机，同一个人反复登录会换不同身份。

默认关闭。配置触发账号 ID 列表后才生效，生产可用。

## 配置

| 环境变量 | 说明 | 默认 |
| --- | --- | --- |
| `DAUTH_DEMO_LOGIN_USER_IDS` | 触发账号的用户 ID，逗号分隔（22 位字母数字串） | 空 = 关闭 |
| `DAUTH_DEMO_LOGIN_POOL` | 种子池的邮箱 LIKE 模式 | `seed%@x-rv.com` |

```bash
DAUTH_DEMO_LOGIN_USER_IDS=ri09gjrl92dcvjuxltf6ip,另一个ID
DAUTH_DEMO_LOGIN_POOL=seed%@x-rv.com
```

种子池就是那批模拟用户（`seed000@x-rv.com` ~ `seed099@x-rv.com`，头像
`avatar/100/NNN.jpg`）。用邮箱模式圈定而不是写死 ID：以后新增种子用户自动入池。

## 行为

- **鉴权不变**：触发账号仍用自己的密码/验证码正常校验，替换只发生在签发环节。
- **收口点**：`auth.issueToken`（`api/internal/modules/auth/service.go`）。短信、
  密码、邮箱、邮箱注册、微信小程序五条登录路径都经过它，一处替换全覆盖。
- **全链路跟随种子身份**：JWT 的 `sub`、refresh 会话登记的 UserID、`/v1/me`、
  登录响应里的用户资料，全部是种子用户。下游（d-note / d-camp 等）验签、取资料
  走正常链路，**零改动**。
- **续期不重抽**：refresh 续期沿用会话里的种子身份，不会每次续期换人。
- **last_login 记在种子头上**：种子用户的最近登录时间会更新（预期效果，让演示
  列表更真实）；触发账号自己的登录时间不更新。
- `is_new_user` 恒为 `false`（种子不是本次新建的）。

## 护栏

1. **默认关闭**：`DAUTH_DEMO_LOGIN_USER_IDS` 为空时完全没有这段行为。
2. **管理员触发项被忽略**：列表里若混入带 admin/superadmin 角色的账号，该项
   不生效并打 WARN，不影响其它项。防止拿管理员当演示入口。
3. **池内双重过滤**：只取 `active`、未软删、且无管理角色的用户
   （`store.DemoPoolUsers`）。即使池模式配错也签不出管理员 token。
4. **池空/查询失败回退正常登录**：不挡登录，打 WARN。
5. **审计日志**：每次替换打 INFO（`trigger_user` → `seed_user` + 昵称）。

## 触发账号怎么建

专用演示号，**不要用真实账号或管理员**。普通 `user` 角色、设一个密码即可：

- 后台「新建用户」填邮箱 + 密码，或
- 直接 SQL（参考 `tmp/` 下的一次性脚本形态）：`auth_users` + `auth_identities`
  （type=email，verified_at=now）+ `auth_user_roles`（user 角色）。

建好后把它的 22 位 ID 填进 `DAUTH_DEMO_LOGIN_USER_IDS`。

## 测试

`api/internal/modules/auth/demo_login_test.go`，需要 `PG_TEST_DSN` +
`REDIS_TEST_ADDR`（缺则跳过）。覆盖：命中替换、未命中、默认关闭、池空回退、
管理员触发忽略、池排除管理员/停用、随机分布、refresh 跟随种子。

```bash
cd api
PG_TEST_DSN="postgres://postgres:postgres@localhost:5432/<测试库>?sslmode=disable" \
  REDIS_TEST_ADDR="localhost:6379" go test ./internal/modules/auth/ -run TestDemo
```

> 注：多个依赖真库的包**并行共用同一个测试库**会互相污染（admin 的分页/计数
> 断言对残留数据敏感），这是既有问题。逐包用独立库跑，或 `-p 1` 串行。