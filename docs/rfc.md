# Native Shell Cloud　从一张个人清单到跨云迁移

**RFC 0.5　/　2026-12-22　/　设计提案 + POC（本地替身，另有一次真实云上的往返）**  
**首发** Cloudflare　　**迁移目标** AWS Amplify Gen 3　　**返回** Cloudflare 新 D1 库

个人开发者先在自己的 Cloudflare 账号发布一个私有 Todo。需要 PostgreSQL、AWS 组织治理或现有云资源时，带着用户和数据迁到 AWS。之后按当前数据规模和功能需求决定能否迁回。整个往返保持同一份业务源码。

> 首次 Cloudflare 部署以 180 秒内登录、写入、刷新读回为目标。迁移允许短暂停写和重新登录。示例命令是拟议的 nshc 接口。§02 的时间是预算，不是实测。POC 默认用 SQLite 代替 D1、用 PostgreSQL 16 代替 Amplify 数据库，跑通模型编译、两端 DDL、权限和往返迁移（§07）；同一套代码另在真实的 Cloudflare 与 AWS 上各跑过一次，实测结果见 [verification.md](verification.md)。
>
> **0.4 相对 0.3 的修订**　① 新增成员清单与成员生命周期（§03、§05）② 标题规范化写死字符集和计数口径（§05）③ 切换前允许探针身份在真实目标上做写入验收（§06）④ 定义切换后旧入口的行为（§06）⑤ CF 退出与换账号进入宿主方法（§03）⑥ 补回 0.2 的迁移特权约束、超时读回流程和生产路径说明（§05、§07）。

> **0.5 相对 0.4 的修订**　目标从“一个 Web 应用”改为“nsh 的全部客户端产物”（iOS、Android、macOS、Windows、Linux、Web、终端）。为此改了四处：① 生成的客户端是纯 TS，直接用 nsh 的 `fetch` 和 `Storage`，不再经过 Web 宿主的 `host.call`（§03）② CF 端登录由 Worker 自己做邮箱验证码并签发令牌，不再使用 Cloudflare Access（§03–§05）③ 应用使用一个不随迁移变化的入口地址（§06）④ AWS 端增加一个入口函数，说与 Worker 完全相同的 HTTP 协议，登录也由它自己做；不再使用 Amplify Auth 和托管数据 API，数据隔离仍由 PostgreSQL RLS 强制（§03–§05）。

## 01　三个命令，三个可以验收的结果

```sh
nshc init todo --owner you@example.com
cd todo
nshc deploy --target cf

# 在 CF 上使用一段时间后
nshc migrate --to aws

# 在 AWS 上继续使用，产生新数据后
nshc migrate --to cf
```

| 操作 | 开发者能看到什么 | 成功判据 |
|---|---|---|
| 首发 | 一个只有获准邮箱能登录的入口地址 | 本人能新增、勾选、刷新读回，匿名访问被拒 |
| 迁往 AWS | 新的托管地址，同一份个人清单 | A 仍只能看到 A 的记录，B 同理。原端停止写入 |
| 迁回 CF | 原 CF 入口连接一份新 D1 数据库 | AWS 新增、更新和删除全部保留，旧端继续拒写 |

**零代码变更的边界**　同一版本 App.tsx、cloud.ts、nsh.json 和依赖锁保持字节一致。自动生成的客户端、云配置、DDL、运行时参数和资源 ID 随目标改变。迁移前后比较受控源码清单摘要，不能仅凭 Git 工作区干净判定。云账号授权、OTP 登录、身份关联和切换确认仍需用户参与。默认域名会改变，使用自有域名需要提前验证 DNS、证书与认证回调。

## 02　Todo 演示脚本

### 第一幕　先把个人项目放到 Cloudflare

起点是已安装版本匹配的 nshc、NSH Web 工具链和 CF 适配器依赖，已授权的 Cloudflare 账号具备 Workers、D1 和 Email Service，且已有一个完成发信接入的域名（`wrangler email sending enable <domain>`），开发者能收取验证码。域名接入和 DNS 生效不计入 180 秒：没有可发信域名时首发无法完成登录，预检直接说明。未预建应用或数据库。首次开户、登录授权、安装和团队级设置另测总耗时。缺少共享设置时给一次性引导，不静默修改整个团队的策略。

| 计时 | 预算 | 实际工作 |
|---|---:|---|
| 0–10 秒 | 10 秒 | init 解包 Todo 模板，进入目录 |
| 10–30 秒 | 20 秒 | deploy 显示目标账号、获准邮箱、资源和计费范围。确认并打包 NSH Web |
| 30–75 秒 | 45 秒 | 建 D1、应用模型、绑定 Worker 和发信，写入获准邮箱 |
| 75–120 秒 | 45 秒 | 发布静态资源和 API，确认未登录者无法读写，核对部署版本 |
| 120–180 秒 | 60 秒 | 打开网址、接收验证码、登录、新增 T1、勾选并刷新读回 |

```text
$ nshc deploy --target cf
Account    <cf-account>  ·  Private Todo
Allow      <your-email>
Create     Worker + Static Assets + D1 + Email binding
Continue? [y/N] y
...
Ready      https://todo.example.com
```

部署完成后，A 创建“发布第一个 NSH 应用”，勾选刷新验证，随后取消勾选，作为迁移前的 T1。再创建临时任务 T2。在独立会话中，让另一位已获准用户 B 创建 T3。B 用于隔离回归，不占首个用户首次成功的计时。实际个人项目只有 A 时只需关联 A。离线示例从这三条数据开始。

### 第二幕　原样迁往 AWS

```sh
nshc migrate --to aws
```

CLI 先只读检查 AWS 账号、区域、目标服务、模型、权限、容量与费用。用户确认后创建隔离的 Amplify 目标，打开两端登录并核对绑定。源端保持服务直至目标就绪。只有在两端身份、临时权限和目标资源都准备好后才暂停源端写入。

```text
Source       cf-01     D1
Target       aws-01    PostgreSQL
Source code  unchanged
Identities   2 / 2 verified
Write lock   cf-01
Snapshot     3 records · 2 owners
Compare      3 / 3 identical · owner checks passed
Switch? [y/N] y
Active       aws-01    <new-url>
```

A 在 AWS 上执行三件事。勾选 T1，删除 T2，新增 T4“检查迁回后的数据”。B 的 T3 保持不变。无须编辑源码，登录页外观可由目标平台决定。

### 第三幕　把 AWS 上的新状态迁回 CF

```sh
nshc migrate --to cf
```

CLI 检查当前业务能力、CF 账号限制、发信配置和新 D1 容量。通过后建立 cf-02。原 cf-01 保留为只读历史，不能直接重新启用。冻结 AWS 后按最新全量快照载入 cf-02，验证完毕再更新 Worker 绑定和入口。

| 稳定 ID | 用户 | cf-01 离开前 | aws-01 刚导入 | aws-01 使用后 | cf-02 返回后 |
|---|---|---|---|---|---|
| T1　发布第一个 NSH 应用 | A | 待办 | 待办 | 已完成 | **已完成** |
| T2　临时任务 | A | 待办 | 待办 | 已删除 | **不存在** |
| T3　仅 B 可见的采购单 | B | 待办 | 待办 | 待办 | **仅 B 可见** |
| T4　检查迁回后的数据 | A | 不存在 | 不存在 | 待办 | **待办** |

**两次迁移前后都是 3 行。** 只对比行数会漏掉 T2 复活、T4 丢失、T1 状态错误和 T3 归属错误。按稳定 ID 排序，对比完整业务字段和分用户集合，并通过普通身份直接请求目标 API。

`scripts/demo.sh` 按这三幕在本地替身上跑一遍并打印这张表；`internal/migrate/recovery_test.go` 覆盖“漏导一行时校验失败并恢复原端写入”。

## 03　用户只维护一个项目

| 文件 | 作用 |
|---|---|
| `App.tsx` | NSH UI、业务交互，调用生成的 auth 和 db |
| `cloud.ts` | 应用级 IaC、邮箱登录、集合、字段和权限 |
| `nsh.json` | NSH 元信息，以及只列入口域名的网络白名单 |
| `cloud.members.json` | 成员清单：许可邮箱与角色。等同访问控制列表，随 Git 提交并在 PR 中审查 |
| `nshc.lock`、`cloud/history/` | CLI 自动维护的版本锁和不可变模型历史，随 Git 提交 |
| `generated/`、`.nshc/` | 自动生成的客户端、类型、临时计划与缓存，不提交 |

**cloud.ts**　唯一手写的云端声明。Provider 由命令选择。目标账号、区域和资源 ID 记录在 `.nshc/` 或 CI 受保护变量中，不提交。许可邮箱只来自 `cloud.members.json`，由 `nshc members add|remove|list` 维护，不手写云端策略。

```json
{ "version": 1, "members": [{ "email": "a@example.com", "role": "owner" }] }
```

公开仓库可用 `--members-file` 指向仓库外的同格式文件。deploy 和 migrate 读取该清单，同步为两端的成员记录（CF 的 Worker 只给清单内的邮箱发验证码），规则见 §05。

```ts
import { app, auth, collection, field } from 'nsh-cloud'

export default app({
  auth: auth.emailOTP(),
  todos: collection({
    title: field.string().trim().min(1).max(200),
    done: field.boolean(false)
  }).owner()
})
```

**App.tsx**　节选。模板是一个完整的 nsh 应用（`mount`、登录界面、列表），同一份源码用于全部目标。登录在应用内完成：输入邮箱，再输入邮件里的 6 位验证码。

```tsx
import { auth, db, CloudError } from './generated/cloud'

await auth.start(email)               // 请求验证码；邮箱是否获准，返回相同
const user = await auth.verify(email, code)   // 登录，会话存在本机
await auth.currentUser()              // 读本机会话，不发请求
await auth.signOut()

const todos = await db.todos.list()
await db.todos.create({ title })      // 自带请求 ID，网络失败时用同一 ID 重试
await db.todos.update(id, { done: true })
await db.todos.delete(id)
// 失败统一抛 CloudError，code 为 network、invalid_code、not_member、frozen、moved 等
```

### 平台原生的含义

```mermaid
flowchart TD
  A["App.tsx 与 cloud.ts"] --> B["nshc · Go"]
  B --> C["模型、权限与可迁移性检查"]
  C --> D["Cloudflare 适配器"]
  C --> E["AWS 适配器"]
  D --> F["Worker：登录、API、Web 静态资源"]
  F --> G["D1"]
  E --> H["Amplify"]
  H --> I["入口函数：登录、API"]
  I --> J["PostgreSQL 与 RLS"]
```

借鉴 NSH 的共同应用模型与平台后端、NSGo TSX 的同仓开发和无头测试、Zeabur OSS 的变更预览与真实状态核对。前端和业务声明用 TypeScript，CLI、模型编译器和适配器用 Go。CF 使用生成的 Worker，AWS 使用一个入口函数（Go，按函数部署，不是常驻服务）。两者对客户端是同一个协议：同样的路由、状态码和错误码。这样一份客户端、一个安装包在迁移前后都能用。首版无需常驻跨云网关或中心账号系统。

沿用 Amplify 的同仓、声明式体验。nshc 只解析允许的 TS 声明，不在持有部署权限的进程中执行项目脚本。生成类型、客户端及目标原生 IaC。SQL、索引、权限与不可变迁移文件可审计，日常开发默认隐藏。历史按目标冻结，不能拿 D1 的 SQL 文件直接交给 PostgreSQL。首次引入另一目标时按同一模型版本生成该平台的基线，记录在发布产物中。

**客户端通道**　`generated/cloud.ts` 在应用内运行，只用所有目标都有的三样东西：全局 `fetch`、`crypto` 和 nsh 的 `Storage`。不使用 `host.call`：nsh 规定没有外层应用承载时该调用失败，独立安装的原生应用因此用不了宿主方案。每个请求带 `Authorization: Bearer <令牌>`，不使用 Cookie，所以没有跨站请求伪造的入口。Web 产物默认与 API 同源，入口不发 CORS 头；托管在别处的 Web 产物要在 `cloud.ts` 的 `origins` 里逐个列出来源，入口只对名单内的来源应答跨域请求，不支持通配符（`docs/protocol.md` 的 “Other origins”）。自托管的应用用 `configure({ endpoint, storage })` 在运行时指定入口或自定义 `SessionStorage`，每个入口的会话分开保存，令牌只发给签发它的入口。禁止通用 URL 代理、原始 SQL 与导出令牌。

`nsh.json` 的 `capabilities.network.hosts` 只列入口域名。nsh 按这份白名单放行请求，名单外的地址发不出去（已实测）。

**会话**　登录成功后 Worker 返回一个随机令牌，有效期 30 天，服务端只存它的 SHA-256。客户端默认把令牌存进 `nsh` 的 `Storage`（普通键值存储，不引入任何外部依赖），同时导出 `SessionStorage` 接口并支持通过 `configure({ storage })` 接入平台钥匙串/安全存储封装（支持同步与异步实现）。

**退出与换账号**　`signOut` 先清本机会话，再通知服务端作废令牌；离线时本机照样退出。退出后发出的请求返回 401；退出时仍在途的响应被丢弃，不会把旧会话写回来。两端验收同一组用例：退出后私有请求返回 401；A 退出、B 登录后界面不出现 A 的迟到响应。

## 04　只承诺能双向验证的组件

| 应用行为 | Cloudflare 原生实现 | AWS 原生实现 | 共同验收条件 |
|---|---|---|---|
| 访问应用 | Web：Workers Static Assets；原生与终端：`nsh package` 的安装包 | Web：Amplify Hosting；原生同左 | HTTPS、版本可核对、全部产物使用同一个入口地址 |
| 邮箱无密码登录 | Worker 签发验证码，经 Cloudflare Email Service 发信 | 入口函数签发验证码，经 Amazon SES 发信 | 同一套规则和同一组测试。获准用户可登录、退出、换账号。迁移后重新登录 |
| 待办持久化 | Worker 绑定 D1 | 入口函数 + PostgreSQL | 相同 ID、默认值、校验、CRUD、稳定分页 |
| 个人数据隔离 | 生成的 Worker 逐次检查身份并限制读写范围 | 入口函数只设置请求角色和身份声明，不加归属过滤；列授权 + PostgreSQL RLS 决定可见行 | A、B 和匿名请求通过相同的黑盒用例 |

**安全要求必须明确层级。** 本模板的 owner 约定覆盖普通客户端的全部数据访问。CF 依赖受信任的 Worker，D1 没有本方案所需的 PostgreSQL RLS。项目若要求数据库自身必须强制隔离，CF 预检直接拒绝。禁止用开发者自行拼接的 SQL、仅在前端过滤或偷偷调用另一家云来补齐能力。

**保留多云边界。** 将来按需评估 R2 / S3、Workers / Lambda 等组件。存储、队列、KV 和任意函数尚未通过双向契约验证。启用仅一端具备的特性时，立即提示哪些目标不可用，迁移前再次强制检查。若今后开启公开自助注册、使用 PostgreSQL 专属类型或数据超过 D1 配额，工具必须报告阻断项。不得静默丢字段、限缩用户或降低权限。

## 05　身份和数据如何带走

### 将业务归属与云账号解耦

应用用独立的 app_user_id，映射表由受信任的部署或迁移流程写入。外部身份键包含账号、应用、认证来源和已验证的主体 ID。业务数据始终引用应用 UUID。认证会话、密码、OTP、密钥、Cookie 和云平台内部用户表均不复制。会话有一个需要明确选择的例外：`nshc migrate --keep-sessions` 在切换前把未过期的会话行（只有令牌的哈希）复制到目标端，已登录的用户不必重新登录。能这样做是因为两端入口都是 nshc 自己的登录，令牌格式和哈希相同；默认仍不复制。

| 应用用户 | CF 身份 | AWS 身份 | 迁回后的归属 |
|---|---|---|---|
| u-A | cf-a | aws-x | u-A |
| u-B | cf-b | aws-y | u-B |

1. **首次绑定。** 模板默认只允许项目所有者。Worker 只给清单内的邮箱发验证码，只接受自己签发的令牌。CF 端的身份主体是经验证码确认的邮箱（`otp:<邮箱>`）。首次登录由受信任入口执行，只能消费一条“邀请中”的应用用户（规则见下方成员生命周期），身份映射必须唯一。拒绝未认证、无稳定主体或来源不符的请求。
2. **迁移关联。** 两端的入口都由 nshc 生成，都只用“发到邮箱的验证码”登录，身份主体就是经过验证的邮箱（`otp:<邮箱>`）。所以迁移时由受限的迁移身份为每个 active 成员在目标端写入同一邮箱的身份，指向同一个应用 ID，不需要逐人到两端重新认证。浏览器不能指定归属。这条规则只在两端都是 nshc 自己的验证码登录时成立：一旦某一端接入第三方身份源（它的邮箱声明不由 nshc 验证），就必须恢复逐人确认，邮箱不能再作为合并依据。0.5 之前的版本要求逐人确认（`--link`），那一步在 POC 里只是操作者的口头声明，没有任何证明，现已去掉。
3. **无法确认时。** 未映射、冲突、禁用身份或收不到验证码时，保持原端可写，禁止接管数据。个人项目只需本人完成。首版多人迁移要求全部相关用户提前完成关联，因此只适合能协调的小团队。大规模用户的渐进式绑定另行设计。
4. **回迁。** 再次验证有效成员与映射。AWS 新增成员需在 CF 完成验证码登录及关联；已撤销用户不得因复用旧规则重新获得权限。不能承载相同用户范围时停止。保持原账号可恢复直至验收结束。

### 成员生命周期

应用用户有三种状态，存在应用私有表中，随迁移整体复制。

| 状态 | 进入方式 | 能否访问数据 |
|---|---|---|
| invited | `nshc members add`，或首次 deploy 为 owner 自动创建 | 否。没有任何身份映射 |
| active | 获准用户首次登录，或迁移关联写入目标身份 | 是，只能访问自己的记录 |
| disabled | `nshc members remove` | 否。映射保留供审计，`current_app_user()` 返回空 |

- **邮箱只能开新户，不能接管老户。** 首次绑定要求：身份未映射、平台已验证邮箱、邮箱与一条 invited 用户匹配、该用户在任何云上都没有身份。任一条件不满足即拒绝并提示走关联流程。这样 AWS 上新增的成员迁回 CF 时，不会因为邮箱匹配而得到一个空的新账号或别人的数据。
- **同步方向固定为清单到云端。** deploy 时比较清单与当前写端的 app_users：新增邮箱建 invited，重新加入的邮箱恢复原状态，移除邮箱置 disabled。先显示差异；会禁用任何成员时需要单独确认。migrate 要求清单与源端已同步，否则先 deploy。
- **撤销立即生效。** remove 后无需等待会话过期：CF 的 Worker 每次请求查成员状态，已签发的令牌随即失效，也不再给该邮箱发验证码；AWS 的 RLS 每次查询经过 `current_app_user()`。

两端的入口都只给清单内的邮箱发验证码，未获准邮箱建立不了会话。业务入口和全部数据操作要求有效成员映射。两端的身份主体形式相同（`otp:<邮箱>`，按 provider 区分）。迁移时按 §05 的规则为每个 active 成员在目标端写入同一邮箱的身份。

### 跨云数据格式

| 字段 | 可迁移表示 | CF D1 | AWS PostgreSQL |
|---|---|---|---|
| id、owner_id | 规范化 UUID | TEXT | UUID |
| title | 规范化后 1–200 个 Unicode 码点，规则见下 | TEXT | text |
| done | true / false | INTEGER，仅 0 或 1 | boolean |
| created_at、updated_at | UTC，毫秒精度 | INTEGER 毫秒 | timestamptz(3) |
| request_id | 同一操作重试不变 | 每用户唯一 | 每用户唯一 |
| request_hash | 首次创建请求内容的 SHA-256，写入后不变，不对客户端返回 | TEXT，由 Worker 计算 | text，由数据库触发器计算，客户端无列权限 |

**标题规范化口径**　三端默认的 trim 和长度计算不同：JS `trim()` 会去掉全角空格和换行，PostgreSQL `btrim()` 与 SQLite `trim()` 默认只去 ASCII 空格；JS `.length` 按 UTF-16 单元计数，数据库按码点计数。因此规则写死为：

- 空白集合 = ECMAScript `String.prototype.trim` 的集合：U+0009–000D、U+0020、U+00A0、U+1680、U+2000–200A、U+2028、U+2029、U+202F、U+205F、U+3000、U+FEFF。不含 U+0085。
- 长度按 Unicode 码点计数，客户端用 `[...s].length`。
- 不做 NFC 等 Unicode 归一化，原样保存。归一化作为后续模型版本的显式选项。
- 数据库约束为“存储值等于按此集合 trim 后的值，且码点数在 [min, max]”。生成器把同一集合写成 SQLite 的 `trim(title, char(...))` 和 PostgreSQL 的 `btrim(title, E'...')`。客户端与 Worker 先规范化再提交，数据库拒绝未规范化的值。
- 契约测试用同一组向量分别跑 Go、SQLite 和 PostgreSQL，结果必须逐条一致。

新记录 ID 由可信后端生成。普通客户端不能覆盖 ID、owner_id 或时间戳。迁移通道有单独的限时写权限以保留原值，导入期间关闭自动更新时间行为并复核恢复结果。重试按 owner_id 与 request_id 去重：首次写入超时后，客户端先按本人的 request_id 读回；查到则核对内容并返回原记录，查不到才用同一 request_id 重试，不覆盖已有记录。核对的对象是首次请求的内容，不是记录的当前值：记录在首次写入后被修改过，重试仍返回这条记录的当前状态；只有同一 request_id 带着不同内容才返回 409 request_conflict。为此每条记录保存 request_hash，规范文本按模型字段顺序每字段一行，字符串为 `名:s:<码点数>:<值>`，布尔为 `名:b:true|false`，三端算法一致并随迁移原样保留。已删除的记录不留墓碑，删除后再用原 request_id 重试会新建一条。集合名 `session`、`auth`、`health` 保留，因为 `/api/session`、`/api/auth/*`、`/api/health` 是内置路由。普通更新与删除影响零行时统一返回“记录不存在或不可访问”。稳定排序按创建时间与 ID，禁止依赖数据库默认排序。标题校验在服务端重复执行，契约测试覆盖中文、emoji、全空白、跨时区和超长输入。有差异的模型不能宣布兼容。

### 两边的安全实现

- **CF**　Worker 是唯一入口，除登录路由外拒绝一切不带有效令牌的请求。登录规则：验证码 6 位，10 分钟有效，错 5 次作废，一个验证码只能登录一次；验证码属于客户端发起的那次登录（`flow`），错误次数按每次登录分别计数，别人猜错不会让本人的验证码作废；每次登录每分钟最多发 1 封，每小时同一网络对同一邮箱最多 5 封、同一邮箱合计最多 20 封、同一网络合计最多 100 封（成功登录后邮箱的计数清零），超出返回 429，对成员和陌生人一致；验证码和令牌只存 SHA-256；`/api/auth/start` 对获准与未获准邮箱返回相同结果，不能用来探测成员，未获准邮箱不产生发信。验证码请求按来源 IP 的限流在入口内实现，其他请求的限流交给 Cloudflare 的速率限制规则。这部分安全责任由生成的代码承担，不再由 Access 承担。所有查询、更新和删除强制限定 owner_id，新增由后端注入。使用参数化查询，不接受客户端提供的归属。D1 仅绑定给受控 Worker，隔离迁移凭据。
- **AWS**　入口函数执行与 Worker 相同的登录规则，登录状态表（验证码、会话）只有入口自己的数据库连接能访问，请求角色 anon 和 authenticated 没有任何授权。入口为每个请求设置角色 authenticated 和身份声明后执行，不加归属过滤。应用私有映射把 auth.uid() 返回的认证主体映射到 app_user_id。用最小授权的数据库函数或受限映射查询得到当前用户，未映射返回空，拒绝写入。owner_id 默认取该 UUID。SELECT 和 DELETE 检查旧归属，INSERT 检查新归属，UPDATE 两者都检查。匿名无表权限。禁止用户修改映射或通过整表授权覆盖列限制。
- **会话与凭据**　浏览器只接收必要公开配置。限制脚本来源，退出清空缓存并丢弃旧身份的迟到响应。生产和测试分账号或分隔离项目。签发短期部署权限。运行日志不记录令牌、邮箱正文、Todo 内容或云密钥。
- **迁移特权**　能绕过 RLS 或直写 D1 的权限只授予迁移角色 `nshc-migrator`，不授予部署角色。部署角色继续显式拒绝 `amplifygen3:Connect`。迁移角色在 Prepare 时按批次签发，有效期不超过维护窗口，只能操作本次源端与目标端；Retain 阶段撤销，并在状态报告中列出签发与撤销时间。CF 侧用只限目标 D1 的短期 API Token，迁移结束删除。
- **安全回归**　匿名、A、B 分别绕过前端直接调用 API。验证自身读写、越权读写、伪造归属、未绑定用户访问、过期会话和旧地址写入；零行更新需要由 A 回读确认。禁止用管理员查询替代权限验收。单人首次部署做本人正例、匿名拒绝与静态策略检查，真实双用户测试由隔离验收环境运行，报告必须区分已测和未测。

## 06　双向迁移协议

一期只实现短暂停写、全量复制、单写端。默认适合个人项目。迁移前按数据量估算传输时间、目标容量和维护窗口。超过用户允许的停写上限则在冻结前停止。迁移耗时不纳入首次 CF 部署的 180 秒。

```mermaid
flowchart TD
  A["只读检查与目标确认"] --> B["准备独立目标并关联身份"]
  B --> C["源端停写并等待在途写入结束"]
  C --> D["快照、转换与导入"]
  D --> E{"内容和权限通过？"}
  E -->|否| F["隔离目标并恢复源端"]
  E -->|是| G["切换入口与写入权"]
  G --> H["实际读回与旧端拒写检查"]
```

| 阶段 | 要完成的动作 | 失败处理 |
|---|---|---|
| Plan | 校验应用 ID、目标账号、版本、成员、容量、功能、费用和回程限制。获取应用迁移锁 | 不产生业务写入或创建半套资源 |
| Prepare | 创建私有空目标，生成目标原生 IaC，目标普通写入关闭。关联身份，预验收相同策略 | 原端保持服务，新端隔离并报告已创建资源 |
| Freeze | 用源端持久状态禁止新写入，覆盖 API、旧会话和后台任务。等待事务排空，验证已不能写 | 闸门或排空无法确认时禁止复制 |
| Copy | 从唯一权威源按稳定 ID 分页读取。流式规范化记录，按批导入空目标，写入批次检查点 | 同批次可重入，未确认状态先查远端，禁止盲目重复写 |
| Verify | 逐条或分批摘要对照所有字段、分用户记录集、映射和约束。目标进入 probe 写状态：只有两个迁移专用探针用户可写，在真实目标上跑写入正反例，随后删除探针行和探针用户并复核 | 任一不符隔离目标。探针之外的 owner 没有任何写入记录，才判定“目标未接受业务写入”并恢复源端 |
| Switch | 一次明确确认。保持旧端拒写，更新入口指向，只开放目标端写入。旧入口改为迁出页。新旧地址分别验收 | 如果目标可能已接收新写入，停止自动回切，先核对两端状态 |
| Retain | 只读保留旧环境，撤销迁移授权，报告残留费用、保留期和清理项 | 到期先检查当前写端、备份与保留策略，显式确认后再删除 |

**切换的关键约束**　跨云没有原子事务。先关旧写，再开新写，允许短时两边都不可写。CF 写闸门可用 D1 事务内的约束或触发器，AWS 使用数据库写策略或触发器，避免仅靠前端维护页。源端锁和迁移批次状态持久化，记录当前写端、目标、阶段、分块校验与代次；本地 .nshc 只缓存非敏感恢复信息。CLI 崩溃后先查两边实际写状态，不因租约过期自动解冻：目标端已开放写入时 `--abort` 只修正本地记录，绝不重开源端；目标端从未开放才隔离目标并恢复源端。PostgreSQL 的冻结必须等在途写事务结束：写入触发器对写状态行加共享锁并持有到提交，冻结的更新因此排在所有在途写入之后，超过 15 秒则放弃冻结。冻结后用冻结快照重新核对成员身份，计划之后新激活的成员没有目标身份时终止迁移。切换遇到不确定状态时宁可暂停写入。

**探针身份**　探针用户由迁移角色在目标端创建，状态为 active，邮箱为空，不进入成员清单，也不能通过任何登录入口绑定。写状态有五档：open（普通写入）、frozen（全部拒写）、import（仅迁移角色）、probe（仅迁移角色与探针用户）、moved（已迁出，全部拒写并返回新地址）。Verify 结束时探针行数必须为零，探针用户必须已删除，否则不允许 Switch。

**固定入口**　已安装的原生应用把入口地址编译进了包，`nsh.json` 的网络白名单也只放行这个域名。因此入口必须是开发者自己的域名，迁移时只改域名指向，应用无需更新。入口在 `nshc init --endpoint` 时确定并写进 `generated/cloud.ts`。只用平台默认域名的项目，迁移后原生应用必须发新版本（nsh 的应用内更新可以承担），更新前只能看到“已迁移”提示；这种项目在 migrate 预检中给出警告。DNS 切换的生效时间计入停写窗口。

**旧入口的行为**　Switch 后旧端的数据保留，但不再对外提供。旧站点页面显示“已迁至 <新地址>”并在 5 秒后跳转；旧 API 除 `/api/health` 外的所有请求（包括读取和登录）都返回 409 和 `{"error":"moved","location":"<新地址>"}`，客户端把它作为 `CloudError('moved')` 抛给应用。原因：成员变更只同步到写端，旧端若继续应答，切换后被移除的成员仍能从旧地址登录并读到旧数据；DNS 切换期间落到旧端的读请求也会得到没有标记的旧数据。由更早版本的 nshc 部署的入口仍会应答读取，迁移前的预检会要求先重新部署它。保留期结束、旧资源删除后，CF 入口若仍是当前写端（迁回场景），则无需迁出页。

**恢复和回迁是两件事。** 在新端未接收业务写入前，可以取消迁移并恢复源端。新端已经写入后，应从新端重新执行完整反向迁移。旧库快照不再具有最新数据。前端版本回滚不会自动撤销已执行的数据库迁移。发生版本污染时用已审核的兼容迁移或新目标库恢复。

**规模边界。** 当前 D1 单库限制为 Free 500 MB、Workers Paid 10 GB。回迁检查包含数据、索引、预留空间、可用数据库数、请求限制和新旧库并存成本。按实时账号限制执行。使用规范化分页转换，不能直接把 SQLite 导出 SQL 导入 PostgreSQL。若 AWS 上数据已超出目标能力，显示差额并保持 AWS 在线。自动分片、持续双写和无停机迁移均不在首版。

## 07　实现边界与交付顺序

**CLI 主路径只有 init、deploy、migrate。** 以下是故障诊断与高级检查的拟议入口，正常演示不必执行。

| 命令 | 行为 |
|---|---|
| `nshc dev` | 本地 NSH 开发，标注模拟或真实后端，禁止上传开发数据 |
| `nshc check --targets cf,aws` | 查询兼容性和不可迁移特性，CI 对共享模板双向检查 |
| `nshc migrate --to aws --dry-run` | 返回预计资源、容量、停写、身份待办和影响，不改云端 |
| `nshc status` | 查询实际写端、版本、部署 ID、迁移阶段和残留资源 |
| `nshc migrate --resume <id>` | 复核两端状态和批次记录后继续，不创建重复目标 |
| `nshc members add\|remove\|list` | 维护 `cloud.members.json`，下次 deploy 或 migrate 时同步到当前写端 |

**生产路径**　0.3 起一期只交付个人 preview 级环境。0.2 §5–6 的生产约束继续有效、尚未并入本文：生产与预览分账号，生产部署只能在受保护 CI 中用 OIDC 短期身份执行，必须引用已通过的预览验收证据，生产拒绝临时生成新迁移。M1 完成后把 `deploy --env production` 合并回本文。

Go 内部分为模型解析、能力检查、代码生成、CF / AWS 适配器、迁移协调和验证六部分。适配器只承担自己平台的资源计划、部署、检查、冻结、读取、导入和激活。适配器及凭据在本地或受保护 CI 执行，业务运行期间不依赖 nshc。应用级 IaC 与快照可分离，禁止把业务数据、身份映射或私钥提交到 Git。

| 里程碑 | 交付与退出条件 |
|---|---|
| M0　CF 首发 | 一个真实私有 Todo 完成 OTP、增删改查、刷新、未登录拒绝。按账号条件至少 50 次新项目实测，全部尝试中 180 秒内成功率目标 ≥ 95%，公布 P50、P95、失败率、OTP 等待和首次开户总时长 |
| M1　同源码双端 | 同一版本用两套原生服务部署，真实测试身份完成关联，双端 CRUD 和隔离契约一致。确认访问控制、成本和邮件限制 |
| M2　往返迁移 | 在真实 CF → AWS → CF 完成 T1–T4 表格及源码摘要检查。覆盖非空旧库、重复操作、删除不复活与新成员阻断 |
| M3　故障验收 | 漏行、归属串换、超配额、失效身份、并发迁移、断网、进程退出、切换确认丢失。用 nsh-chaos 在宿主传输边界注入延时与重试，验证永远只有一个写端 |

### 本地 POC（0.4 新增）

仓库根目录的 Go 程序 `nshc` 实现了 init、check、gen、deploy、members、migrate、status、api、serve。两个目标默认都是本地替身，不连接任何云账号（设置 `NSHC_CF_REMOTE=1` 或 `NSHC_PG_URL` 后才使用真实数据库，见 [real-cloud.md](real-cloud.md)）：

| 目标 | 本地替身 | 与真实平台的差距 |
|---|---|---|
| CF | SQLite 文件代替 D1；Go 代码按生成 Worker 的同一组 SQL 执行；生成的 `worker.ts` 另在 Node 中用 `node:sqlite` 实跑 | 未部署到 Workers；发信用测试替身；Go 侧的 `nshc api`/`serve` 仍用 `--as` 模拟身份，不经过验证码登录 |
| AWS | Docker 中的 postgres:16，执行生成的迁移；角色 anon/authenticated 与 `auth.uid()`、`auth.jwt()` 由仿真层提供；入口函数（`internal/entry`）作为本地 HTTP 服务运行，只设置角色与声明，不加 owner 过滤 | 默认测试中入口不按函数部署；SES 发信代码已写但从未实发。真实部署见下方“真实 AWS”一项 |

POC 中仍为模拟的环节：迁移凭据签发与撤销。本机替身上 OTP 投递和入口域名也是模拟的，真实云上的部分见 `verification.md`。

### 验证状态

每一项验证做了什么、量到什么、哪些没做到，单独记录在 [verification.md](verification.md)。HTTP 协议见 [protocol.md](protocol.md)，真实云上的部署步骤见 [real-cloud.md](real-cloud.md)，托管平台的预先设计见 [paas.md](paas.md)。

## 08　设计依据

- NSH [Web 打包及宿主](https://nsh.dev/docs/web/) · [沙箱与能力](https://nsh.dev/docs/sandbox-and-capabilities/) · [NSGo TSX](https://nsgo.dev/tsx/docs/getting-started/) · [Zeabur OSS 架构](https://oss.zeabur.com/docs/zeabur/reference/architecture)
- Cloudflare [Email Service](https://developers.cloudflare.com/email-service/) · [Workers Static Assets](https://developers.cloudflare.com/workers/static-assets/) · [D1 限制](https://developers.cloudflare.com/d1/platform/limits/) · [D1 导入导出](https://developers.cloudflare.com/d1/best-practices/import-export-data/)
- AWS Amplify [邮箱 OTP 插件](https://docs.aws.amazon.com/amplify/latest/userguide/backend-auth-config.html) · [RLS 与权限验收](https://docs.aws.amazon.com/amplify/latest/userguide/backend-rls.html) · [可信数据库连接](https://docs.aws.amazon.com/amplify/latest/userguide/backend-database-connect.html) · [迁移与回滚](https://docs.aws.amazon.com/amplify/latest/userguide/backend-data.html) · [首次部署顺序](https://docs.aws.amazon.com/amplify/latest/userguide/deploy-your-app-deployments.html)

