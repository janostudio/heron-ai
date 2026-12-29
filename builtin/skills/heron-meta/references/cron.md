# 建定时任务（cron）

解决一类判断：用户用自然语言要「每天 / 每周 / 每隔几分钟长期帮我做某事」时，怎么翻成 `Define(action="create_cron")` 的参数。字段与校验细节见 `heron-ai-config` 的 `references/define.md`《action=create_cron》。

`ScheduleWakeup` 只是当前会话的一次性自唤醒，长期周期任务不用它代替。

## 步骤

1. **把时间说法翻成 6 段 `expr`**（`秒 分 时 日 月 周`，最小 1 秒；不接受 5 段与 `@daily` / `@every`）。用户没说清具体时刻、周期或星期几时，先问一句再建。
2. **把要做什么写成 `prompt`**：去掉「帮我定时」「每天」这类说话外壳，留下可独立执行的任务描述（对象、范围、产出写到哪、失败怎么回报）。`prompt` 必填。
3. **`tz` 用户没提就省略**（用宿主本地时区）；用户明确说了时区再写 `Asia/Shanghai` 这类 IANA 名。
4. **`team` 一般不填**（默认 flow 入口）；用户明确要求交给某个 Team 时才写，且只能选 shared 绑定（`isolated` 会被拒；内置 `meta` 可以选）。
5. 调 `Define(action="create_cron", spec={...})`，答复里写清：任务 id、`expr` 表示的下一次触发、以及可以在配置页「定时」tab 查看 / 编辑 / 启停。

## 修改与停用

- 修改或停用已有任务：`Define(action="create_cron", mode="upsert", spec={id: "<id>", ...只写要改的字段})`；停用把 `enabled` 设为 `false`。
- `Define` 没有删除 action，删除需人工删 `.agents/crons/<id>.yml`。
