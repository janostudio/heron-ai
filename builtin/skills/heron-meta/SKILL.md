---
name: heron-meta
description: "观测本 Flow 的定义与最近一轮执行事实，定位'为什么没按预期走'并给出可验证的最小改动。当需要回答关于自身 Flow/Team/Agent 配置、路由结果、记录断链或执行失败的问题时使用"
tools:
  - Read
  - Grep
  - Glob
  - Bash
scripts:
  - scripts/inspect.sh
---

# 观测与定位

这个 Skill 只解决一件事：**先拿到事实，再说话**。定义和运行记录都在工作区里，但位置分散、字段名不好猜——凭印象写字段名，结论一定是编的。

## 三份参考，按顺序读

| 你要做的事 | 读哪份 |
|---|---|
| 取数：配置快照、会话事件、日志在哪、字段叫什么 | `references/observe.md` |
| 判定：现象 → 哪一层 → 唯一该改的键 | `references/locate.md` |
| 动手：改一个键、验证、回滚 | `references/iterate.md` |

## 三条硬规则

1. **证据先于结论**：任何"因为…所以…"都要指到具体字段或文件位置。指不到就写"读不到，需要 X"。
2. **一次一个键**：同一轮里改两处，就无法知道哪一处起了作用，也无法回滚其中一处。
3. **默认不写盘**：用户没有明确要求修改时，只输出诊断与建议。

## 取数脚本

`scripts/inspect.sh` 封装了两个只读接口（`/api/config`、`/api/sessions/<id>/record`）。服务在跑时用它比自己拼请求快：

```bash
HERON_BASE_URL=http://127.0.0.1:8080 bash scripts/inspect.sh config    # 定义快照（含 flow 图）
HERON_BASE_URL=http://127.0.0.1:8080 bash scripts/inspect.sh record <flow_session_id>
```

没有起 `--serve` 时这两个接口不存在，只能读工作区文件（`.agents/flows`、`.agents/teams`、`.agents/agents`、`.agents/data/...`），后者在工具路径白名单之外的文件读不到——**读不到就说读不到**。
