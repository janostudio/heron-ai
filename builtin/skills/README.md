# 内置 Skill

随引擎二进制分发的 Skill。**不需要安装、不需要软链、也没有同步**：正文和脚本都编译在二进制里，运行的是哪个版本，读到的就是哪个版本的文字。

## 怎么用

Agent 的 `AGENT.md` frontmatter 里写名字即可：

```yaml
skills:
  - heron-ai-config
```

system prompt 里只会多一行索引——名字、`description`、以及正文的虚拟路径：

```text
- heron-ai-config — 写、改 heron 的 .agents 配置并排查运行结果不符合预期。…
  read: heron://skills/heron-ai-config/SKILL.md
```

`heron://` 开头的路径由文件工具直接解析到二进制，**不经过磁盘**。所以：

- 工作区里没有副本可被改坏，也不存在"装的是上个版本"这件事；
- 正文改了跟着二进制发布生效，不涉及重启或补齐；
- `Glob` / `Grep` 不遍历这棵树（它不是工作区内容），按索引给出的确切路径 `Read` 即可。

要自己看有哪些、各自带了什么：

```bash
heron skill                    # 列出内置 skill
heron skill heron-meta         # 列出这个 skill 带的全部文件
```

## 跑 Skill 带的脚本

脚本也在二进制里，用 `heron skill` 执行。它会把整个 skill 解包到临时目录、在那里跑、退出即删；**cwd 保持调用者的目录**，所以脚本里写 `.agents/flows/default.yml` 指的是你的项目：

```bash
heron skill heron-ai-config scripts/build.sh
heron skill heron-ai-config scripts/serve.sh start --port 8080
heron skill heron-meta scripts/inspect.sh config
```

不要用 `bash scripts/xxx.sh`——工作区里没有这个文件。

## 项目自己的 Skill

`.agents/skills/<name>/` 依然是要的，但只放**这个项目自己的** skill。与内置同名时工作区那份赢，这是"我想改一个内置 skill 的行为"的唯一正确做法：复制一份改名或用同名覆盖，别指望编辑内置文件。

## 目录

```
builtin/skills/
├── heron-ai-config/          # 配置编写 + 运维 + 运行排查
│   ├── SKILL.md              # 入口：默认优先 → 三档字段 → 症状索引 → 自检
│   ├── references/
│   │   ├── minimal.md        # 三份最小可跑模板（单 agent / 两跳 / command 链）
│   │   ├── fields.md         # 配置字段字典：类型、默认值、必写/别写/禁写
│   │   ├── migrate.md        # 旧配置审计与迁移：unknown field 候选、三类对不上的处置、验证
│   │   ├── tuning.md         # 旋钮手册：哪个症状才该改哪个键、代价与验证
│   │   ├── diagnose.md       # 判定：正常长什么样、异常看哪、配置 vs 运行 vs 环境
│   │   ├── observe.md        # 运行时：数据落点、三层事件、payload、token、ID 串联
│   │   ├── operations.md     # 安装/启动/CLI/HTTP 入口/校验
│   │   └── define.md         # Define 工具：让 Agent 自建 Agent/Team/cron/skill/rule 并改 settings 热段
│   └── scripts/
│       ├── build.sh          # 从源码构建二进制
│       └── serve.sh          # 后台启停服务（PID 管理）
├── heron-meta/               # 内置 meta Team 的工作流：搭 / 看 / 调 / 审 / 整理知识 / 建定时任务（评测见 heron-eval）
│   ├── SKILL.md              # 入口：先选模式，再决定读哪份
│   ├── references/
│   │   ├── compose.md        # 从需求到最小可跑配置（结构决策 + 交付清单）
│   │   ├── analyze.md        # 一轮为什么这样走（取数顺序 + 五层定位 + 结论形状）
│   │   ├── report.md         # 判定是引擎缺陷时的上报流程
│   │   ├── knowledge.md      # Knowledge 工具各 action、页面写法、历史会话检索
│   │   ├── cron.md           # 自然语言 → create_cron 参数
│   │   ├── tune.md           # 多轮优化（四个指标 + 假设排序 + 单键实验 + 持续巡检）
│   │   ├── audit.md          # 审现有定义：分工重叠/缺口、描述一致、重复、会话化叙述
│   │   └── align.md          # 配置字段对齐/迁移：--check-config 候选 → 定性 → 修改 → 验证
│   └── scripts/
│       ├── inspect.sh        # 只读 HTTP 取证：/api/config、/api/sessions/<id>/record
│       ├── report.sh         # 组织 issue 正文并打印预填链接
│       ├── audit.sh          # 只读扫描 .agents 定义：会话化候选 + 跨文件重复句 + 文件清单
│       └── keys_audit.py     # 只读扫 --check-config 不报的定义键：rule frontmatter/scope、引用、孤儿目录、models.json 键
├── heron-eval/               # 给用户自己的配置出评测题并跑一次：层级 / 断言 / 结果
│   ├── SKILL.md              # 入口：九条规则、四类通过标准、三档层级
│   └── references/
│       ├── cases.md          # 题目文件格式、target、fixture、运行副本
│       ├── checks.md         # 每条断言的写法与坑
│       ├── domains.md        # 按领域定通过标准：coding / 办公 / 图片 / 检索 / 编排
│       └── run.md            # 命令顺序、结果解读、失败分诊、成本
├── heron-prompt/             # 三类产物的正文怎么写：AGENT.md / rule / SKILL.md
│   ├── SKILL.md              # 入口：先选情形，再决定读哪份
│   └── references/
│       ├── layers.md         # 一段话该放哪一层：五个位置的加载时机与上下浮判据
│       ├── agent.md          # AGENT.md 的 body：职责句、完成判据、边界
│       ├── rule.md           # rule 的正文：常驻还是 paths 触发、条件规则能承诺什么
│       ├── skill.md          # SKILL.md 与 references：description、分流表、切分方式
│       └── best-practices.md # 引擎级提示词与工具描述：写什么、何时条件装配
├── find-skills/              # 上游 vercel-labs/skills：在开放生态里找并安装 Skill
│   └── SKILL.md
└── skill-creator/            # 上游 anthropics/skills：写、改、评测、优化 Skill
    ├── SKILL.md
    ├── agents/               # 评测用的三个评审角色提示
    ├── assets/ eval-viewer/  # 评测结果页
    ├── references/           # eval 数据格式
    └── scripts/              # 校验 / 打包 / 评测聚合（py）
```

自研 skill 的分工：`heron-ai-config` 是**知识与模板**（字段、默认值、症状对照），
`heron-meta` 是**编排工作流与输出契约**（怎么搭、怎么定位、怎么持续优化），
`heron-prompt` 是**这几类产物的正文怎么写**（分层、职责句、完成判据、references 切分，
以及引擎级提示词与工具描述），`heron-eval` 是**评测工作流**（怎么给用户配置出题、选确定性断言、跑一次并读结果）。
不要在两处重复同一份内容——新增知识进 `heron-ai-config`，新增流程进 `heron-meta`，
新增写法判据进 `heron-prompt`。

后两个是**上游 Skill 的原样副本**，不是自研内容：`find-skills` 来自
`vercel-labs/skills`（`d6a9216`），`skill-creator` 来自 `anthropics/skills`（`c82f95b`），
MIT，LICENSE 随目录保留。
它们回答的是另外两个问题——已有能力能不能直接装（`find-skills`）、新能力怎么写并验证
（`skill-creator`），所以不参与上面「不要重复」的约束。改这两份之前先确认是有意偏离上游：
改动会在下一次同步时冲突，`SKILL.md` 顶部已写清 heron 环境下的两处差异（装到项目
`.agents/skills/` 而不是 `-g`；评测执行器是 `heron --prompt` 而不是 `claude -p`）。

`SKILL.md` 保持精简，只放高频路径；细节一律下沉到 `references/`，由模型按需读取
（渐进式披露）。新增参考文件时，记得同时更新 `SKILL.md` 的参考表和本图，否则
文件写了也没人知道该读它。

## 约定

- 目录结构：`SKILL.md` + `references/` + `scripts/`，字段见 `docs/configuration/skill.md`。
- `scripts` 在 frontmatter 里声明，路径相对 Skill 目录。加载时按二进制里的实际文件校验
  （`validateBuiltinSkillScripts`），写错在 `--check-config` 就报，不会等到跑的时候。
- 脚本不假设自己在哪里：cwd 是调用者的目录，脚本自身的位置是临时解包目录，别用它推仓库根。
- 正文里提到别的文件用 skill 内的相对路径（`references/fields.md`）；跨到别的 skill 用名字指过去，
  不要写 `../`——虚拟路径不允许逃逸，工作区里的 `../` 也指不到内置那棵树。
- 这棵树是 `go:embed` 进二进制的（`builtin/embed.go`），改了要重新编译才生效。
