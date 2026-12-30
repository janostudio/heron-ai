# Cron（定时任务）

`.agents/crons/<id>.yml` 描述一个到点触发的一轮：按 6 段 cron 表达式计算下一次时间，
到点后把 `prompt` 作为一条输入发出去，产出落在这条 cron 自己的会话里。
`ScheduleWakeup` 是当前会话的一次性自唤醒，cron 是工作区级的周期任务，进程重启后仍然生效。

## 文件

```yaml
# .agents/crons/daily-review.yml
expr: "0 0 8 * * *"     # 秒 分 时 日 月 周（6 段，必填）
tz: "Asia/Shanghai"      # IANA 时区；省略 = 宿主本地时区
prompt: "检查昨天新开的 issue，按优先级排序汇总"   # 必填
team: review             # 可选；省略 = Flow 的入口 Team
enabled: true            # 省略 = 启用
```

- 文件名就是 id：`daily-review.yml` → `daily-review`。文件里写 `id:` 时必须与文件名一致，
  否则加载报 `id ... does not match the file name`；两份同名报 `duplicate cron definition`。
- `.agents/crons/` 不存在等于"没有定时任务"，不需要额外开关。加载时只认 `.yml`。

## 字段

| 字段 | 类型 | 说明 |
|------|------|------|
| `id` | string | 可省略，省略取文件名；写了就必须与文件名一致 |
| `expr` | string | **6 段**：秒 分 时 日 月 周，最小粒度 1 秒。不接受 5 段表达式与 `@daily` / `@every`；解析错误会点名出错的是哪一段 |
| `tz` | string | IANA 时区名；省略用宿主本地时区，未知时区加载期报错 |
| `prompt` | string | 必填。写成可独立执行的任务描述（对象、范围、产出、失败怎么回报），不要带"帮我定时""每天"这类外壳 |
| `team` | string | 目标 Team；省略用 Flow 入口。必须是这条 Flow 的绑定，`isolated` 生命周期的 Team 不接受 |
| `enabled` | bool | 只有显式 `false` 才停用，省略等于启用 |

## 触发语义

- **一次到期只跑一次**。到期先独占 claim（`.agents/data/cron/claims/`）再触发，进程在轮次中途
  死掉留下的 claim 使重启不会重发同一次。
- **同一工作区多进程时只有一个调度者**：拿到 `.agents/data/cron/leader.lock` 的进程跑调度循环，
  它退出或失联后别的进程等租约过期接手；没拿到锁的进程照常服务请求，只是不调度。
- **专属会话**：第一条触发的会话 `source` 是 `cron`，后续触发复用它。上一次还没跑完时，
  这一次记为 `skipped`（`session.cron.skipped`，`last_error` 写 `previous turn still running`），
  不排队、不累积。会话已经是 `failed` / `cancelled` / `closed` 时新开一个，并记
  `session.cron.session_replaced`。
- **停机期间错过的不补跑**：启动时对错过的每一次记账（`session.cron.missed`，原因
  `engine_down` 或 `crashed_during_fire`），随后直接排下一次。
- 触发的一轮 `origin` 是 `schedule`，`trigger` 带 `source: cron` 与对应 occurrence 的 `event_id`；
  目标 Team 缺省 Flow 入口。
- 每条 cron 记一条 `session.cron.claimed` / `session.cron.completed` 事件，可在会话事件流里核对。

## 状态与运行数据

`.agents/data/cron/state.json` 保存每条 cron 的 `session_id`、`next_fire_at`、
`last_scheduled_for`、`last_fired_at`、`last_status`、`last_error`。
`leader.lock` 与 `claims/` 是调度用的锁和去重标记，不要手改。

## 创建、修改与启停

- **`Define(action="create_cron", ...)`**：校验后落盘并热加载，下一轮就会按新定义调度；
  `mode="upsert"` 合并更新已有任务。没有删除 action —— 删除定时任务就是删掉
  `.agents/crons/<id>.yml`。
- **文件工具不能直接写这个目录**：`Write` 写 `.agents/crons/` 会被拒，提示改走 `Define`
  以免绕过校验。
- **TUI**：`/cron` 列出，`/cron on|off <id>` 启停。
- **HTTP（`--serve`）**：`GET /api/crons` 列表（定义 + 上次运行状态）、`POST /api/crons` 新建（校验后写文件）、
  `POST /api/crons/preview` 只校验表达式与时区并给出接下来几次触发时间（默认 3 次、最多 5 次，不落盘）、
  `PATCH /api/crons/{id}` 合并更新字段。Web UI 设置页的「定时」tab 用的就是这几个接口。

## 与 `ScheduleWakeup` 的分工

`ScheduleWakeup` / `CancelWakeup` 让一个会话在未来某一刻继续自己，只在 `--serve` 下存在，
不写文件；cron 是工作区里可见的配置文件、可以有多条、跨重启存在，适合"每天/每周/每隔 N 分钟"
这类长期任务。两者都按 `schedule` 来源触发。
