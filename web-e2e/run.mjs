#!/usr/bin/env node
/* Browser regression suite for the session viewer.
 *
 * The page is one embedded JS file with no build step, so `go test` cannot see
 * any of it: rendering, the token gate, the composer and the live stream are
 * only observable in a browser. This script serves the real webassets directory,
 * answers /api/* from fixtures, and asserts what the DOM ends up as.
 *
 * No heron binary and no .agents directory are needed — the fixture events are
 * synthetic, so nothing from a real session leaves the machine that wrote them.
 *
 *   npm install            # once, in this directory
 *   node run.mjs           # prints a report; failures write a screenshot
 *   node run.mjs --list    # print case names without launching a browser
 *   node run.mjs --only sidebar
 *                          # run cases whose name contains the substring
 *
 * Set CHROMIUM_PATH to reuse a browser playwright did not download itself.
 */
import { chromium } from "playwright";
import { createServer } from "node:http";
import { readFile, mkdir, writeFile } from "node:fs/promises";
import path from "node:path";
import { fileURLToPath } from "node:url";

const here = path.dirname(fileURLToPath(import.meta.url));
const assets = path.join(here, "..", "internal", "view", "webassets");
const fixtures = path.join(here, "fixtures");
const resultsDir = path.join(here, "results");

// --only takes a substring of the case name (repeatable, any match runs) and
// --list prints the names without starting a browser. ONLY=<substring> stays
// supported for callers that already pass it through the environment.
const argv = process.argv.slice(2);
const listOnly = argv.includes("--list");
const onlyFilters = [];
for (let i = 0; i < argv.length; i += 1) {
  if (argv[i] === "--only" && argv[i + 1] !== undefined) {
    onlyFilters.push(argv[i + 1]);
    i += 1;
  } else if (argv[i].startsWith("--only=")) {
    onlyFilters.push(argv[i].slice("--only=".length));
  }
}
if (process.env.ONLY) { onlyFilters.push(process.env.ONLY); }

const TOKEN = "e2e-token";

const files = {
  sessions: JSON.parse(await readFile(path.join(fixtures, "sessions.json"), "utf8")),
  single: JSON.parse(await readFile(path.join(fixtures, "record-single.json"), "utf8")),
  links: JSON.parse(await readFile(path.join(fixtures, "record-links.json"), "utf8")),
  staleStatus: JSON.parse(await readFile(path.join(fixtures, "record-stale-status.json"), "utf8")),
  liveTurn: JSON.parse(await readFile(path.join(fixtures, "record-live-turn.json"), "utf8")),
  images: JSON.parse(await readFile(path.join(fixtures, "record-images.json"), "utf8")),
  mermaid: JSON.parse(await readFile(path.join(fixtures, "record-mermaid.json"), "utf8")),
  titled: JSON.parse(await readFile(path.join(fixtures, "record-titled.json"), "utf8")),
  foldedUsage: JSON.parse(await readFile(path.join(fixtures, "record-folded-usage.json"), "utf8")),
  titleFromServer: JSON.parse(await readFile(path.join(fixtures, "record-title-from-server.json"), "utf8")),
  ask: JSON.parse(await readFile(path.join(fixtures, "record-ask.json"), "utf8")),
  // A session with two isolated tasks under one user question: the task rail
  // lists them, and a task view is the server-filtered projection of one.
  taskRecord: JSON.parse(await readFile(path.join(fixtures, "record-tasks.json"), "utf8")),
  tasks: JSON.parse(await readFile(path.join(fixtures, "tasks.json"), "utf8")),
  // A session whose task is open: the stream drives the rail and the task view
  // without a reload.
  taskLive: JSON.parse(await readFile(path.join(fixtures, "record-task-live.json"), "utf8")),
  streamTaskLive: await readFile(path.join(fixtures, "stream-task-live.txt"), "utf8"),
  streamTaskFocus: await readFile(path.join(fixtures, "stream-task-focus.txt"), "utf8"),
  streamTaskRun: await readFile(path.join(fixtures, "stream-task-run.txt"), "utf8"),

  // Two tool rounds with thinking and no text, then the answer: the shape that
  // used to render as tools-only.
  reasoning: JSON.parse(await readFile(path.join(fixtures, "record-reasoning.json"), "utf8")),
  approval: JSON.parse(await readFile(path.join(fixtures, "record-approval.json"), "utf8")),
  approvalPending: JSON.parse(await readFile(path.join(fixtures, "record-approval-pending.json"), "utf8")),
  interleave: JSON.parse(await readFile(path.join(fixtures, "record-interleave.json"), "utf8")),
  openTurn: JSON.parse(await readFile(path.join(fixtures, "record-open-turn.json"), "utf8")),
  multi: JSON.parse(await readFile(path.join(fixtures, "record-multi.json"), "utf8")),
  // One question answered by an entry Team that dispatches two instances and is
  // woken again when they report back: the shape the transcript groups by.
  teamSessions: JSON.parse(await readFile(path.join(fixtures, "record-team-sessions.json"), "utf8")),
  // The same question after the server folded its process away: the page gets
  // the question, the answer and one summary line per Team session.
  teamSessionsFolded: JSON.parse(await readFile(path.join(fixtures, "record-team-sessions-folded.json"), "utf8")),
  // Two programs, each with its own inner calls: one tagged with `script_id`,
  // one written before the outer call carried it.
  repl: JSON.parse(await readFile(path.join(fixtures, "record-repl.json"), "utf8")),
  // One turn whose tools exercise every output kind — JSON, diff, highlighted
  // source, a long log — and a reply with highlighted fences, a table and a
  // long block.
  formats: JSON.parse(await readFile(path.join(fixtures, "record-formats.json"), "utf8")),
  // Two user turns, the second one recallable: the control belongs to it and
  // disappears with it.
  recall: JSON.parse(await readFile(path.join(fixtures, "record-recall.json"), "utf8")),
  // A turn that was stopped: the terminal event says stop_reason=cancelled, so
  // the turn has to read as stopped rather than as one that never ended.
  cancelled: JSON.parse(await readFile(path.join(fixtures, "record-cancelled.json"), "utf8")),
  // Three answered questions in one transcript, the last one failed: what the
  // answers bar indexes and what a failed answer looks like.
  answers: JSON.parse(await readFile(path.join(fixtures, "record-answers.json"), "utf8")),
  // One call whose thought is long enough to overflow its body cap.
  callHeight: JSON.parse(await readFile(path.join(fixtures, "record-call-height.json"), "utf8")),
  // Twenty answered questions in one transcript: the answers list is longer
  // than the panel and has to scroll and filter.
  manyAnswers: JSON.parse(await readFile(path.join(fixtures, "record-many-answers.json"), "utf8")),
  // A turn still running with two Teams working at once: what the page has to
  // show while the work is happening, not after it.
  process: JSON.parse(await readFile(path.join(fixtures, "record-process.json"), "utf8")),
  topology: JSON.parse(await readFile(path.join(fixtures, "topology.json"), "utf8")),
  topologyMulti: JSON.parse(await readFile(path.join(fixtures, "topology-multi.json"), "utf8")),
  // Topology answers that carry instances, for the @ menu's candidate list.
  topologyAtInstances: JSON.parse(await readFile(path.join(fixtures, "topology-at-instances.json"), "utf8")),
  topologyAtContinuable: JSON.parse(await readFile(path.join(fixtures, "topology-at-continuable.json"), "utf8")),
  stream: await readFile(path.join(fixtures, "stream.txt"), "utf8"),
  streamOpenTurn: await readFile(path.join(fixtures, "stream-open-turn.txt"), "utf8"),
  // A folded question whose call summary already says one call is running: the
  // process arrives on the stream, not in the record.
  liveCall: JSON.parse(await readFile(path.join(fixtures, "record-live-call.json"), "utf8")),
  streamLiveCall: await readFile(path.join(fixtures, "stream-live-call.txt"), "utf8"),
  // A turn opened while it had no call summary yet: the live stream draws the
  // row from its events, and the page returned after a refresh carries the
  // folded summary of the same turn.
  liveRefresh: JSON.parse(await readFile(path.join(fixtures, "record-live-refresh.json"), "utf8")),
  liveRefreshFolded: JSON.parse(await readFile(path.join(fixtures, "record-live-refresh-folded.json"), "utf8")),
  streamLiveRefresh: await readFile(path.join(fixtures, "stream-live-refresh.txt"), "utf8"),
  // One frame: the first turn of a conversation that had none. Used to prove the
  // "new conversation" hint leaves when the turn it was waiting for arrives.
  streamFirstTurn: await readFile(path.join(fixtures, "stream-first-turn.txt"), "utf8"),
  // One more thought for the long call body of fs_formats_demo: the repaint it
  // triggers must keep the reader's place inside that body.
  streamFormatsLong: await readFile(path.join(fixtures, "stream-formats-long.txt"), "utf8"),
  // A run board opened against a topology snapshot that says a Team is running,
  // then a stream that ends that Team: the snapshot must not keep it lit.
  runLive: JSON.parse(await readFile(path.join(fixtures, "record-run-live.json"), "utf8")),
  streamRunLive: await readFile(path.join(fixtures, "stream-run-live.txt"), "utf8"),
  // The same board for a Team whose instance id carries its ordinal: the Call
  // row has to find its Team by the Team id, not by the id's last segment.
  runIsolated: JSON.parse(await readFile(path.join(fixtures, "record-run-isolated.json"), "utf8")),
  streamRunIsolated: await readFile(path.join(fixtures, "stream-run-isolated.txt"), "utf8"),
  topologyRunIsolated: JSON.parse(await readFile(path.join(fixtures, "topology-run-isolated.json"), "utf8")),
  runNewTeam: JSON.parse(await readFile(path.join(fixtures, "record-run-new-team.json"), "utf8")),
  streamRunNewTeam: await readFile(path.join(fixtures, "stream-run-new-team.txt"), "utf8"),
  topologyRunNewTeam: JSON.parse(await readFile(path.join(fixtures, "topology-run-new-team.json"), "utf8")),
  topologyRunNewTeamAfter: JSON.parse(await readFile(path.join(fixtures, "topology-run-new-team-after.json"), "utf8")),
  // Workspace state stream: a snapshot of the list, then one row that moved.
  stateStream: await readFile(path.join(fixtures, "state-stream.txt"), "utf8"),
};

/* emptyRecord is what GET /record answers for a session opened from the UI and
 * never typed into: the created event is the whole history. */
function emptyRecord(id) {
  const at = "2026-11-10T00:00:00.000Z";
  return {
    after_seq: 0,
    events: [{
      seq: 1,
      type: "session.created",
      created_at: at,
      payload: { session: { id, status: "created", created_at: at } },
    }],
    facts: {
      turns: 0, team_turns: 0, calls: 0, tool_calls: 0, tool_failures: 0,
      compactions: 0, mailbox_messages: 0, input_tokens: 0, output_tokens: 0,
    },
    latest_seq: 1,
    nodes: [],
    session: id,
    truncated: 0,
  };
}

/* longConversation builds a synthetic conversation of turnCount user turns,
 * each a copy of the single-turn fixture with its envelope ids made unique.
 * Split per turn so a paged route can slice it the way the server does. */
function longConversation(turnCount) {
  const template = files.single.events;
  const turns = [];
  // Seq 1 belongs to the session-level event every page carries.
  let seq = 1;
  for (let turn = 1; turn <= turnCount; turn += 1) {
    const events = template.map((source) => {
      const copy = JSON.parse(JSON.stringify(source));
      seq += 1;
      copy.seq = seq;
      copy.payload = copy.payload || {};
      if (copy.payload.input !== undefined) {
        copy.payload.input = `第 ${turn} 个回合：看看当前目录`;
      }
      for (const key of ["turn", "team_turn"]) {
        const value = copy.payload[key];
        if (value && typeof value === "object") { value.id = `${value.id}_${turn}`; }
      }
      // The page groups events by these envelope ids, not by the payload.
      for (const key of ["flow_turn_id", "team_turn_id", "call_turn_id"]) {
        if (copy[key]) { copy[key] = `${copy[key]}_${turn}`; }
      }
      return copy;
    });
    turns.push({ events });
  }
  return turns;
}

/* ---------- static server: the same three routes HandleWebStatic answers ---------- */
const contentTypes = {
  ".html": "text/html; charset=utf-8",
  ".css": "text/css; charset=utf-8",
  ".js": "text/javascript; charset=utf-8",
};

/* Frames go out one at a time on a real socket. A route mock would deliver the
 * whole body at once, and the page would finish the turn before the assertion
 * could ever see it live — which is exactly the state this case exists to
 * check. */
let streamServed = false;
/* Served frames are a property of the case, not of the page: a conversation
 * subscribes on open, so a stream that always pushes would append a phantom
 * turn to every record assertion. Cases that assert live rendering turn it on. */
/* Streaming is per-page, not global: a test that enables the stream must not
 * leave later cases reading frames meant for the live conversation. */
const STREAM_FRAME_DELAY_MS = 120;
/* A case that has to scroll inside a call body before the next streamed event
   lands raises this so the frame cannot arrive while it is still setting up. */
let streamStartDelayMs = 0;

const server = createServer(async (req, res) => {
  const url = new URL(req.url, "http://127.0.0.1");
  // The binary ships no favicon; answering 204 keeps the browser's automatic
  // request from showing up as a console error and failing the error checks.
  if (url.pathname === "/favicon.ico") {
    res.writeHead(204).end();
    return;
  }
  const streamPath = url.pathname.match(/^\/api\/sessions\/([^/]+)\/stream$/);
  if (url.pathname === "/api/sessions/stream") {
    res.writeHead(200, { "Content-Type": "text/event-stream", "Cache-Control": "no-cache" });
    const frames = files.stateStream.split("\n\n").filter((frame) => frame.trim());
    for (const frame of frames) {
      res.write(frame + "\n\n");
      await new Promise((resolve) => setTimeout(resolve, STREAM_FRAME_DELAY_MS));
    }
    // A followed stream stays open until the reader goes away.
    await new Promise((resolve) => res.on("close", resolve));
    return;
  }
  if (streamPath) {
    // A history-paging case reads a record and nothing else. The stream fixture
    // carries turns the record never mentioned, which would land beside the
    // paged turns and make the count under test meaningless.
    const subscribed = decodeURIComponent(streamPath[1]);
    if (subscribed === "fs_long" || subscribed === "fs_paged_broken") {
      res.writeHead(200, { "Content-Type": "text/event-stream", "Cache-Control": "no-cache" });
      res.end();
      return;
    }
    // A connection that dies half-open: headers arrive, then nothing ever
    // comes. The page has to notice the silence and open a new stream.
    if (subscribed === "fs_hung_stream") {
      res.writeHead(200, { "Content-Type": "text/event-stream", "Cache-Control": "no-cache" });
      await new Promise((resolve) => res.on("close", resolve));
      return;
    }
    streamServed = true;
    // A session that was already running when the page opened gets its own
    // frames: this is the case where the record is a snapshot of a turn that
    // keeps growing.
    const subscribedID = subscribed;
    const streamText = subscribedID === "fs_open_turn" ? files.streamOpenTurn
      // Same frames as fs_open_turn, but the streamed model response reports no
      // cache counters: the snapshot says reported while the live event does
      // not, so the card must fold them with AND and show a dash.
      : subscribedID === "fs_open_turn_unreported"
        ? files.streamOpenTurn.replace('"cache_reported": true', '"cache_reported": false')
      : subscribedID === "fs_live_call" ? files.streamLiveCall
      : subscribedID === "fs_live_refresh" ? files.streamLiveRefresh
      : subscribedID === "fs_run_live" ? files.streamRunLive
      : subscribedID === "fs_run_isolated" ? files.streamRunIsolated
      : subscribedID === "fs_run_new_team" ? files.streamRunNewTeam
      : subscribedID === "fs_task_live" ? files.streamTaskLive
      : subscribedID === "fs_task_focus" ? files.streamTaskFocus
      : subscribedID === "fs_task_run" ? files.streamTaskRun
      : subscribedID === "fs_formats_demo" ? files.streamFormatsLong
      : files.stream;
    // Honour Last-Event-ID like the real endpoint: a subscriber that resumes
    // must not get frames it already has, otherwise the page would render the
    // same turn twice and no frontend fix could ever prove itself here.
    const last = parseInt(req.headers["last-event-id"] || "0", 10) || 0;
    res.writeHead(200, { "Content-Type": "text/event-stream", "Cache-Control": "no-cache" });
    if (streamStartDelayMs) {
      await new Promise((resolve) => setTimeout(resolve, streamStartDelayMs));
    }
    const frames = streamText.split("\n\n")
      .filter((frame) => frame.trim())
      .filter((frame) => {
        const match = frame.match(/^id:\s*(\d+)/m);
        return !match || parseInt(match[1], 10) > last;
      });
    for (const frame of frames) {
      res.write(frame + "\n\n");
      await new Promise((resolve) => setTimeout(resolve, STREAM_FRAME_DELAY_MS));
    }
    res.end();
    return;
  }
  let file = null;
  if (url.pathname === "/" || url.pathname === "/config" || url.pathname.startsWith("/s/")) {
    file = "index.html";
  } else if (url.pathname.startsWith("/static/")) {
    file = url.pathname.slice("/static/".length);
  }
  if (!file || file.includes("..")) {
    res.writeHead(404).end("not found");
    return;
  }
  try {
    const body = await readFile(path.join(assets, file));
    res.writeHead(200, { "Content-Type": contentTypes[path.extname(file)] || "application/octet-stream" });
    res.end(body);
  } catch {
    res.writeHead(404).end("not found");
  }
});
await new Promise((resolve) => server.listen(0, "127.0.0.1", resolve));
const base = `http://127.0.0.1:${server.address().port}`;

/* The model pickers are comboboxes, not native selects: a select's popup grows
 * to the height of its option list, which with fifty models covered the form it
 * belonged to. Driving one means open it, optionally filter, then pick. */
async function pickModel(page, marker, value) {
  const combo = page.locator(`.combo:has(${marker})`).first();
  await combo.locator(".combo-trigger").click();
  const search = combo.locator(".combo-search");
  if (await search.count()) { await search.fill(value); }
  await combo.locator(".combo-opt").filter({ hasText: value }).first().click();
}

/* ---------- assertion bookkeeping ---------- */
const checks = [];
function check(name, ok, detail) {
  checks.push({ name, ok: Boolean(ok), detail: detail === undefined ? "" : String(detail) });
}
function checkEqual(name, actual, expected) {
  check(name, actual === expected, `实际 ${JSON.stringify(actual)} / 期望 ${JSON.stringify(expected)}`);
}

/* A message header carries the speaker label, the clock and — on the last
 * message of a call — that call's duration. Assertions here only care about the
 * label, so strip the other two rather than pinning exact timings. */
function speakerOf(text) {
  return text
    .replace(/\d{2}:\d{2}:\d{2}/g, "")
    .replace(/\d+(?:\.\d+)?ms|\d+(?:\.\d+)?s|\d+m\d+s/g, "")
    .trim();
}

/* The transcript folds a question's process behind one control and shows the
 * answer above it. A case that asserts what is inside the process opens it
 * first, the way a reader does — the assertions themselves stay about the
 * content, not about the fold. */
async function openTimeline(page) {
  for (let index = 0; index < 60; index += 1) {
    const next = page.locator(".cs-node:not([open]) > summary").first();
    if ((await next.count()) === 0) { break; }
    await next.click();
  }
  await page.waitForTimeout(250);
}

/* A jump scrolls smoothly; assertions read a settled position, so sample the
 * pane until two reads agree. */
async function settleScroll(page) {
  let last = -1;
  for (let round = 0; round < 40; round += 1) {
    const top = await page.evaluate(() => Math.round(document.getElementById("record-body").scrollTop));
    if (top === last) { return top; }
    last = top;
    await page.waitForTimeout(80);
  }
  return last;
}

/* ---------- mock API ---------- */
// The config view the mock answers with. Synthetic like every other fixture: no
// credential, no real endpoint.
const CONFIG_FIXTURE = {
  version: "1.0.0",
  commit: "test",
  workdir: "/path/to/workspace",
  files: { settings: ".agents/settings.json", models: ".agents/models.json" },
  // Sections carry the values in force plus which of them the file sets; the
  // rest are the engine's defaults, and the page marks them as such.
  runtime: {
    values: {
      max_team_turns: 4, max_calls_per_team_turn: 100, max_agent_rounds: 12,
      max_parallel: 2, max_coordinate_retries: 20,
      max_active_team_sessions: 100, max_task_context_depth: 10,
    },
    explicit: ["max_team_turns", "max_agent_rounds", "max_parallel"],
  },
  logging: {
    values: { level: "info", dir: ".agents/data/logs", max_file_size: "50MB", retention_days: 7 },
    explicit: ["level", "dir", "max_file_size", "retention_days"],
  },
  permission_mode: "default",
  permissions: {
    values: { bash: "allow", write: "allow", websearch: "allow", webfetch: "allow" },
    explicit: [],
  },
  tools: {
    repl: { enabled: true }, restricted_bash_phrases: [],
    // Both opt-in tools on, image pinned to a model and judge left on 自动, so the
    // card has to render one of each state.
    image: { enabled: true, model: "gpt-image" },
    judge: { enabled: true },
    speech: { enabled: false },
  },
  web: { provider: "duckduckgo", api_key_set: false, search: {}, fetch: {} },
  knowledge: { values: {}, explicit: [] },
  env_keys: ["WORKSPACE"],
  model: {
    default: "model-a",
    available: ["model-a", "model-b"],
    // The registry behind the ids: the page lists what each model is, and the
    // credential is reduced to whether one exists.
    profiles: [
      { name: "model-a", protocol: "openai_chat", maxInputTokens: 200000, maxOutputTokens: 32000,
        base_url: "https://api.example.com/v1", api_key_set: true, origin: "static",
        // Declared capability: three levels, and reasoning cannot be turned off.
        supportsReasoning: true, onlyReasoning: true, reasoning_efforts: ["low", "medium", "high"] },
      { name: "model-b", protocol: "openai_chat", maxInputTokens: 128000, api_key_set: false,
        origin: "discovery", supportsReasoning: false },
    ],
    // The provider catalog behind the registry: three entries, two of which this
    // deployment filtered out — the only place that difference is visible.
    discovery: [
      { provider: "gw", source: "cache", fetched: 6, kept: 1, elapsed_ms: 2,
        dropped: { include: 1, tool_call: 1, unsupported_type: 3 },
        catalog: [
          { id: "model-a", type: "chat", api_family: "chat-completions",
            context_tokens: 200000, output_tokens: 32000, tool_call: true },
          { id: "no-tools", type: "chat", api_family: "chat-completions",
            context_tokens: 100000, tool_call: false },
          { id: "gpt-image", type: "image", api_family: "images", context_tokens: 32000 },
          { id: "alt-image-model", type: "image", api_family: "images", context_tokens: 32000,
            cost: { text: { input: { price: 0.15, cache_read: 0.003 }, output: { price: 0.6 } } } },
          { id: "judge-model", type: "decision", api_family: "systemone", context_tokens: 8000 },
          // The engine speaks the Responses API too: a chat model that only
          // offers it is usable, and must not be filed under 不可用.
          { id: "responses-only", type: "chat", api_family: "responses", context_tokens: 200000 },
          { id: "elsewhere", type: "chat", api_family: "chat-completions", context_tokens: 8000 },
        ] },
      { provider: "broken", source: "error", fetched: 0, kept: 0, elapsed_ms: 30,
        error: "catalog request returned HTTP 401" },
    ],
  },
  assets: {
    flows: ["default.yml"], teams: ["desk.yml"], agents: ["planner", "fixer"],
    skills: ["demo-skill"], rules: ["minimal-change.md"], knowledge: [],
  },
  flow: {
    flow_id: "demo-flow",
    entry: "desk",
    teams: [
      { name: "desk", entry: true, lifecycle: "shared", calls: [{ name: "plan", type: "agent", agent: "planner" }] },
      { name: "fixer", lifecycle: "isolated", calls: [{ name: "patch", type: "agent", agent: "fixer" }] },
    ],
  },
  // Teams and Agents are definitions, not settings: the page reports them as
  // the runtime loaded them, so the fixtures mirror that shape.
  teams: [
    {
      name: "desk", id: "desk",
      calls: { plan: { id: "plan", type: "agent", agent: "planner" } },
      bindings: [{ alias: "desk", lifecycle: "shared" }],
      goal: "plan the work",
    },
    {
      name: "fixer", id: "fixer",
      calls: { patch: { id: "patch", type: "agent", agent: "fixer" } },
      bindings: [{ alias: "fixer", lifecycle: "isolated" }],
      goal: "",
    },
  ],
  agents: [
    {
      name: "planner",
      model: { model: "model-a", provider: "openai" },
      model_source: "AGENT.md",
      tools: { builtin: ["Read", "Grep"], custom: [], mcp: [] },
      // More than three, so the list has a tail that has to open.
      skills: ["demo-skill", "alpha", "beta", "gamma", "delta"],
      rules: ["minimal-change.md"],
      persona: { role: "planner" },
    },
    {
      name: "fixer",
      model: { model: "model-b" },
      model_source: "settings.agents.fixer",
      tools: { builtin: ["Read"], custom: [], mcp: [] },
      skills: [],
      rules: [],
      persona: { role: "fixer" },
    },
  ],
};

/* locked=true reproduces a server that requires the bearer token. The stream is
 * deliberately not mocked here: it is served by the local HTTP server above so
 * that frames arrive over time. */
function apiRouter(options = {}) {
  const state = { sent: null, created: null, createdUrl: "", createdCount: 0, recordRequests: [], turnEventRequests: [], listRequests: 0, stateRequests: 0, stateStreamRequests: 0, archivedRequests: 0, nodesRequests: 0, nodeQueries: [], topologyQueries: [], agentModelUpdates: [], defaultModelUpdates: [], previewPaths: [], previewModes: [], titleUpdates: [], archiveCalls: [], configFailures: 0, recallableAfter: "", archivedIds: new Set(), recoveryInterrupted: {}, recoveryRequests: [], headRequests: [], topologyPaths: [], blobRequests: [], sessionInterrupted: {}, taskRequests: [], taskRecordReads: 0 };
  // A session created from the UI is in the real index the moment it is
  // created; the fixture list has to grow the same way, or the sidebar
  // assertions would be checking a list the server would never return.
  const sessionFixtures = () => {
    const sessions = [...files.sessions.sessions].map((session) =>
      // A test can move a session through its states while another one is open;
      // that is the only way to prove the sidebar keeps watching without a
      // stream attached to it.
      state.sessionStates && state.sessionStates[session.id]
        ? { ...session, state: state.sessionStates[session.id] }
        : session);
    if (state.createdCount > 0) {
      sessions.unshift({
        id: "fs_created_from_ui",
        // A session is created without a name: the title comes from its first
        // input, so the list has to show the unnamed row until one arrives.
        title: "",
        turns: 0,
        tokens: 0,
        active: true,
        updated_at: "2026-11-10T00:00:00Z",
        ...(options.createdServerRow || {}),
      });
    }
    if (options.metaSession) {
      sessions.unshift({
        id: "fs_meta_session",
        title: "问 meta",
        turns: 1,
        tokens: 0,
        state: "done",
        source: "meta",
        updated_at: "2026-11-10T00:00:00Z",
      });
    }
    // The list row carries the recovery answer: a session a previous run left
    // unfinished reads interrupted with its count, without any per-row probe.
    sessions.forEach((session) => {
      const interrupted = state.sessionInterrupted && state.sessionInterrupted[session.id];
      if (interrupted) {
        session.interrupted = true;
        session.recovery_count = interrupted;
      }
    });
    const isArchived = (session) => Boolean(session.archived) || state.archivedIds.has(session.id);
    const archived = sessions.filter(isArchived).map((session) => ({ ...session, archived: true }));
    const active = sessions.filter((session) => !isArchived(session));
    return { archived, active };
  };
  // A server list that never sees a session created through the UI: while
  // frozenListSnapshot is set the answer is a snapshot taken here, which is
  // the only way to exercise the reconcile of a list that predates the
  // optimistic row. The test flips it off once it wants server values to win.
  const frozenList = options.frozenListSnapshot ? sessionFixtures() : null;
  /* headRoute decorates a record answer into a first-screen answer: the same
   * record page plus the task rail summary, the topology snapshot and the
   * recovery state that /head carries in one response. */
  const headRoute = (rawRoute, id, url) => ({
    request: () => rawRoute.request(),
    continue: () => rawRoute.continue(),
    fallback: () => rawRoute.fallback(),
    fulfill: async (arg) => {
      if (arg && arg.status === 200 && typeof arg.body === "string") {
        let decoded = null;
        try { decoded = JSON.parse(arg.body); } catch (error) { decoded = null; }
        if (decoded && typeof decoded === "object") {
          const askedTask = url.searchParams.get("task_key");
          const sidebar = files.tasks && files.tasks.sidebar && files.tasks.sidebar[id];
          decoded.tasks = sidebar || { session_id: id, summary: { total: 0 }, tasks: [] };
          if (sidebar) { state.taskRequests.push(id); }
          let topology = null;
          if (askedTask) {
            const perTask = files.tasks && files.tasks.topology && files.tasks.topology[id];
            topology = (perTask && perTask[askedTask]) || null;
            if (id === "fs_task_run" && askedTask === "task-run") {
              state.taskTopologyReads = (state.taskTopologyReads || 0) + 1;
              if (state.taskTopologyReads > 1) { topology = perTask["task-run-after"] || topology; }
            }
          } else {
            topology = id === "fs_multi_agent" ? files.topologyMulti
              : id === "fs_at_instances" ? files.topologyAtInstances
              : id === "fs_at_continuable" ? files.topologyAtContinuable
              : id === "fs_run_isolated" ? files.topologyRunIsolated
              : id === "fs_run_new_team" ? files.topologyRunNewTeam
              : files.topology;
          }
          decoded.topology = topology;
          decoded.running = false;
          decoded.interrupted = (state.recoveryInterrupted && state.recoveryInterrupted[id]) || [];
          return rawRoute.fulfill({ ...arg, body: JSON.stringify(decoded) });
        }
      }
      return rawRoute.fulfill(arg);
    },
  });
  const handler = async (route) => {
    const request = route.request();
    const url = new URL(request.url());
    // The first screen's head request answers the same record page plus the
    // task summary, the topology snapshot and the recovery state; the router
    // serves it through the record path so every fixture stays one source.
    const headMatch = url.pathname.match(/^\/api\/sessions\/([^/]+)\/head$/);
    if (headMatch) {
      state.headRequests.push(url.search || "(no query)");
      route = headRoute(route, decodeURIComponent(headMatch[1]), url);
    }
    const viewPath = headMatch ? url.pathname.replace(/\/head$/, "/record") : url.pathname;
    const authorized = (request.headers()["authorization"] || "") === `Bearer ${TOKEN}`;
    const locked = options.locked && !authorized;

    if (locked) {
      return route.fulfill({ status: 401, body: "unauthorized" });
    }
    // The page asks for its build identity once and hides the row when the
    // answer is missing or says dev. Without a route here every console-error
    // assertion fails on a 404 the fixture never meant to test.
    if (url.pathname === "/api/health") {
      return route.fulfill({
        status: 200,
        contentType: "application/json",
        // No version: a source build reports none, and the page hides the row.
        body: JSON.stringify({ status: "ok" }),
      });
    }
    if (url.pathname === "/api/sessions" && request.method() === "GET") {
      state.listRequests += 1;
      const wantsArchived = url.searchParams.get("archived") === "1";
      const includeArchived = wantsArchived || url.searchParams.get("include_archived") === "1";
      if (wantsArchived) { state.archivedRequests += 1; }
      // The rail is rebuilt empty and then filled from this answer. A test that
      // wants to see what happens in between holds the first answer back for a
      // moment, which is the only way to interleave the list with the stream.
      if (options.listDelayMs && state.listRequests === 1) {
        await new Promise((resolve) => setTimeout(resolve, options.listDelayMs));
      }
      const { archived, active } = (options.frozenListSnapshot && frozenList) || sessionFixtures();
      if (wantsArchived) {
        return route.fulfill({
          status: 200,
          contentType: "application/json",
          body: JSON.stringify({ sessions: archived, archived_count: archived.length }),
        });
      }
      const rows = includeArchived ? [...active, ...archived] : active;
      return route.fulfill({
        status: 200,
        contentType: "application/json",
        body: JSON.stringify({ sessions: rows, archived_count: archived.length }),
      });
    }
    // The compact state poll a sidebar falls back to when the workspace stream
    // is not available: state, cursor and counters, without titles.
    if (url.pathname === "/api/sessions/states" && request.method() === "GET") {
      state.stateRequests += 1;
      const { archived, active } = sessionFixtures();
      const rows = active.map((session) => ({
        id: session.id,
        state: session.state || "done",
        latest_seq: session.latest_seq || 0,
        turns: session.turns || 0,
        tokens: session.tokens || 0,
        updated_at: session.updated_at || "",
        interrupted: session.interrupted === true,
        recovery_count: session.recovery_count || 0,
      }));
      return route.fulfill({
        status: 200,
        contentType: "application/json",
        body: JSON.stringify({ sessions: rows, archived_count: archived.length }),
      });
    }
    // The workspace state stream: an idle stream by default (cases that do not
    // opt in then exercise the compact polling fallback), and real frames from
    // the local server when `stateStream` is set.
    if (url.pathname === "/api/sessions/stream" && request.method() === "GET") {
      state.stateStreamRequests += 1;
      if (!options.stateStream) {
        return route.fulfill({ status: 200, contentType: "text/event-stream", body: "" });
      }
      return route.continue();
    }
    if (url.pathname === "/api/sessions" && request.method() === "POST") {
      const body = request.postData();
      state.createdUrl = request.url();
      state.created = body ? JSON.parse(body) : null;
      state.createdCount += 1;
      return route.fulfill({
        status: 200,
        contentType: "application/json",
        body: JSON.stringify({ session: { id: "fs_created_from_ui" } }),
      });
    }
    // Configured graph plus execution state. Synthetic like every other fixture:
    // the names, ids and statuses are made up, not taken from a real session.
    // The sidebar footer prints the build it was served from, so the page asks
    // for it on every load. Answering it here keeps "no console error" honest
    // instead of trading a missing route for a silent 404.
    if (url.pathname === "/api/health") {
      return route.fulfill({
        status: 200,
        contentType: "application/json",
        body: JSON.stringify({ ready: true, version: "0.0.0-test", commit: "test", sessions_loaded: 8 }),
      });
    }
    // One real PNG for a workspace image, 404 for the path the fixture says is
    // missing. The page has to distinguish "fetched" from "cannot be shown".
    const sessionPatch = url.pathname.match(/^\/api\/sessions\/([^/]+)$/);
    if (sessionPatch && request.method() === "PATCH") {
      const patchID = decodeURIComponent(sessionPatch[1]);
      const body = JSON.parse(request.postData() || "{}");
      if (Object.prototype.hasOwnProperty.call(body, "title")) {
        state.titleUpdates.push({ session_id: patchID, title: body.title });
        return route.fulfill({ status: 200, contentType: "application/json", body: JSON.stringify({ updated: true }) });
      }
      state.archiveCalls.push({ session_id: patchID, archived: !!body.archived });
      if (body.archived) { state.archivedIds.add(patchID); } else { state.archivedIds.delete(patchID); }
      return route.fulfill({
        status: 200,
        contentType: "application/json",
        body: JSON.stringify({ session_id: patchID, archived: !!body.archived }),
      });
    }
    if (url.pathname === "/api/preview") {
      const previewPath = url.searchParams.get("path") || "";
      const mode = url.searchParams.get("mode") || "";
      state.previewPaths.push(previewPath);
      state.previewModes.push(mode);
      // The panel picks its viewer from kind, so an image path has to say so —
      // otherwise every preview renders as text and the image viewer is never
      // reachable from a test.
      if (/\.(png|jpe?g|gif|webp)$/i.test(previewPath)) {
        return route.fulfill({
          status: 200, contentType: "application/json",
          body: JSON.stringify({ path: previewPath, kind: "image", width: 4, height: 8, bytes: 96 }),
        });
      }
      // Markdown, HTML and SVG have a reading layout: `mode=read` answers the
      // whole document, the default answers the same text as a source window.
      const document = /\.(md|markdown)$/i.test(previewPath) ? "# 文档标题\n\n正文段落\n"
        : /\.(html?)$/i.test(previewPath) ? "<h1>页面标题</h1>\n"
        : /\.svg$/i.test(previewPath) ? '<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 8 8"><rect width="8" height="8"/></svg>'
        : "";
      // A document above the reading size cap answers the source window and
      // says why the layout was not offered.
      if (/big\.md$/i.test(previewPath)) {
        return route.fulfill({
          status: 200, contentType: "application/json",
          body: JSON.stringify({
            path: previewPath, kind: "text", content: "note",
            line_start: 1, line_end: 1, total_lines: 1200, total_bytes: 4, truncated: true,
            read_available: true, read_error: "文件超过 2 MiB，未进入阅读模式",
          }),
        });
      }
      if (document) {
        const lines = document.replace(/\n$/, "").split("\n").length;
        return route.fulfill({
          status: 200, contentType: "application/json",
          body: JSON.stringify({
            path: previewPath, kind: "text", content: document,
            line_start: 1, line_end: lines, total_lines: lines,
            total_bytes: document.length, truncated: false,
            read_available: true, reading: mode === "read",
          }),
        });
      }
      return route.fulfill({
        status: 200, contentType: "application/json",
        body: JSON.stringify({
          path: previewPath, kind: "text", content: "note",
          line_start: 1, line_end: 1, total_lines: 1, total_bytes: 4, truncated: false,
        }),
      });
    }
    // Fixtures report no interrupted execution unless a test names the session.
    const recoveryPath = url.pathname.match(/^\/api\/sessions\/([^/]+)\/recovery$/);
    if (recoveryPath && request.method() === "GET") {
      const sessionID = decodeURIComponent(recoveryPath[1]);
      state.recoveryRequests.push(sessionID);
      const interrupted = (state.recoveryInterrupted && state.recoveryInterrupted[sessionID]) || [];
      return route.fulfill({
        status: 200, contentType: "application/json",
        body: JSON.stringify({ session: null, interrupted }),
      });
    }
    if (url.pathname === "/api/preview/roots") {
      return route.fulfill({
        status: 200, contentType: "application/json",
        body: JSON.stringify({ roots: [{ name: "workspace", path: "." }] }),
      });
    }
    // The panel and the full-screen view both read a directory's pictures from
    // this list; two of them is the smallest album whose steps can be told apart.
    // The mix directory holds one file per viewer so a step can cross kinds.
    if (url.pathname === "/api/preview/list") {
      const dir = url.searchParams.get("path") || ".";
      let entries = [];
      if (dir === ".") {
        entries = [
          { name: "shot.png", dir: false, size: 96, kind: "image" },
          { name: "frame.png", dir: false, size: 96, kind: "image" },
        ];
      } else if (dir === "mix" || dir === "./mix") {
        entries = [
          { name: "a.txt", dir: false, size: 4, kind: "text" },
          { name: "b.png", dir: false, size: 96, kind: "image" },
          { name: "c.md", dir: false, size: 4, kind: "text" },
        ];
      }
      return route.fulfill({
        status: 200, contentType: "application/json",
        body: JSON.stringify({ path: dir, entries }),
      });
    }
    if (url.pathname === "/api/preview/raw") {
      state.previewPaths.push(url.searchParams.get("path") || "");
      if ((url.searchParams.get("path") || "").includes("missing")) {
        return route.fulfill({ status: 404, body: "not found" });
      }
      const png = Buffer.from(
        "iVBORw0KGgoAAAANSUhEUgAAAAQAAAAIAQMAAAD0K1czAAAAIGNIUk0AAHomAACAhAAA+gAAAIDoAAB1MAAA6mAAADqYAAAXcJy6UTwAAAAGUExURUdwTAAAAP8P5xQAAAABYktHRAJmC3xkAAAAB3RJTUUH6gsKBQcKAAAAFkl0RVh0Q29tbWVudABidWlsdCBieSB0ZXN0c5nQvS8AAAAUSURBVAjXY2BgYGRgYGBkYGBgAAAJAAH/i6mJAAAAAElFTkSuQmCC",
        "base64");
      return route.fulfill({ status: 200, contentType: "image/png", body: png });
    }
    const topologyPath = url.pathname.match(/^\/api\/sessions\/([^/]+)\/topology$/);
    if (topologyPath) {
      state.topologyPaths.push(url.pathname + url.search);
      // The graph has to describe the same Flow as the record being viewed, so
      // the multi-agent session gets its own fixture.
      const graphID = decodeURIComponent(topologyPath[1]);
      const askedTask = url.searchParams.get("task_key");
      if (askedTask) {
        state.topologyQueries.push(url.search);
        const perTask = files.tasks && files.tasks.topology && files.tasks.topology[graphID];
        let scoped = perTask && perTask[askedTask];
        if (!scoped) {
          return route.fulfill({ status: 404, contentType: "text/plain", body: `task ${askedTask} not found in session ${graphID}` });
        }
        if (graphID === "fs_task_run" && askedTask === "task-run") {
          state.taskTopologyReads = (state.taskTopologyReads || 0) + 1;
          if (state.taskTopologyReads > 1) {
            scoped = perTask["task-run-after"] || scoped;
          }
        }
        return route.fulfill({ status: 200, contentType: "application/json", body: JSON.stringify(scoped) });
      }
      const graph = graphID === "fs_multi_agent" ? files.topologyMulti
        : graphID === "fs_at_instances" ? files.topologyAtInstances
        : graphID === "fs_at_continuable" ? files.topologyAtContinuable
        : graphID === "fs_run_isolated" ? files.topologyRunIsolated
        : graphID === "fs_run_new_team" ? files.topologyRunNewTeamAfter
        : files.topology;
      return route.fulfill({
        status: 200,
        contentType: "application/json",
        body: JSON.stringify(graph),
      });
    }
    // The settings page behind the sidebar's config entry. Shape only: the
    // server sends no credentials, so neither does this fixture. PATCH returns
    // the same snapshot with the flags the real endpoint sets.
    // Switching an Agent's model edits a definition file, so the page posts to
    // its own endpoint instead of patching settings.json.
    if (url.pathname === "/api/models/default" && request.method() === "PUT") {
      state.defaultModelUpdates.push(JSON.parse(request.postData() || "{}"));
      return route.fulfill({
        status: 200,
        contentType: "application/json",
        body: JSON.stringify({ updated: true, restart_required: true, files: [".agents/models.json"] }),
      });
    }
    const agentModelPath = url.pathname.match(/^\/api\/agents\/([^/]+)\/model$/);
    if (agentModelPath && request.method() === "PUT") {
      const update = JSON.parse(request.postData() || "{}");
      state.agentModelUpdates.push(Object.assign({ agent: decodeURIComponent(agentModelPath[1]) }, update));
      return route.fulfill({
        status: 200,
        contentType: "application/json",
        body: JSON.stringify({ updated: true, files: [".agents/agents/planner/AGENT.md"] }),
      });
    }
    if (/^\/api\/sessions\/[^/]+\/cancel$/.test(url.pathname)) {
      state.cancelled = true;
      return route.fulfill({ status: 200, contentType: "application/json", body: JSON.stringify({ cancelled: true }) });
    }
    if (/^\/api\/sessions\/[^/]+\/approvals$/.test(url.pathname)) {
      state.approvalPosts = (state.approvalPosts || 0) + 1;
      return route.fulfill({ status: 200, contentType: "application/json", body: JSON.stringify({ approved: true }) });
    }
    if (url.pathname === "/api/config") {
      if (state.configFailures > 0) {
        state.configFailures -= 1;
        return route.fulfill({ status: 500, contentType: "application/json", body: JSON.stringify({ error: "boom" }) });
      }
      if (request.method() === "PATCH") {
        state.configPatch = JSON.parse(request.postData() || "{}");
        return route.fulfill({
          status: 200,
          contentType: "application/json",
          body: JSON.stringify({ ...CONFIG_FIXTURE, updated: true, restart_required: true }),
        });
      }
      return route.fulfill({
        status: 200,
        contentType: "application/json",
        body: JSON.stringify(CONFIG_FIXTURE),
      });
    }
    /* A session that keeps growing while it is open. Each read answers one event
     * more, so a view that was redrawn from a fresh answer is distinguishable
     * from one drawn out of what the page opened with. */
    if (viewPath === "/api/sessions/fs_refresh/record") {
      state.recordRequests.push(url.search || "(no query)");
      // A little latency so "three tab switches ask once" is a statement about
      // request sharing rather than about three clicks landing in one tick.
      await new Promise((resolve) => setTimeout(resolve, 300));
      const seen = state.recordRequests.length;
      const events = files.single.events.slice();
      for (let i = 1; i < seen; i += 1) {
        events.push({
          seq: 9 + i,
          type: "session.tool_call.started",
          created_at: "2026-11-10T00:00:10.000Z",
          payload: { tool_call_id: `call_late_${i}`, tool_name: "read", arguments: {} },
        });
      }
      await new Promise((resolve) => setTimeout(resolve, 250));
      return route.fulfill({
        status: 200,
        contentType: "application/json",
        body: JSON.stringify({
          ...files.single,
          session: { id: "fs_refresh", status: "completed" },
          events,
          latest_seq: events[events.length - 1].seq,
          truncated: 0,
        }),
      });
    }
    /* The newest page answers; the older page it points at fails. What the
     * first page holds has to stay readable: a page that cannot be fetched is a
     * banner, not a blank conversation. */
    if (viewPath === "/api/sessions/fs_paged_broken/record") {
      const before = parseInt(url.searchParams.get("before") || "0", 10) || 0;
      state.recordRequests.push(url.search || "(no query)");
      if (before > 0) { return route.fulfill({ status: 500, body: "boom" }); }
      const all = files.single.events;
      return route.fulfill({
        status: 200,
        contentType: "application/json",
        body: JSON.stringify({
          ...files.single,
          session: { id: "fs_paged_broken", status: "completed" },
          after_seq: 0,
          events: all,
          latest_seq: all[all.length - 1].seq,
          truncated: 0,
          page: {
            turns_limit: 10,
            oldest_first_seq: all[0].seq,
            has_more_before: true,
          },
        }),
      });
    }
    /* A conversation longer than one history page, answered the way the server
     * does it: the newest turns first, and a cursor to walk back with. Built
     * from the single-turn fixture so the event shapes stay synthetic and in
     * one place. */
    if (viewPath === "/api/sessions/fs_long/record") {
      state.recordRequests.push(url.search || "(no query)");
      await new Promise((resolve) => setTimeout(resolve, 900));
      const turns = longConversation(60);
      const perTurn = turns[0].events.length;
      const limitTurns = parseInt(url.searchParams.get("limit_turns") || "0", 10) || 10;
      const before = parseInt(url.searchParams.get("before") || "0", 10) || 0;
      /* A delta request (after_seq) answers only what was appended. The server
       * does the same; the fixture has to, or a client that resumes from its
       * cursor would receive the conversation again and look correct while
       * wasting the request. */
      const afterSeq = parseInt(url.searchParams.get("after_seq") || "0", 10) || 0;
      if (afterSeq > 0) {
        const history = [{
          seq: 1,
          type: "session.created",
          created_at: "2026-11-10T00:00:00.000Z",
          payload: { session: { id: "fs_long", status: "created" } },
        }].concat(turns.flatMap((turn) => turn.events));
        const fresh = history.filter((event) => event.seq > afterSeq);
        return route.fulfill({
          status: 200,
          contentType: "application/json",
          body: JSON.stringify({
            ...files.single,
            session: { id: "fs_long", status: "completed" },
            after_seq: afterSeq,
            events: fresh,
            truncated: 0,
            latest_seq: history[history.length - 1].seq,
          }),
        });
      }
      const endTurn = before > 0 ? Math.floor((before - 1) / perTurn) : turns.length;
      const startTurn = Math.max(0, endTurn - limitTurns);
      /* Every page carries the session-level events, whose sequence sits below
       * every turn: a client that took its cursor from the lowest seq on the
       * page would ask for the beginning of the conversation again. */
      const sessionEvent = {
        seq: 1,
        type: "session.created",
        created_at: "2026-11-10T00:00:00.000Z",
        payload: { session: { id: "fs_long", status: "created" } },
      };
      const events = [sessionEvent].concat(
        turns.slice(startTurn, endTurn).flatMap((turn) => turn.events));
      return route.fulfill({
        status: 200,
        contentType: "application/json",
        body: JSON.stringify({
          ...files.single,
          session: { id: "fs_long", status: "completed" },
          events,
          truncated: 0,
          latest_seq: turns[turns.length - 1].events[perTurn - 1].seq,
          page: {
            turns_limit: limitTurns,
            oldest_first_seq: startTurn * perTurn + 2,
            has_more_before: startTurn > 0,
          },
        }),
      });
    }
    /* One turn too large to send whole: its question and its answer, plus the
     * count of what the server folded away. */
    if (viewPath === "/api/sessions/fs_folded/record") {
      const all = files.single.events;
      const kept = all.filter((event) =>
        event.type === "session.turn.started" || event.type === "session.turn.ended");
      return route.fulfill({
        status: 200,
        contentType: "application/json",
        body: JSON.stringify({
          ...files.single,
          session: { id: "fs_folded", status: "completed" },
          events: kept,
          truncated: all.length - kept.length,
          latest_seq: all[all.length - 1].seq,
          turns: [{
            id: "ft_single",
            first_seq: kept[0].seq,
            last_seq: kept[kept.length - 1].seq,
            origin: "user",
            user_turn: true,
            event_count: all.length,
            folded: true,
            folded_events: all.length - kept.length,
          }],
          page: {
            turns_limit: 10,
            oldest_first_seq: kept[0].seq,
            has_more_before: false,
          },
        }),
      });
    }
    const turnEvents = url.pathname.match(/^\/api\/sessions\/([^/]+)\/turns\/([^/]+)\/events$/);
    if (turnEvents) {
      state.turnEventRequests.push(url.pathname);
      if (turnEvents[1] === "fs_team_tree_folded") {
        const all = files.teamSessions.events;
        return route.fulfill({
          status: 200,
          contentType: "application/json",
          body: JSON.stringify({
            turn_id: turnEvents[2],
            root_id: turnEvents[2],
            events: all,
            latest_seq: all[all.length - 1].seq,
            truncated: 0,
          }),
        });
      }
      // The folded-usage session carries one turn that also reports a cache hit:
      // the same numbers the record folded into the turn, so the usage line reads
      // the same before and after the page fetches the process.
      const all = turnEvents[1] !== "fs_folded_usage" ? files.single.events
        : files.single.events.map((event) => {
          if (event.type !== "session.agent.model_response") { return event; }
          const copy = JSON.parse(JSON.stringify(event));
          copy.payload.usage = { prompt_tokens: 12345, completion_tokens: 244, prompt_cache_hit_tokens: 9000, prompt_cache_miss_tokens: 3345, cache_reported: true, cache_hit_rate: 72.9 };
          return copy;
        });
      return route.fulfill({
        status: 200,
        contentType: "application/json",
        body: JSON.stringify({
          turn_id: turnEvents[2],
          root_id: turnEvents[2],
          events: all,
          latest_seq: all[all.length - 1].seq,
          truncated: 0,
        }),
      });
    }
    /* The newest page, with a cursor the page walks back by. */
    if (viewPath === "/api/sessions/fs_paged/record") {
      const limitTurns = parseInt(url.searchParams.get("limit_turns") || "0", 10) || 0;
      state.recordRequests.push(url.search || "(no query)");
      const all = files.single.events;
      return route.fulfill({
        status: 200,
        contentType: "application/json",
        body: JSON.stringify({
          ...files.single,
          session: { id: "fs_paged", status: "completed" },
          after_seq: 0,
          events: all,
          latest_seq: all[all.length - 1].seq,
          truncated: 0,
          page: {
            turns_limit: limitTurns,
            oldest_first_seq: all[0].seq,
            has_more_before: false,
          },
        }),
      });
    }
    // The record after a recall: the recalled turn's events are gone and the
    // previous turn becomes the recallable one. Derived rather than a second
    // fixture, so the two states cannot drift apart.
    const recalledRecord = () => {
      if (!state.recalled) return files.recall;
      const target = state.recalled.flow_turn_id;
      const record = JSON.parse(JSON.stringify(files.recall));
      record.events = record.events.filter((event) => event.flow_turn_id !== target);
      record.recallable_turn_id = "ft_recall_one";
      return record;
    };
    // The same question with its answer taken away: every call is over, the
    // turn ended between the question and the result. Derived from the folded
    // fixture so the row set stays the one the page already knows.
    const noAnswerRecord = () => {
      const record = JSON.parse(JSON.stringify(files.teamSessionsFolded));
      record.session = Object.assign({}, record.session, { id: "fs_no_answer_done", status: "running" });
      record.events = record.events.filter((event) =>
        !(event.type === "session.turn.ended" && (event.payload || {}).reply));
      return record;
    };

    const recordFor = (id) => id === "fs_live_refresh"
        ? (state.liveRefreshReads ? files.liveRefreshFolded : files.liveRefresh)
        : id === "fs_team_tree_folded" ? files.teamSessionsFolded
        : id === "fs_no_answer_done" ? noAnswerRecord()
        : id === "fs_team_tree" ? files.teamSessions
        : id === "fs_multi_agent" ? files.multi
        : id === "fs_at_instances" ? emptyRecord(id)
        : id === "fs_at_continuable" ? emptyRecord(id)
        : id === "fs_run_live" ? files.runLive
        : id === "fs_run_isolated" ? files.runIsolated
        : id === "fs_run_new_team" ? files.runNewTeam
        : id === "fs_created_from_ui" ? emptyRecord(id)
        : id === "fs_stale_status" ? files.staleStatus
        : id === "fs_live_turn" ? files.liveTurn
        : id === "fs_reasoning" ? files.reasoning
        : id === "fs_open_turn" ? files.openTurn
        : id === "fs_open_turn_unreported" ? Object.assign({}, files.openTurn, { session: { id: "fs_open_turn_unreported", status: "running" } })
        : id === "fs_live_call" ? files.liveCall
        : id === "fs_approval" ? files.approval
        : id === "fs_approval_pending" ? files.approvalPending
        : id === "fs_interleave" ? files.interleave
        : id === "fs_titled" ? files.titled
        : id === "fs_folded_usage" ? files.foldedUsage
        : id === "fs_title_server" ? files.titleFromServer
        : id === "fs_images" ? files.images
        : id === "fs_mermaid" ? files.mermaid
        : id === "fs_recall_calls" ? recalledRecord()
        : id === "fs_cancelled" ? files.cancelled
        : id === "fs_answers" ? files.answers
        : id === "fs_call_height" ? files.callHeight
        : id === "fs_many_answers" ? files.manyAnswers
        : id === "fs_process" ? files.process
        : id === "fs_repl_calls" ? files.repl
        : id === "fs_formats_demo" ? files.formats
        : id === "fs_ask" ? files.ask

        : id === "fs_tasks" ? files.taskRecord
        : id === "fs_task_live" ? files.taskLive
        : id === "fs_links" ? files.links
        : id === "fs_hung_stream" ? Object.assign({}, files.single, { session: { id: "fs_hung_stream", status: "completed" } })
        : files.single;

    // The execution tree is its own endpoint in the server: the record page
    // leaves it out and the tree view asks for it when it is opened.
    const nodesMatch = url.pathname.match(/^\/api\/sessions\/([^/]+)\/nodes$/);
    if (nodesMatch && request.method() === "GET") {
      const id = decodeURIComponent(nodesMatch[1]);
      const askedTask = url.searchParams.get("task_key");
      if (askedTask) {
        state.nodeQueries.push(url.search);
        const perTask = files.tasks && files.tasks.nodes && files.tasks.nodes[id];
        const scoped = perTask && perTask[askedTask];
        if (!scoped) {
          return route.fulfill({ status: 404, contentType: "text/plain", body: `task ${askedTask} not found in session ${id}` });
        }
        return route.fulfill({
          status: 200,
          contentType: "application/json",
          body: JSON.stringify({ session_id: id, nodes: scoped, latest_seq: 21 }),
        });
      }
      const record = recordFor(id);
      state.nodesRequests += 1;
      return route.fulfill({
        status: 200,
        contentType: "application/json",
        body: JSON.stringify({
          session_id: id,
          nodes: record.nodes || [],
          latest_seq: record.latest_seq || 0,
        }),
      });
    }

    /* The task rail reads the session's tasks folded by task_key. Most fixtures
     * have none; a fixture that does answers with its own list. */
    const tasksPath = url.pathname.match(/^\/api\/sessions\/([^/]+)\/tasks$/);
    if (tasksPath && request.method() === "GET") {
      const id = decodeURIComponent(tasksPath[1]);
      state.taskRequests.push(id);
      let view = files.tasks && files.tasks.sidebar && files.tasks.sidebar[id];
      /* The rail's live case: the fold the page opened with has the task
       * running; every fold after the stream reports the end is finished. */
      if (id === "fs_task_live" && state.taskRequests.filter((item) => item === id).length > 1) {
        view = files.tasks.sidebar.fs_task_live_done;
      }
      return route.fulfill({
        status: 200,
        contentType: "application/json",
        body: JSON.stringify(view || {
          session_id: id,
          summary: { total: 0, running: 0, waiting: 0, done: 0, failed: 0, cancelled: 0, interrupted: 0 },
          tasks: [],
        }),
      });
    }
    /* One event's payload body on demand: fields=blob skips the projection and
     * the size cap, so the answer carries the checkpoint messages the summary
     * page left out. */
    if (viewPath.startsWith("/api/sessions/") && viewPath.endsWith("/record") &&
        url.searchParams.get("fields") === "blob") {
      const id = viewPath.split("/")[3];
      state.blobRequests.push(url.pathname + url.search);
      const afterSeq = Number(url.searchParams.get("after_seq") || 0);
      const full = JSON.parse(JSON.stringify(recordFor(id)));
      (full.events || []).forEach((event) => {
        const payload = event.payload || {};
        if (payload.call_result && typeof payload.call_result === "object") {
          payload.call_result.checkpoint = Object.assign({}, payload.call_result.checkpoint || {}, {
            id: "ck_blob",
            messages: [{ role: "user", text: "完整正文：" + "x".repeat(2048) }],
          });
        }
        delete payload.omitted;
        delete event.omitted;
      });
      full.events = (full.events || []).filter((event) => (event.seq || 0) > afterSeq && (event.seq || 0) <= afterSeq + 50);
      return route.fulfill({ status: 200, contentType: "application/json", body: JSON.stringify(full) });
    }
    if (viewPath.startsWith("/api/sessions/") && viewPath.endsWith("/record")) {
      const id = url.pathname.split("/")[3];
      // A task view asks the record endpoint for one task's thread; the answer
      // carries the task header and only that task's events.
      const askedTask = url.searchParams.get("task_key");
      if (askedTask) {
        const records = (files.tasks && files.tasks.records && files.tasks.records[id]) || {};
        let focused = records[askedTask];
        if (!focused) {
          return route.fulfill({ status: 404, contentType: "text/plain", body: `task ${askedTask} not found in session ${id}` });
        }
        /* The task view's live case: the first read is the record the page
         * opened with; the re-read after the stream carries the new instance,
         * the reply and the question card. */
        if (id === "fs_task_focus" && askedTask === "task-focus") {
          state.taskRecordReads += 1;
          if (state.taskRecordReads > 1) {
            focused = records["task-focus-after"] || focused;
          }
        }
        /* The run board's live case: the page load and the run tab's own
         * refresh read the opened record; the re-read after the stream carries
         * the ended turn and the new Team. */
        if (id === "fs_task_run" && askedTask === "task-run") {
          state.taskRunRecordReads = (state.taskRunRecordReads || 0) + 1;
          if (state.taskRunRecordReads > 2) {
            focused = records["task-run-after"] || focused;
          }
        }
        return route.fulfill({ status: 200, contentType: "application/json", body: JSON.stringify(focused) });
      }
      // A session created from the UI has nothing in it yet: one created event,
      // zero counters. That is the shape the page has to announce.
      const record = recordFor(id);
      // The first read is the page it opened with (no call summary yet); every
      // read after it is the folded page a refresh gets back.
      if (id === "fs_live_refresh" && !url.searchParams.get("after_seq")) {
        state.liveRefreshReads = (state.liveRefreshReads || 0) + 1;
      }
      /* Honour after_seq the way the server does: it returns what was appended
       * after that point, not the whole record again. Returning everything here
       * would make a deletion look like an append, and a page that only ever
       * asked for deltas would appear to notice a recall it cannot actually
       * see — which is exactly the bug this suite is supposed to catch. */
      const afterSeq = Number(url.searchParams.get("after_seq") || 0);
      if (id === "fs_recall_calls") { state.recordRequests.push(url.search || "(no query)"); }
      /* The real record does not carry the tree; a fixture that has one is
       * answering like an older server, unless a test asks for the split shape. */
      const responseRecord = options.stripNodes ? Object.assign({}, record, { nodes: undefined }) : record;
      /* The real server's summary projection marks the fields it left out of a
       * payload with omitted; the fixtures mirror that for the event whose
       * call_result would carry a checkpoint. */
      if (options.blobProjection) {
        (responseRecord.events || []).forEach((event) => {
          if (event.seq !== 7) { return; }
          const payload = event.payload || {};
          const call = payload.call_result;
          if (!call || typeof call !== "object") { return; }
          call.checkpoint = Object.assign({}, call.checkpoint || {}, { id: "ck_blob", status: "waiting_input" });
          payload.omitted = ["call_result.checkpoint.messages"];
          event.omitted = ["call_result.checkpoint.messages"];
        });
      }
      if (afterSeq > 0) {
        const appended = (responseRecord.events || []).filter((event) => (event.seq || 0) > afterSeq);
        /* The turn the stream just delivered is the latest user turn, so what
         * the server would take back moved to it. That derivation lives in the
         * store; the mock states its result. */
        const recallable = state.recallableAfter || responseRecord.recallable_turn_id;
        return route.fulfill({
          status: 200,
          contentType: "application/json",
          body: JSON.stringify(Object.assign({}, responseRecord, {
            recallable_turn_id: recallable,
            events: appended,
            page: Object.assign({}, responseRecord.page || {}, { latest_seq: afterSeq }),
          })),
        });
      }
      return route.fulfill({ status: 200, contentType: "application/json", body: JSON.stringify(responseRecord) });
    }
    const recallPath = url.pathname.match(/^\/api\/sessions\/([^/]+)\/recall$/);
    if (recallPath && request.method() === "POST") {
      const body = Object.assign({ session_id: decodeURIComponent(recallPath[1]) }, JSON.parse(request.postData() || "{}"));
      state.recalled = body;
      return route.fulfill({
        status: 200,
        contentType: "application/json",
        body: JSON.stringify({
          recall_id: "rc_e2e",
          seq: 99,
          flow_turn_ids: [body.flow_turn_id],
          draft: "第二问：把结论写成报告",
        }),
      });
    }
    // 202 accepted: the turn runs in the background and its events arrive on the
    // session stream, so the reply says "accepted", not "done".
    const eventsPost = url.pathname.match(/^\/api\/sessions\/([^/]+)\/turns$/);
    if (eventsPost && request.method() === "POST") {
      state.sent = {
        url: request.url(),
        method: request.method(),
        headers: request.headers(),
        body: JSON.parse(request.postData() || "{}"),
      };
      // One input stands for a send the server refused, so the page's failure
      // path can be driven without a flaky network.
      if (state.sent.body && state.sent.body.input === "拒收的消息") {
        return route.fulfill({ status: 500, contentType: "text/plain", body: "session is busy" });
      }
      if (options.turnDelayMs) {
        await new Promise((resolve) => setTimeout(resolve, options.turnDelayMs));
      }
      return route.fulfill({
        status: 202,
        contentType: "application/json",
        body: JSON.stringify({ session: { id: eventsPost[1], status: "running" }, queued: false }),
      });
    }
    if (/^\/api\/sessions\/[^/]+\/turns$/.test(url.pathname)) {
      state.sent = {
        url: request.url(),
        method: request.method(),
        headers: request.headers(),
        body: JSON.parse(request.postData() || "{}"),
      };
      // The real endpoint is synchronous: it answers when the whole turn is
      // done. Waiting here keeps the mock honest, so the live stream is not cut
      // short by a reply that no real server would send that early.
      if (options.turnDelayMs) {
        await new Promise((resolve) => setTimeout(resolve, options.turnDelayMs));
      }
      return route.fulfill({ status: 200, contentType: "application/json", body: '{"ok":true}' });
    }
    if (/^\/api\/sessions\/[^/]+\/stream$/.test(url.pathname)) {
      if (options.hungStream) {
        return route.continue();
      }
      if (options.firstTurn) {
        return route.fulfill({ status: 200, headers: { "Content-Type": "text/event-stream" },
          body: files.streamFirstTurn });
      }
      if (!options.stream) {
        // An idle conversation: the endpoint stays open with nothing to send.
        return route.fulfill({ status: 200, headers: { "Content-Type": "text/event-stream" }, body: "" });
      }
      // Served by the local HTTP server, not mocked: frames have to arrive over
      // time for the live assertions to mean anything.
      return route.continue();
    }
    return route.fulfill({ status: 404, body: "not found" });
  };
  return { handler, state };
}

async function newPage(browser, options = {}) {
  const contextOptions = {};
  if (options.colorScheme) { contextOptions.colorScheme = options.colorScheme; }
  // The narrow layout is a set of media queries, so it can only be exercised
  // from a context that actually reports a phone: viewport alone leaves
  // `pointer` and `hover` at their desktop values.
  for (const key of ["viewport", "deviceScaleFactor", "isMobile", "hasTouch"]) {
    if (options[key] !== undefined) { contextOptions[key] = options[key]; }
  }
  const context = await browser.newContext(contextOptions);
  const router = apiRouter(options);
  await context.route("**/api/**", router.handler);
  if (options.token) {
    await context.addInitScript((token) => {
      window.localStorage.setItem("heron.serve.token", token);
    }, options.token);
  }
  const page = await context.newPage();
  const errors = [];
  page.on("pageerror", (error) => errors.push(String(error)));
  if (process.env.HERON_E2E_DEBUG) {
    page.on("response", (response) => {
      if (response.status() >= 400 && !response.url().includes("/api/")) {
        console.log("DEBUG 4xx:", response.status(), response.url());
      }
    });
  }
  page.on("console", (message) => {
    if (message.type() === "error") {
      const loc = message.location();
      errors.push(message.text() + (loc && loc.url ? " @ " + loc.url : ""));
    }
  });
  return { context, page, state: router.state, errors };
}

const browser = listOnly ? null : await chromium.launch(
  process.env.CHROMIUM_PATH ? { executablePath: process.env.CHROMIUM_PATH } : {}
);
await mkdir(resultsDir, { recursive: true });

let matchedCases = 0;

async function run(name, fn) {
  if (listOnly) { console.log(name); return; }
  // ONLY=<substring> runs one case: the runner otherwise takes a minute, and a
  // single failing assertion is easier to chase on its own.
  if (onlyFilters.length > 0 && !onlyFilters.some((needle) => name.includes(needle))) { return; }
  matchedCases += 1;
  const started = Date.now();
  try {
    await fn();
    console.log(`\n[${name}] 完成 (${Date.now() - started}ms)`);
  } catch (error) {
    check(`${name}: 未抛异常`, false, error && error.stack ? error.stack.split("\n")[0] : String(error));
    console.log(`\n[${name}] 抛异常: ${error.message}`);
  }
}

/* ---------- 1. token gate: server requires it, page asks for it ---------- */
await run("token gate", async () => {
  const { context, page, state, errors } = await newPage(browser, { locked: true });
  await page.goto(`${base}/`);
  await page.waitForSelector(".login", { timeout: 5000 });
  check("无 token 时出现登录框", await page.locator(".login").count() === 1);

  await page.fill(".token-input", TOKEN);
  await page.click(".login button");
  // The container exists before the list does: waiting on the rows is what makes
  // the count below meaningful instead of a race against the fetch.
  await page.waitForSelector(".row", { timeout: 5000 });
  check("输入 token 后进入会话列表", await page.locator(".row").count() === 3);
  check("登录后 token 落到 localStorage", (await page.evaluate(() => localStorage.getItem("heron.serve.token"))) === TOKEN);
  check("未登录时不发业务请求", state.sent === null);
  // The 401 itself is the expected outcome of the probe; a browser logs it as a
  // console error regardless, so only unexpected errors count here.
  const realErrors = errors.filter((text) => !text.includes("401"));
  check("无 console error（401 探测除外）", realErrors.length === 0, realErrors.join(" | "));
  await context.close();
});

/* ---------- 2. loopback: server needs no token, page must not ask ---------- */
await run("loopback without token", async () => {
  const { context, page, errors } = await newPage(browser, {});
  await page.goto(`${base}/`);
  // The container exists before the list does: waiting on the rows is what makes
  // the count below meaningful instead of a race against the fetch.
  await page.waitForSelector(".row", { timeout: 5000 });
  check("服务端不要求 token 时不弹登录框", await page.locator(".login").count() === 0);
  check("直接渲染会话列表", await page.locator(".row").count() === 3);
  check("无 console error", errors.length === 0, errors.join(" | "));
  await context.close();
});

/* ---------- 3. new session from the list page ---------- */
await run("new session", async () => {
  const { context, page, state, errors } = await newPage(browser, {});
  await page.goto(`${base}/`);
  // The container exists before the list does: waiting on the rows is what makes
  // the count below meaningful instead of a race against the fetch.
  await page.waitForSelector(".row", { timeout: 5000 });

  // 两个入口：普通新会话，以及与 meta 的专用会话（每条消息自动 @meta）。
  checkEqual("列表页有新建与问 meta 两个入口", await page.locator(".new-toggle").count(), 2);

  await page.click(".new-toggle");

  await page.waitForURL(/\/s\/fs_created_from_ui$/, { timeout: 5000 });
  check("一次点击就进入新会话", page.url().endsWith("/s/fs_created_from_ui"));
  check("请求发到 /api/sessions", state.createdUrl.endsWith("/api/sessions"));
  checkEqual("不带第一句：先开会话再输入", JSON.stringify(state.created), "{}");

  // 右侧必须真的换成了聊天界面，而不是停在空白的列表页：空会话没有消息，
  // 只靠"页面上多了一行字"是看不出来的。
  await page.waitForSelector(".chat", { timeout: 5000 });
  check("右侧渲染出对话区", await page.locator(".chat").count() === 1);
  check("输入框就位", await page.locator(".composer-input").isVisible());
  check("光标已在输入框里", await page.evaluate(() =>
    document.activeElement && document.activeElement.classList.contains("composer-input")));
  checkEqual("新会话有标识", await page.locator(".badge-new").innerText(), "新会话");
  checkEqual("侧栏把新会话标为当前", await page.locator(".row.active").count(), 1);
  checkEqual("侧栏列出新会话", await page.locator('.row[href="/s/fs_created_from_ui"]').count(), 1);
  checkEqual("还没输入时列表显示未命名",
    (await page.locator('.row[data-id="fs_created_from_ui"] .title').innerText()).trim(), "(未命名)");

  // 已经在空会话里再点新建：仍然发一次 POST 创建新会话并进入它。
  const createdBefore = state.createdCount;
  await page.click(".new-toggle");
  const waitStart = Date.now();
  while (state.createdCount === createdBefore && Date.now() - waitStart < 5000) {
    await page.waitForTimeout(50);
  }
  await page.waitForURL(/\/s\/fs_created_from_ui$/, { timeout: 5000 });
  checkEqual("已在空会话时再点新建仍创建新会话", state.createdCount, createdBefore + 1);
  check("再次新建仍请求 /api/sessions", state.createdUrl.endsWith("/api/sessions"));
  checkEqual("再次新建仍不带第一句", JSON.stringify(state.created), "{}");
  check("再次新建后进入新会话页", page.url().endsWith("/s/fs_created_from_ui"));
  check("不再提示已在空会话里", await page.locator(".new-notice").isHidden());

  check("无 console error", errors.length === 0, errors.join(" | "));
  await context.close();
});

/* ---------- new session: the row lands in the same frame, the list settles it ---------- */
await run("new session: the row arrives before the list and the list keeps one row", async () => {
  // The list is still in flight when the create answers: the row has to be on
  // the rail at once, and the list that lands afterwards matches it by data-id
  // (server values win) instead of leaving a second row behind.
  const { context, page, state, errors } = await newPage(browser, { listDelayMs: 600 });
  await page.goto(`${base}/`);
  await page.waitForSelector(".new-toggle", { timeout: 5000 });
  await page.click(".new-toggle");
  await page.waitForURL(/\/s\/fs_created_from_ui$/, { timeout: 5000 });
  await page.waitForSelector('.side-rows .row[data-id="fs_created_from_ui"]', { timeout: 3000 });
  checkEqual("新建响应后侧栏立即出现新行", await page.locator('.row[data-id="fs_created_from_ui"]').count(), 1);

  // Wait for the list that was in flight: the row must never blank out while
  // the answer lands (an empty rows container would mean a rebuild swap).
  const dropped = await page.evaluate(() => new Promise((resolve) => {
    let dropped = 0;
    const start = performance.now();
    function tick() {
      if (!document.querySelector('.side-rows .row[data-id="fs_created_from_ui"]')) { dropped += 1; }
      if (performance.now() - start > 900) { resolve(dropped); return; }
      requestAnimationFrame(tick);
    }
    tick();
  }));
  checkEqual("列表到达过程没有空容器帧", dropped, 0);
  checkEqual("列表到达后同一会话只有一行", await page.locator('.row[data-id="fs_created_from_ui"]').count(), 1);
  checkEqual("列表未重拉成第二次新建", state.createdCount, 1);
  check("无 console error", errors.length === 0, errors.join(" | "));
  await context.close();
});

/* ---------- new session: a list that predates the create must not delete the row ---------- */
await run("new session: a stale list answer keeps the optimistic row and server values still win", async () => {
  // The server list is stale: it does not know the session created through the
  // UI. Reconciling such a list must keep the optimistic row (not treat the id
  // as a row the server dropped), and the row stays at one. Once the list does
  // carry the id, its server values replace the optimistic title/turns.
  const opts = {
    frozenListSnapshot: true,
    createdServerRow: {
      title: "服务端标题",
      turns: 3,
      tokens: 1200,
      updated_at: "2026-11-10T01:02:03Z",
    },
  };
  const { context, page, state, errors } = await newPage(browser, opts);
  await page.goto(`${base}/`);
  await page.waitForSelector('.side-rows .row[data-id="fs_single_agent"]', { timeout: 8000 });

  await page.click(".new-toggle");
  await page.waitForURL(/\/s\/fs_created_from_ui$/, { timeout: 5000 });
  await page.waitForSelector('.side-rows .row[data-id="fs_created_from_ui"]', { timeout: 3000 });
  checkEqual("新建响应后侧栏立即出现新行", await page.locator('.row[data-id="fs_created_from_ui"]').count(), 1);

  // A list answer that predates the create lands: the optimistic row stays.
  await page.evaluate(async () => {
    const sidebar = await import("/static/features/sidebar.js");
    sidebar.refreshSidebar();
  });
  await page.waitForTimeout(600);
  checkEqual("早于新建的列表响应不删掉乐观行", await page.locator('.row[data-id="fs_created_from_ui"]').count(), 1);
  checkEqual("服务端列表里原有的会话仍在", await page.locator('.side-rows .row[data-id="fs_single_agent"]').count(), 1);

  // The list now knows the session: server values replace the row.
  opts.frozenListSnapshot = false;
  await page.evaluate(async () => {
    const sidebar = await import("/static/features/sidebar.js");
    sidebar.refreshSidebar();
  });
  await page.waitForFunction(() => {
    const row = document.querySelector('.side-rows .row[data-id="fs_created_from_ui"]');
    return Boolean(row) && row.querySelector(".title").textContent === "服务端标题";
  }, { timeout: 8000 });
  const server = await page.evaluate(() => {
    const row = document.querySelector('.side-rows .row[data-id="fs_created_from_ui"]');
    return { title: row.querySelector(".title").textContent, meta: row.querySelector(".meta").firstChild.nodeValue };
  });
  checkEqual("列表到达后 title 用服务端值", server.title, "服务端标题");
  check("列表到达后 turns 用服务端值", server.meta.includes("3 轮"), server.meta);
  checkEqual("同一会话仍只有一行", await page.locator('.row[data-id="fs_created_from_ui"]').count(), 1);
  check("无 console error", errors.length === 0, errors.join(" | "));
  await context.close();
});

/* ---------- meta: asking meta always creates a fresh meta conversation ---------- */
await run("meta: 问 meta 总是新建 meta 会话", async () => {
  const { context, page, state, errors } = await newPage(browser, { metaSession: true });
  await page.goto(`${base}/`);
  await page.waitForSelector(".row", { timeout: 5000 });
  await page.locator(".new-toggle", { hasText: "问 meta" }).click();
  await page.waitForURL(/\/s\/fs_created_from_ui$/, { timeout: 5000 });
  check("已有 meta 会话时点问 meta 仍新建", state.createdCount >= 1);
  checkEqual("问 meta 新建仍带 source=meta", JSON.stringify(state.created), JSON.stringify({ source: "meta" }));
  check("点问 meta 进入新建的会话", page.url().endsWith("/s/fs_created_from_ui"));
  check("新建的 meta 会话被标记", await page.evaluate(() =>
    localStorage.getItem("heron.meta.session:fs_created_from_ui") === "1"));
  check("无 console error", errors.length === 0, errors.join(" | "));
  await context.close();
});

/* ---------- meta: a list still loading must not stop the button from creating ---------- */
await run("meta: 列表未返回时点问 meta 仍创建新会话", async () => {
  const { context, page, state, errors } = await newPage(browser, { metaSession: true, listDelayMs: 600 });
  await page.goto(`${base}/`);
  await page.waitForSelector(".new-toggle", { timeout: 5000 });
  await page.locator(".new-toggle", { hasText: "问 meta" }).click();
  await page.waitForURL(/\/s\/fs_created_from_ui$/, { timeout: 5000 });
  check("列表未返回时点问 meta 仍创建新会话", state.createdCount >= 1);
  checkEqual("列表未返回时新建仍带 source=meta", JSON.stringify(state.created), JSON.stringify({ source: "meta" }));
  check("列表未返回时进入新建的会话", page.url().endsWith("/s/fs_created_from_ui"));
  check("无 console error", errors.length === 0, errors.join(" | "));
  await context.close();
});

/* ---------- new session: the first input names the row at once ---------- */
await run("new session: the first input names the row", async () => {
  // The list is fetched once per page. A session created a moment ago has no
  // title yet, and the server only derives one from its first input, so the row
  // used to keep reading "(未命名)" until the page was reloaded.
  const { context, page, state, errors } = await newPage(browser, {});
  await page.goto(`${base}/`);
  await page.waitForSelector(".row", { timeout: 5000 });
  await page.click(".new-toggle");
  await page.waitForURL(/\/s\/fs_created_from_ui$/, { timeout: 5000 });
  await page.waitForSelector(".composer-input", { timeout: 5000 });

  const rowTitle = () => page.evaluate(() => {
    const row = document.querySelector('.row[data-id="fs_created_from_ui"] .title');
    return row ? row.textContent : null;
  });

  checkEqual("侧栏先是未命名", await rowTitle(), "(未命名)");
  const listRequests = state.listRequests;

  await page.fill(".composer-input", "左侧标题跟着第一句话");
  await page.press(".composer-input", "Enter");
  await page.waitForTimeout(300);

  checkEqual("发送后侧栏立刻换成第一句", await rowTitle(), "左侧标题跟着第一句话");
  checkEqual("不为此重拉列表", state.listRequests, listRequests);
  check("无 console error", errors.length === 0, errors.join(" | "));
  await context.close();
});

/* ---------- header counters follow the live stream ---------- */
await run("header: counters follow the stream, not just the record", async () => {
  // The four numbers come from the record snapshot. A turn that is still
  // running adds events the snapshot predates, and they used to sit still.
  streamServed = false;
  const { context, page, errors } = await newPage(browser, { stream: true });
  await page.goto(`${base}/s/fs_created_from_ui`);
  await page.waitForSelector(".composer-input", { timeout: 5000 });

  // The header only shows input/output now; 回合 and 工具 live in the card, which
  // is rebuilt each time it opens.
  const cardValue = async (label) => {
    const text = (await page.locator(".stats-pop").innerText()).replace(/\s+/g, " ");
    const match = text.match(new RegExp(label + "\\s+([0-9.,kmb%]+)"));
    return match ? match[1] : "";
  };
  const openCard = async () => {
    if (await page.locator(".stats-pop").isHidden()) { await page.locator(".stats-toggle").click(); }
  };
  await openCard();
  checkEqual("空会话从 0 开始", await cardValue("工具"), "0");
  await page.locator(".stats-toggle").click();

  await page.waitForSelector(".chat .cs-row", { timeout: 8000 });
  await page.waitForFunction(() =>
    document.querySelectorAll(".cs-state.run, .cs-running").length === 0, null, { timeout: 8000 });

  await openCard();
  check("回合计数跟着流增加", Number(await cardValue("回合")) > 0, await cardValue("回合"));
  check("工具计数跟着流增加", Number(await cardValue("工具")) > 0, await cardValue("工具"));
  check("无 console error", errors.length === 0, errors.join(" | "));
  await context.close();
});

/* ---------- 4. sidebar search ---------- */
await run("sidebar search", async () => {
  const { context, page, errors } = await newPage(browser, {});
  await page.goto(`${base}/`);
  await page.waitForSelector(".row", { timeout: 5000 });
  checkEqual("侧栏列出全部会话", await page.locator(".row:visible").count(), 3);

  await page.fill(".side-search", "multi");
  await page.waitForTimeout(150);
  checkEqual("搜索后只剩匹配项", await page.locator(".row:visible").count(), 1);

  await page.fill(".side-search", "");
  await page.waitForTimeout(150);
  checkEqual("清空搜索恢复全部", await page.locator(".row:visible").count(), 3);
  check("无 console error", errors.length === 0, errors.join(" | "));
  await context.close();
});

/* ---------- sidebar: archive ---------- */
await run("sidebar: archiving hides a session until it is restored", async () => {
  const { context, page, state, errors } = await newPage(browser, {});
  await page.goto(`${base}/`);
  await page.waitForSelector(".side-rows .row", { timeout: 5000 });

  const main = () => page.locator('.side-rows .row[data-id="fs_ask"]');
  checkEqual("归档前在主列表", await main().count(), 1);
  await main().hover();
  await main().locator(".row-archive").click();
  await page.waitForTimeout(300);

  checkEqual("归档请求带会话与目标状态",
    JSON.stringify(state.archiveCalls[0]),
    JSON.stringify({ session_id: "fs_ask", archived: true }));
  checkEqual("主列表不再显示它", await main().count(), 0);
  checkEqual("归档区计数", (await page.locator(".archive-count").innerText()).trim(), "1");
  check("归档区入口出现", await page.locator(".side-archive").isVisible());
  checkEqual("未展开归档区时不拉归档列表", state.archivedRequests, 0);

  await page.click(".archive-toggle");
  await page.waitForTimeout(150);
  checkEqual("展开时按需拉取归档会话", state.archivedRequests, 1);
  check("展开后能看到它", await page.locator('.archive-rows .row[data-id="fs_ask"]').isVisible());

  await page.locator('.archive-rows .row[data-id="fs_ask"] .row-archive').click();
  await page.waitForTimeout(300);
  checkEqual("恢复请求",
    JSON.stringify(state.archiveCalls[1]),
    JSON.stringify({ session_id: "fs_ask", archived: false }));
  checkEqual("回到主列表", await main().count(), 1);
  checkEqual("归档区重新收起", await page.locator(".side-archive").isVisible(), false);

  check("无 console error", errors.length === 0, errors.join(" | "));
  await context.close();
});

/* ---------- 4b. sidebar: layout, collapse, config entry ---------- */
await run("sidebar: layout, collapse, config", async () => {
  const { context, page, state, errors } = await newPage(browser, {});
  await page.goto(`${base}/`);
  await page.waitForSelector(".row", { timeout: 5000 });

  // The name is the anchor and owns a row; the two controls that act on the
  // list share the next one.
  checkEqual("品牌独占一行", await page.locator(".side-brand .side-title").count(), 1);
  checkEqual("新建与问 meta 都在操作行", await page.locator(".side-actions .new-toggle").count(), 2);
  checkEqual("搜索在操作行", await page.locator(".side-actions .side-search").count(), 1);
  // The row carries the label and, beside it, the build it was served from, so
  // the assertion is about the entry being there rather than about the row
  // ending after one word.
  const footText = await page.locator(".side-foot .side-foot-link").innerText();
  check("底部有配置入口", footText.includes("配置"), footText);

  // Two lines and a tooltip, not five lines per row.
  const title = page.locator(".row .title").first();
  checkEqual("标题最多两行", await title.evaluate((node) => getComputedStyle(node).webkitLineClamp), "2");
  check("标题带全文 tooltip", (await title.getAttribute("title")) !== null);

  // The collapse control lives outside the sidebar, so it survives the click
  // that hides the sidebar — it is the only way back.
  await page.waitForSelector(".side-toggle", { timeout: 3000 });
  await page.click(".side-toggle");
  checkEqual("收起后侧栏不显示", await page.locator(".sidebar").isVisible(), false);
  check("收起后按钮仍在", await page.locator(".side-toggle").isVisible());
  await page.click(".side-toggle");
  checkEqual("再点一次展开", await page.locator(".sidebar").isVisible(), true);
  checkEqual("收起状态被记住",
    await page.evaluate(() => localStorage.getItem("heron.sidebar.collapsed")), "0");

  await page.click(".side-foot-link");
  await page.waitForSelector(".config-card", { timeout: 5000 });
  const cards = await page.locator(".config-card h2").allInnerTexts();
  check("配置页给出运行与 Flow", cards.includes("运行") && cards.includes("Flow"), cards.join(" | "));
  // The rarely-read sections are folded rather than dropped: the fold's summary
  // names them, and one click has to bring them all back.
  check("主要配置在首屏",
    ["模型", "运行时限制", "权限", "工具"].every((name) => cards.includes(name)), cards.join(" | "));
  await page.click(".config-group > summary");
  const allCards = await page.locator(".config-card h2").allInnerTexts();
  check("折叠区覆盖其余设置段",
    ["日志", "Web", "知识", "环境变量", "配置文件"].every((name) => allCards.includes(name)),
    allCards.join(" | "));
  check("未配置的值标为默认", (await page.locator(".config-default").count()) >= 1);
  // The product name and a "back to the list" link were saying what the sidebar
  // already shows; the page's own title is the only heading left.
  checkEqual("配置页标题", await page.locator(".top h1").innerText(), "配置");
  checkEqual("配置页没有返回跳转", await page.locator(".top .crumb").count(), 0);
  const text = await page.locator(".config-view").innerText();
  check("工作目录只显示目录名", text.includes("workspace") && !text.includes("/path/to/workspace"), text.slice(0, 80));
  checkEqual("完整路径留在 tooltip",
    await page.locator(".config-path").first().getAttribute("title"), "/path/to/workspace");
  check("Flow 卡片把明细指向 Team 标签页", text.includes("team 数"), text.slice(0, 120));
  // The agent-to-model mapping lives in the Agent tab; repeating it here was the
  // duplicate the reader had to skip twice.
  checkEqual("模型卡片不重复 agent 列表", await page.locator(".config-model-row").count(), 0);

  // The catalog is what the provider offered, not what this deployment kept: the
  // registry list alone cannot explain a model that is missing from it.
  const gwFold = page.locator(".config-fold", { hasText: "gw —" });
  const discoveryText = await gwFold.innerText();
  check("模型卡片给出目录发现结果",
    discoveryText.includes("6 条") && discoveryText.includes("保留 1")
      && discoveryText.includes("不在 include") && discoveryText.includes("非对话模型"),
    discoveryText);
  await gwFold.click();
  const catalogRows = await page.locator(".config-catalog-row").allInnerTexts();
  check("目录里列出接口返回的每个模型",
    catalogRows.length === 7
      && catalogRows.join(" ").includes("no-tools")
      && catalogRows.join(" ").includes("不支持工具"),
    catalogRows.join(" | "));
  // A Responses-only model is usable: the engine speaks that protocol, so the
  // row must not carry the "unsupported" mark or sit behind 不可用.
  const responsesRow = page.locator(".config-catalog-row", { hasText: "responses-only" });
  check("只看 responses 的模型标为可用", await responsesRow.count() === 1,
    await responsesRow.count());
  check("responses 不再标不支持",
    !(await responsesRow.innerText()).includes("不支持"),
    await responsesRow.innerText());
  // A non-chat model is shown but marked: it is part of what the provider offers
  // and never becomes a profile, which is exactly what a reader has to be able to
  // tell apart from a model this deployment merely chose not to use.
  // The priced entry is behind the fold, so open it before reading.
  await page.locator(".config-catalog-skipped > summary").click();
  // The price is per million tokens; a tier and an unpublished price must not
  // read as the same thing.
  const pricedRow = await page.locator(".config-catalog-row", { hasText: "alt-image-model" }).innerText();
  check("目录行展示价格", pricedRow.includes("$0.15") && pricedRow.includes("$0.6"), pricedRow);
  check("缓存读取价一并展示", pricedRow.includes("缓存 $0.003"), pricedRow);
  const plainRow = await page.locator(".config-catalog-row", { hasText: "model-a" }).innerText();
  check("未公布价格不显示为 0", !plainRow.includes("价格"), plainRow);

  const imageRow = await page.locator(".config-catalog-row", { hasText: "gpt-image" }).innerText();
  check("非对话模型标出类型与原因",
    imageRow.includes("图片") && imageRow.includes("非对话模型"), imageRow);
  const chatRow = await page.locator(".config-catalog-row", { hasText: "model-a" }).innerText();
  check("对话模型标出可用", chatRow.includes("对话") && chatRow.includes("可用"), chatRow);
  checkEqual("不可用条目降级显示",
    await page.locator(".config-catalog-row-skip").count(), 3);
  // The unusable tail is folded, so the 76 usable rows are not buried under 40
  // that can never be registered.
  checkEqual("不可用条目单独折叠",
    await page.locator(".config-catalog-skipped").count(), 1);
  check("目录说明只注册对话模型",
    (await page.locator(".config-hint").first().innerText()).includes("chat-completions"),
    await page.locator(".config-hint").first().innerText());
  const brokenFold = page.locator(".config-fold", { hasText: "broken" });
  await brokenFold.click();
  check("请求失败时给出错误原文",
    (await brokenFold.innerText()).includes("HTTP 401"),
    await brokenFold.innerText());
  checkEqual("已注册模型默认收起",
    await page.locator(".config-fold").first().evaluate((node) => node.open), false);
  await page.locator(".config-fold", { hasText: "已注册模型" }).click();
  const profileRows = await page.locator(".config-model-item").allInnerTexts();
  check("模型卡片列出每个模型的设置",
    profileRows.length === 2
      && profileRows.join(" ").includes("200K")
      && profileRows.join(" ").includes("凭据已配置")
      && profileRows.join(" ").includes("凭据未配置"),
    profileRows.join(" | "));
  check("模型行给出端点与上限",
    (await page.locator(".config-model-item").first().getAttribute("title")).includes("api.example.com"),
    await page.locator(".config-model-item").first().getAttribute("title"));
  check("注册表标出目录发现的模型",
    (await page.locator(".config-model-item", { hasText: "model-b" }).innerText()).includes("目录发现"),
    await page.locator(".config-model-item", { hasText: "model-b" }).innerText());
  // The page shows what a reader can act on; credentials never leave the
  // process, so no fixture can put one on this page either.
  check("配置页不含凭据", !text.includes("api_key") && !text.includes("secret"), text.slice(0, 80));

  // Configuration is split by where it is declared. The Agent list is the only
  // place that answers "which model does this agent actually run", which is the
  // merged value, not the one in the file it was read from.
  const tabs = await page.locator(".config-tab").allInnerTexts();
  check("配置页按全局/team/agent/定时 分块",
    tabs.length === 4 && tabs[0].startsWith("全局") && tabs.some((tab) => tab.startsWith("定时")),
    tabs.join(" | "));

  await page.locator(".config-tab", { hasText: "Agent" }).click();
  await page.waitForSelector(".config-card h2:has-text('agent planner')", { timeout: 3000 });
  const agentCards = await page.locator(".config-card h2").allInnerTexts();
  check("agent Tab 列出全部 agent",
    agentCards.includes("agent planner") && agentCards.includes("agent fixer"), agentCards.join(" | "));
  const agentText = await page.locator(".config-panel").innerText();
  check("agent 列表给出实际模型与来源",
    agentText.includes("model-a") && agentText.includes("settings.agents.fixer"), agentText.slice(0, 120));
  checkEqual("详情默认收起",
    await page.locator(".config-fold").first().evaluate((node) => node.open), false);
  checkEqual("agent 卡片没有第二个保存按钮", await page.locator("[data-agent-save]").count(), 0);
  const plannerCard = await page.locator(".config-card", { hasText: "agent planner" }).innerText();
  check("未被覆盖时不显示来源行", !plannerCard.includes("来源"), plannerCard.slice(0, 140));
  const fixerCard = await page.locator(".config-card", { hasText: "agent fixer" }).innerText();
  check("被覆盖时标出来源",
    fixerCard.includes("来源") && fixerCard.includes("settings.agents.fixer"), fixerCard.slice(0, 140));

  // The tail of a truncated list opens in place: three of eleven names still
  // hides the one being looked for.
  const tail = page.locator(".config-more-names").first();
  const tailBefore = await page.locator(".config-name-summary").first().innerText();
  await tail.click();
  const tailAfter = await page.locator(".config-name-summary").first().innerText();
  check("名字列表可以就地展开", tailAfter.length > tailBefore.length && !tailAfter.includes("+"),
    tailBefore + " -> " + tailAfter);

  // The model is editable where it is listed: switch it, save, and the change
  // must travel to the definition endpoint rather than to settings.json.
  await page.click('[data-config-action="edit"]');
  await page.waitForSelector('.combo [data-agent-model="planner"]', { state: "attached", timeout: 3000 });
  // The picker separates written models from discovered ones: the two arrive by
  // different routes and only one of them can vanish when the provider changes.
  await page.locator('.combo:has([data-agent-model="planner"]) .combo-trigger').click();
  const groups = await page
    .locator('.combo:has([data-agent-model="planner"]) .combo-group')
    .evaluateAll((nodes) => nodes.map((node) => node.textContent));
  check("模型下拉按来源分组",
    groups.length === 2 && groups.join(" ").includes("目录发现"), JSON.stringify(groups));
  await page.keyboard.press("Escape");
  // Which levels exist is a property of the model: the picker follows the model
  // rather than offering a fixed set, and a model that cannot reason says so.
  const effortValues = await page
    .locator('[data-agent-effort="planner"] option')
    .evaluateAll((nodes) => nodes.map((node) => node.value));
  check("档位来自模型声明的能力",
    JSON.stringify(effortValues) === JSON.stringify(["", "low", "medium", "high"]),
    JSON.stringify(effortValues));
  await page.selectOption('[data-agent-effort="planner"]', "high");

  await pickModel(page, '[data-agent-model="planner"]', "model-b");
  const unsupported = await page.locator('.config-card:has-text("agent planner") .effort-hint').innerText();
  check("不支持思考的模型给出说明", unsupported.includes("不支持思考"), unsupported);

  await pickModel(page, '[data-agent-model="planner"]', "model-a");
  await page.selectOption('[data-agent-effort="planner"]', "high");
  await page.click('[data-config-action="save"]');
  await page.waitForFunction(() => !document.querySelector('[data-config-action="save"]'), { timeout: 5000 });
  checkEqual("agent 模型改动写到定义接口", state.agentModelUpdates.length, 1);
  checkEqual("提交的是该 agent、新模型与思考档位",
    JSON.stringify(state.agentModelUpdates[0]),
    JSON.stringify({ agent: "planner", model: "model-a", reasoning: "high" }));
  // A model switch on its own must not carry an effort: the file keeps what it
  // said, which is what the empty value means on this page.
  checkEqual("跟随文件时不提交 reasoning", state.agentModelUpdates.length, 1);

  await page.locator(".config-tab", { hasText: "Team" }).click();
  // Switching with an unsaved edit asks first, in the page's own dialog.
  await page.waitForSelector(".confirm-card", { timeout: 1000 })
    .then(() => page.locator(".confirm-ok").click())
    .catch(() => {});
  await page.waitForSelector(".config-card h2:has-text('team desk')", { timeout: 3000 });
  const teamText = await page.locator(".config-panel").innerText();
  check("team Tab 列出 team 与其 Flow 绑定",
    teamText.includes("desk") && teamText.includes("isolated"), teamText.slice(0, 120));
  checkEqual("team Tab 不提供无效的编辑按钮",
    await page.locator('[data-config-action="edit"]').count(), 0);
  check("team Tab 说明只读",
    (await page.locator(".config-bar").innerText()).includes("暂不支持"), await page.locator(".config-bar").innerText());

  await page.locator(".config-tab", { hasText: "全局" }).click();
  await page.waitForSelector(".config-card h2:has-text('运行时限制')", { timeout: 3000 });
  // A draft started in one tab has to stay savable from a tab that has nothing of
  // its own to edit, otherwise switching tabs after an edit strands the work.
  await page.click('[data-config-action="edit"]');
  await page.waitForSelector('[data-path="runtime.max_agent_rounds"]', { timeout: 3000 });
  await page.fill('[data-path="runtime.max_agent_rounds"]', "77");
  await page.locator(".config-tab", { hasText: "Team" }).click();
  // The page asks in its own dialog before carrying a draft across tabs.
  await page.waitForSelector(".confirm-card", { timeout: 3000 });
  await page.locator(".confirm-ok").click();
  checkEqual("编辑态切到 Team 仍有保存入口", await page.locator('[data-config-action="save"]').count(), 1);
  check("Team 说明为何处于编辑态",
    (await page.locator(".config-hint").first().innerText()).includes("只读"),
    await page.locator(".config-hint").first().innerText());
  await page.click('[data-config-action="cancel"]');
  // Cancelling leaves the reader on the tab they were on; the next block expects
  // the global one.
  await page.locator(".config-tab", { hasText: "全局" }).click();
  await page.waitForSelector('[data-config-action="edit"]', { timeout: 3000 });

  // A tab switch rebuilds the panel: with an unsaved change it has to ask, and
  // dismissing the question has to leave the reader where the change is.
  await page.click('[data-config-action="edit"]');
  await page.waitForSelector('[data-path="runtime.max_agent_rounds"]', { timeout: 3000 });
  await page.fill('[data-path="runtime.max_agent_rounds"]', "99");
  await page.locator(".config-tab", { hasText: "Agent" }).click();
  await page.waitForSelector(".confirm-card", { timeout: 3000 });
  const prompted = (await page.locator(".confirm-title").innerText()) + " " +
    (await page.locator(".confirm-body").innerText());
  check("未保存时切标签页会提示", prompted.includes("未保存"), prompted);
  await page.locator(".confirm-cancel").click();
  checkEqual("取消后停在原标签页", await page.locator(".config-tab.active").innerText(), "全局");
  await page.click('[data-config-action="cancel"]');

  // Editing lands through PATCH, and only what changed travels: two readers
  // editing different fields must not overwrite each other.
  // A tool's model picker appears only when the tool is enabled: someone who never
  // turns on image generation should not be asked to pick an image model.
  const toolsCard = await page
    .locator(".config-card")
    .filter({ has: page.locator('h2:text-is("工具模型")') })
    .innerText();
  check("启用的工具给出模型选择", toolsCard.includes("图片模型") && toolsCard.includes("判定模型"), toolsCard);
  await page.click('[data-config-action="edit"]');
  await page.waitForSelector('[data-tool-model="image"]', { timeout: 3000 });
  const imageOptions = await page
    .locator('[data-tool-model="image"] option')
    .evaluateAll((nodes) => nodes.map((node) => node.value));
  check("图片模型选项来自目录", imageOptions.includes("gpt-image") && imageOptions.includes("alt-image-model"),
    JSON.stringify(imageOptions));
  checkEqual("判定模型默认自动",
    await page.locator('[data-tool-model="judge"]').inputValue(), "");
  await page.selectOption('[data-tool-model="image"]', "alt-image-model");
  await page.click('[data-config-action="cancel"]');

  await page.click('[data-config-action="edit"]');
  await page.waitForSelector('[data-path="runtime.max_agent_rounds"]', { timeout: 3000 });
  checkEqual("权限在编辑态用枚举选择", await page.locator(".config-select").count(), 5);
  checkEqual("权限模式默认标准", await page.locator('[data-path="permission_mode"]').inputValue(), "default");
  await page.selectOption('[data-path="permission_mode"]', "bypass");
  checkEqual("工具预算在编辑态可改", await page.locator('[data-path="tools.repl.max_steps"]').count(), 1);
  await pickModel(page, '[data-default-model]', "model-b");
  await page.fill('[data-path="runtime.max_agent_rounds"]', "30");
  await page.click('[data-config-action="save"]');
  await page.waitForFunction(() => {
    const notice = document.querySelector(".config-notice");
    // The notice names the files that changed, so it says 已更新 rather than
    // 已保存 as soon as a definition file is involved.
    return Boolean(notice) && /已保存|已更新/.test(notice.textContent);
  }, null, { timeout: 5000 });
  const notice = await page.locator(".config-notice").innerText();
  check("保存后提示重启生效", notice.includes("重启"), notice);
  checkEqual("PATCH 只带改动的字段",
    JSON.stringify(state.configPatch && state.configPatch.runtime),
    JSON.stringify({ max_agent_rounds: 30 }));
  checkEqual("权限模式改动进 PATCH", state.configPatch && state.configPatch.permission_mode, "bypass");
  check("PATCH 不带没动的段", !(state.configPatch && state.configPatch.logging),
    JSON.stringify(state.configPatch));
  checkEqual("保存后退出编辑态", await page.locator("[data-path]").count(), 0);
  // The default model lives in models.json, not settings.json, so it travels on
  // its own endpoint and reports that a restart is needed.
  checkEqual("默认模型改动写到 models.json 接口", state.defaultModelUpdates.length, 1);
  checkEqual("提交的是选中的模型",
    JSON.stringify(state.defaultModelUpdates[0]), JSON.stringify({ model: "model-b" }));
  check("默认模型改动提示重启", notice.includes("重启"), notice);

  // An opt-in tool's model is a settings field, not a definition edit: the PATCH
  // has to carry tools.<name>.model for the server to accept it.
  await page.click('[data-config-action="edit"]');
  await page.waitForSelector('[data-tool-model="image"]', { timeout: 3000 });
  await page.selectOption('[data-tool-model="image"]', "alt-image-model");
  await page.click('[data-config-action="save"]');
  await page.waitForFunction(() => document.querySelectorAll("[data-path]").length === 0, null, { timeout: 5000 });
  checkEqual("工具模型改动写进 PATCH",
    JSON.stringify(state.configPatch && state.configPatch.tools),
    JSON.stringify({ image: { model: "alt-image-model" } }));

  check("无 console error", errors.length === 0, errors.join(" | "));
  await context.close();
});

/* ---------- 5. single-agent record ---------- */
await run("record: single agent", async () => {
  const { context, page, errors } = await newPage(browser, {});
  await page.goto(`${base}/s/fs_single_agent`);
  await page.waitForSelector(".chat .cs-node", { state: "attached", timeout: 5000 });
  await openTimeline(page);

  // The heading is the question that opened the conversation, one line, with
  // the rest in the tooltip. The product name, the session id and a second link
  // back to the list all used to sit here; the sidebar already does all three.
  checkEqual("会话标题取首条 prompt", await page.locator(".top h1").innerText(), "看看当前目录");
  checkEqual("标题单行截断",
    await page.locator(".top h1").evaluate((node) => getComputedStyle(node).textOverflow), "ellipsis");
  check("标题带全文 tooltip",
    (await page.locator(".top h1").getAttribute("title")) === "看看当前目录");
  checkEqual("顶部只剩标题", await page.locator(".top .crumb").count(), 0);

  const who = (await page.locator(".msg:not(.delivery) .who").allTextContents()).map(speakerOf);
  // One Team in this conversation: the name is not repeated on every message.
  checkEqual("消息发送者", who.join("|"), "你|coordinator|答复");

  const body = page.locator(".msg.from-agent .body").first();
  const bodyText = await body.innerText();
  check("正文是可读答复", bodyText.includes(".agents"), bodyText.slice(0, 40));
  check("正文不含信封字段", !bodyText.includes("intent_hint") && !bodyText.includes('"reply"'), bodyText.slice(0, 40));

  // The terminal event carries more than a reply: messages a Team sent the user
  // (deliveries), where the answer came from (contributors), and how the turn
  // ended (stop_reason / awaiting).
  checkEqual("投递消息渲染成用户消息", await page.locator(".chat .delivery").count(), 1);
  check("投递消息标出 team", (await page.locator(".chat .delivery").innerText()).includes("default"));
  /* One contributor is the Team that already signed the message above: a fold
     opening onto that single name was the repetition being removed. */
  checkEqual("单个来源不再单独折叠", await page.locator(".turn-contributors").count(), 0);
  checkEqual("正常结束不显示结束行", await page.locator(".turn-outcome").count(), 0);

  checkEqual("markdown 粗体", await body.locator("strong").count(), 1);  checkEqual("markdown 列表项", await body.locator("li").count(), 2);
  checkEqual("markdown 代码块", await body.locator(".code-block").count(), 1);
  checkEqual("代码块语言", await body.locator(".code-lang").first().innerText(), "bash");
  check("代码块内容完整", (await body.locator(".code-block code").first().textContent()).includes("ls -la"));
  checkEqual("代码块带复制按钮", await body.locator(".code-copy").count(), 1);
  checkEqual("markdown 表格", await body.locator(".md-table").count(), 1);
  checkEqual("表格单元格数", await body.locator(".md-table td").count(), 2);
  checkEqual("每条回复都有复制按钮", await page.locator(".msg.from-agent .copy-msg").count(), 2);
  checkEqual("用户消息回放附件", await page.locator(".msg.from-user .chip").count(), 1);
  check("附件显示文件名", (await page.locator(".msg.from-user .chip-name").first().innerText()).includes("note.txt"));

  const raw = page.locator("details.raw-reply");
  checkEqual("原始输出折叠数量", await raw.count(), 1);
  check("原始输出默认收起", (await raw.first().evaluate((node) => node.open)) === false);
  // textContent, not innerText: a collapsed <details> reports no innerText,
  // which would make this pass no matter what the pre actually holds.
  check("原始输出含信封内容", (await raw.first().locator("pre").textContent()).includes("intent_hint"));

  checkEqual("每条消息都有时间戳", await page.locator(".msg .when").count(), 3);
  /* The per-message duration repeated the turn's own total on a one-agent turn;
     the closing line still carries it. */
  checkEqual("单条消息不再重复耗时", await page.locator(".msg .took").count(), 0);
  check("块头写出总耗时", (await page.locator(".ut-meta").innerText()).includes("23.0s"),
    await page.locator(".ut-meta").innerText());
  check("侧栏在记录页仍然可见", await page.locator(".sidebar").isVisible());
  checkEqual("侧栏高亮当前会话", await page.locator(".row.active").count(), 1);
  check("高亮的是当前会话",
    (await page.locator(".row.active").getAttribute("href")).includes("fs_single_agent"));
  // The numbers alone: the unit is in the label above them, and "12k / 244 tok"
  // was longer than the row it sat in.
  check("回合末尾显示模型与用量",
    /12k \/ 244/.test(await page.locator(".turn-usage").first().innerText()),
    await page.locator(".turn-usage").first().innerText());

  checkEqual("工具行数量", await page.locator(".tool").count(), 1);
  checkEqual("单个工具也折叠成组", await page.locator(".tool-group").count(), 1);
  const toolState = (await page.locator(".tool .state").first().textContent()).trim();
  check("工具状态", toolState.startsWith("成功"), toolState);
  check("工具输出已填入", (await page.locator(".tool pre.out").first().textContent()).includes("drwxr-xr-x"));
  checkEqual("工具摘要显示命令而非 JSON", (await page.locator(".tool .arg").first().textContent()).trim(), "ls -la");
  check("命令以代码块展示",
    (await page.locator(".tool .tool-args .code-block code").first().textContent()).includes("ls -la"));
  checkEqual("命令块标出语言", (await page.locator(".tool .tool-args .code-lang").first().textContent()).trim(), "bash");
  checkEqual("输出带复制按钮", await page.locator(".tool .tool-copy").count(), 1);

  checkEqual("答复块只有一份", await page.locator(".ut-answer").count(), 1);
  check("无 console error", errors.length === 0, errors.join(" | "));
  await context.close();
});

/* ---------- one question, one block, a tree of Teams ---------- */
/* ---------- one question, one block, one row per call ---------- */
await run("record: one question is one block of calls", async () => {
  // A question is answered by a sequence of calls. The block lists them in
  // order, opens the last one, and keeps the answer at the bottom.
  const { context, page, errors } = await newPage(browser, {});
  await page.goto(`${base}/s/fs_team_tree`);
  await page.waitForSelector(".user-turn", { timeout: 5000 });

  checkEqual("一个提问一个块", await page.locator(".chat .user-turn").count(), 1);
  checkEqual("每次调用一行", await page.locator(".chat .cs-row").count(), 6);
  const names = await page.locator(".chat .cs-name").allTextContents();
  checkEqual("同一个 team-agent 的多次出现带序号", names.join("|"),
    "lead-lead #1|worker-writer #1|lead-lead #2|lead-lead #3|verify-checker #1|coder-checker #1");

  // With the answer on the page every call is folded: the rows are something to
  // open, not something to scroll past on the way to the conclusion.
  checkEqual("有答复时调用行全部收起", await page.locator(".chat .cs-node[open]").count(), 0);

  // A tool that failed carries its own reason inside the call's body.
  await page.locator('.cs-node[data-call="tt_c1:checker"] > summary').click();
  const coder = page.locator('.cs-node[data-call="tt_c1:checker"]');
  await coder.locator(".cs-body .tool").first().waitFor({ state: "attached", timeout: 5000 });
  check("失败的工具在组头计数",
    (await coder.locator(".cs-body .tool-group > summary").first().textContent()).includes("1 失败"),
    await coder.locator(".cs-body .tool-group > summary").first().textContent());
  check("失败的工具写出原因",
    (await coder.locator(".cs-body .tool pre.out").first().textContent()).includes("exit 1"),
    await coder.locator(".cs-body .tool pre.out").first().textContent());

  // Opening a call shows that call's thinking, tools and result.
  await page.locator('.cs-node[data-call$="writer"] > summary').click();
  const worker = page.locator('.cs-node[data-call$="writer"]');
  await worker.locator(".cs-body .tool-group").first().waitFor({ state: "attached", timeout: 5000 });
  check("调用体里是这一次的工具",
    (await worker.locator(".cs-body .tool-group > summary").first().textContent()).includes("Bash ×2"),
    await worker.locator(".cs-body .tool-group > summary").first().textContent());
  check("调用体里带这一次说的话",
    (await worker.locator(".cs-body").innerText()).includes("查到三条提交"),
    (await worker.locator(".cs-body").innerText()).slice(0, 80));

  // The verdict a report carries travels with the call that produced it.
  await page.locator('.cs-node[data-call="tt_v1:checker"] > summary').click();
  const verify = page.locator('.cs-node[data-call="tt_v1:checker"]');
  await verify.locator(".cs-body").waitFor({ state: "attached", timeout: 5000 });
  check("产物与结论写在调用体上",
    (await verify.locator(".cs-products").innerText()).includes("confirmed") &&
    (await verify.locator(".cs-products").innerText()).includes("不阻塞"),
    await verify.locator(".cs-products").innerText());

  // Hand-offs stay a folded line; the answer is the block's conclusion.
  checkEqual("受理与中间结论进进度", await page.locator(".ut-progress-list li").count(), 3);
  checkEqual("重复投递留一行痕迹", await page.locator(".ut-dropped").count(), 1);
  checkEqual("答复只出现一次", await page.locator(".ut-answer").count(), 1);
  check("答复是最后收口的结论",
    (await page.locator(".ut-answer").innerText()).includes("检查通过"),
    await page.locator(".ut-answer").innerText());

  check("无 console error", errors.length === 0, errors.join(" | "));
  await context.close();
});

/* ---------- a folded question still shows its calls ---------- */
await run("record: a folded question draws its calls and loads a body on demand", async () => {
  // The record arrived folded: the question, the answer and one summary per
  // call. The rows are drawn from that summary; opening a call fetches the
  // question's events once, and no row asks twice.
  const { context, page, state, errors } = await newPage(browser, {});
  await page.goto(`${base}/s/fs_team_tree_folded`);
  await page.waitForSelector(".cs-row", { timeout: 5000 });

  checkEqual("折叠页也有调用流", await page.locator(".cs-row").count(), 6);
  check("行上有工具数与结论",
    (await page.locator(".cs-row").nth(1).innerText()).includes("查到三条提交"),
    await page.locator(".cs-row").nth(1).innerText());

  // Nothing is fetched until a call is opened, and then only once for the whole
  // question: every row shares the same events.
  await page.waitForTimeout(400);
  checkEqual("没有点开时不取事件", state.turnEventRequests.length, 0);

  await page.locator('.cs-node[data-call$="writer"] > summary').click();
  const worker = page.locator('.cs-node[data-call$="writer"]');
  await worker.locator(".cs-body .tool-group").first().waitFor({ state: "attached", timeout: 5000 });
  checkEqual("点开调用体才取一次事件", state.turnEventRequests.length, 1);
  check("按需取回后画出这一次的工具",
    (await worker.locator(".cs-body .tool-group > summary").first().textContent()).includes("Bash ×2"),
    await worker.locator(".cs-body .tool-group > summary").first().textContent());

  await page.locator('.cs-node[data-call="tt_v1:checker"] > summary').click();
  await page.waitForTimeout(300);
  checkEqual("同提问的第二个调用不再请求", state.turnEventRequests.length, 1);

  // The timeline reads calls when the events were folded away: without them it
  // drew only the "never reached" list and made a whole session look idle.
  await page.click('.seg button[data-mode="waterfall"]');
  await page.waitForSelector(".wf-row", { timeout: 3000 });
  const wfLabels = await page.locator(".wf-row .wf-label").allTextContents();
  check("折叠页的时序用调用摘要画出 team 与 call",
    wfLabels.some((label) => label.startsWith("team ")) && wfLabels.some((label) => label.includes(" / ")),
    wfLabels.slice(0, 6).join(" | "));
  const wfTimes = await page.locator(".wf-row .wf-time").allTextContents();
  check("时序条带带真实时长或运行中",
    wfTimes.every((text) => text === "运行中" || text === "—" || text === "未参与" || /\d/.test(text)),
    wfTimes.join(" | "));
  check("参与过的 team 不再列进未参与",
    !(await page.locator(".wf-missing .wf-label").allTextContents()).some((label) => label === "team worker"),
    (await page.locator(".wf-missing .wf-label").allTextContents()).slice(0, 6).join(" | "));

  check("无 console error", errors.length === 0, errors.join(" | "));
  await context.close();
});

/* ---------- a block whose calls are all over, with no answer yet ---------- */
await run("record: finished calls stay folded when the block has no answer", async () => {
  // The turn ended with a hand-off and every call is done, but the answer has
  // not landed yet. The rows are something to open, not something to scroll
  // past: none of them holds its body open on its own.
  const { context, page, errors } = await newPage(browser, {});
  await page.goto(`${base}/s/fs_no_answer_done`);
  await page.waitForSelector(".chat .cs-node", { state: "attached", timeout: 5000 });

  checkEqual("没有答复时已完成的调用行也收起", await page.locator(".chat .cs-node[open]").count(), 0);
  await page.locator(".chat .cs-node > summary").first().click();
  await page.waitForSelector(".chat .cs-node[open]", { timeout: 5000 });
  checkEqual("点开后仍能看这一行的过程", await page.locator(".chat .cs-node[open]").count(), 1);
  check("无 console error", errors.length === 0, errors.join(" | "));
  await context.close();
});

/* ---------- 5b. record: one request holds the newest page ---------- */
await run("record: one request holds the newest page", async () => {
  const { context, page, state, errors } = await newPage(browser, {});
  await page.goto(`${base}/s/fs_paged`);
  await page.waitForSelector(".chat .cs-node", { timeout: 5000 });
  await openTimeline(page);

  checkEqual("只发一次记录请求", state.recordRequests.length, 1);
  check("请求按回合取页", state.recordRequests[0].includes("limit_turns="),
    state.recordRequests.join(" | "));
  checkEqual("答复块只有一份", await page.locator(".ut-answer").count(), 1);
  check("工具输出仍在",
    (await page.locator(".tool pre.out").first().textContent()).includes("drwxr-xr-x"));
  check("无 console error", errors.length === 0, errors.join(" | "));
  await context.close();
});

/* ---------- 5b2. a conversation longer than one history page ---------- */
await run("record: older turns load on demand, not all at once", async () => {
  const { context, page, state, errors } = await newPage(browser, {});
  await page.goto(`${base}/s/fs_long`, { waitUntil: "domcontentloaded" });

  // The record answer is delayed by 900ms, so the loading state is observable in
  // the window between the click and the conversation arriving. It is a line at
  // the top now, not a skeleton: swapping the whole pane made every switch blink.
  await page.waitForSelector("#app.record-loading", { timeout: 2000 });
  checkEqual("打开会话时给出加载线", await page.locator("#app.record-loading").count(), 1);
  checkEqual("不再用骨架顶替整页", await page.locator(".rec-loading").count(), 0);
  await page.waitForSelector(".chat .cs-node", { state: "attached", timeout: 8000 });
  checkEqual("内容到达后撤掉加载线", await page.locator("#app.record-loading").count(), 0);
  checkEqual("第一页只渲染 10 个回合", await page.locator(".chat .cs-node").count(), 10);
  checkEqual("没有加载更早的按钮块", await page.locator(".load-older").count(), 0);

  const pane = page.locator("#record-body");
  // Scrolling back to the top fetches the next page on its own; there is no
  // button or status block for it.
  await pane.evaluate((node) => { node.scrollTop = node.scrollHeight; node.dispatchEvent(new Event("scroll")); });
  await pane.evaluate((node) => { node.scrollTop = 0; node.dispatchEvent(new Event("scroll")); });
  // A reader who keeps tugging at the top must not start a second request.
  await pane.evaluate((node) => {
    node.scrollTop = 0;
    node.dispatchEvent(new Event("scroll"));
    node.dispatchEvent(new Event("scroll"));
  });
  await page.waitForFunction(
    () => document.querySelectorAll(".chat .cs-node").length > 10, null, { timeout: 8000 });
  checkEqual("滚到顶部自动加载一页", await page.locator(".chat .cs-node").count(), 20);
  checkEqual("加载中不重复请求更早一页",
    state.recordRequests.filter((query) => query.includes("before=")).length, 1);
  checkEqual("加载时也不出现加载更早的块", await page.locator(".load-older").count(), 0);

  for (let step = 0; step < 6; step += 1) {
    const loaded = await page.locator(".chat .cs-node").count();
    if (loaded >= 60) { break; }
    await pane.evaluate((node) => { node.scrollTop = node.scrollHeight; node.dispatchEvent(new Event("scroll")); });
    await pane.evaluate((node) => { node.scrollTop = 0; node.dispatchEvent(new Event("scroll")); });
    await page.waitForFunction(
      (expected) => document.querySelectorAll(".chat .cs-node").length > expected,
      loaded, { timeout: 8000 });
  }
  const loadedTurns = await page.locator(".chat .cs-node").count();
  check("反复滚到顶部补上剩余回合", loadedTurns === 60,
    `loaded=${loadedTurns} requests=${state.recordRequests.join(" | ")}`);
  checkEqual("补完后也没有加载更早的块", await page.locator(".load-older").count(), 0);
  const scrolled = await pane.evaluate((node) => node.scrollTop);
  check("插入更早内容后视口不跳回顶部", scrolled > 0, String(scrolled));
  check("无 console error", errors.length === 0, errors.join(" | "));
  await context.close();
});

/* ---------- 5b3. record: a tab switch keeps the walked-back turns ---------- */
await run("record: a tab switch keeps the turns loaded above it", async () => {
  const { context, page, errors } = await newPage(browser, {});
  await page.goto(`${base}/s/fs_long`);
  await page.waitForSelector(".chat .cs-node", { state: "attached", timeout: 8000 });

  const pane = page.locator("#record-body");
  await pane.evaluate((node) => { node.scrollTop = node.scrollHeight; node.dispatchEvent(new Event("scroll")); });
  await pane.evaluate((node) => { node.scrollTop = 0; node.dispatchEvent(new Event("scroll")); });
  await page.waitForFunction(() => document.querySelectorAll(".chat .cs-node").length > 10, null,
    { timeout: 8000 });
  const walkedBack = await page.locator(".chat .cs-node").count();

  // Switching views re-reads the session, which answers with the newest page
  // only. The turns loaded above it must survive that replacement.
  await page.click('.seg button[data-mode="raw"]');
  await page.click('.seg button[data-mode="chat"]');
  await page.waitForSelector(".chat .cs-node", { state: "attached", timeout: 8000 });
  await page.waitForTimeout(1400);
  const afterRefresh = await page.locator(".chat .cs-node").count();
  check("刷新后仍保留已上拉的回合", afterRefresh >= walkedBack,
    `walkedBack=${walkedBack} after=${afterRefresh}`);
  check("无 console error", errors.length === 0, errors.join(" | "));
  await context.close();
});

/* ---------- 5b3b. record: coming back lands where the reader left ---------- */
await run("record: switching back restores the reader's place", async () => {
  const { context, page, state, errors } = await newPage(browser, {});
  await page.goto(`${base}/s/fs_long`);
  await page.waitForSelector(".chat .cs-node", { state: "attached", timeout: 8000 });

  const pane = page.locator("#record-body");
  // Loading an older page is what the assertion below needs: more than one page
  // on screen is what makes "restored" and "reloaded" distinguishable.
  await pane.evaluate((node) => { node.scrollTop = node.scrollHeight; node.dispatchEvent(new Event("scroll")); });
  await pane.evaluate((node) => { node.scrollTop = 0; node.dispatchEvent(new Event("scroll")); });
  await page.waitForFunction(() => document.querySelectorAll(".chat .cs-node").length > 10, null,
    { timeout: 8000 });
  const walkedBack = await page.locator(".chat .cs-node").count();

  // A place in the middle: sitting at the bottom means "follow the conversation",
  // which is a different branch and would make this check pass for the wrong reason.
  await pane.evaluate((node) => { node.scrollTop = Math.floor(node.scrollHeight / 3); });
  const before = await pane.evaluate((node) => node.scrollTop);
  // The turn at the top of the transcript is the one a re-read from the server
  // cannot bring back: the newest page holds ten turns and this one is older.
  // Counting alone would not prove it — a rebuild could reach the same total
  // by other means.
  const oldestBefore = await page.evaluate(() => {
    const node = document.querySelector(".chat .cs-node");
    return node ? node.getAttribute("data-call") : "";
  });

  // Site navigation, not page.goto: a full load starts from memory again and is
  // the case the reload check below covers. Coming back is history.back() because
  // this long conversation has no row in the fixture's session list — only a
  // record — so it cannot be clicked from the sidebar.
  await page.click('a.row[href="/s/fs_single_agent"]');
  await page.waitForSelector(".chat .cs-node", { state: "attached", timeout: 8000 });
  await page.goBack();
  await page.waitForSelector(".chat .cs-node", { state: "attached", timeout: 8000 });
  await page.waitForTimeout(600);

  const afterTurns = await page.locator(".chat .cs-node").count();
  const afterIDs = await page.evaluate(() =>
    Array.from(document.querySelectorAll(".chat .cs-node")).map((n) => n.getAttribute("data-call")));
  check("切回后仍保留上拉的回合", afterTurns >= walkedBack,
    `walkedBack=${walkedBack} after=${afterTurns}`);
  check("切回后最旧的那一轮还在", Boolean(oldestBefore) && afterIDs.includes(oldestBefore),
    `oldest=${oldestBefore} first=${afterIDs[0] || ""}`);
  const after = await pane.evaluate((node) => node.scrollTop);
  check("切回后回到原来的滚动位置", Math.abs(after - before) < 80,
    `before=${before} after=${after}`);
  // Coming back asks for what was appended, not for the conversation: the
  // record is already on screen, and re-downloading it is the cost this path
  // exists to remove.
  check("切回只补新增事件", state.recordRequests.some((query) => query.includes("after_seq=")),
    state.recordRequests.join(" | "));

  // A reload is the reader asking for the current state, not for their place in it.
  await page.reload();
  await page.waitForSelector(".chat .cs-node", { state: "attached", timeout: 8000 });
  await page.waitForTimeout(600);
  const afterReload = await page.locator(".chat .cs-node").count();
  check("刷新后回到最新一页", afterReload < walkedBack,
    `walkedBack=${walkedBack} afterReload=${afterReload}`);

  check("无 console error", errors.length === 0, errors.join(" | "));
  await context.close();
});

/* ---------- 5b3c. record: a tab switch keeps the reader's place ---------- */
await run("record: switching tabs returns to the transcript's place", async () => {
  const { context, page, state, errors } = await newPage(browser, {});
  await page.goto(`${base}/s/fs_long`);
  await page.waitForSelector(".chat .cs-node", { state: "attached", timeout: 8000 });
  await page.waitForTimeout(600);

  const pane = page.locator("#record-body");
  // A place in the middle: sitting at the bottom is the follow branch checked
  // separately below.
  await pane.evaluate((node) => { node.scrollTop = Math.floor(node.scrollHeight / 2); });
  await page.waitForTimeout(150);
  const before = await pane.evaluate((node) => node.scrollTop);

  await page.click('.seg button[data-mode="raw"]');
  await page.waitForSelector(".raw-view tbody tr", { timeout: 8000 });
  await page.click('.seg button[data-mode="chat"]');
  await page.waitForSelector(".chat .cs-node", { state: "attached", timeout: 8000 });
  // The tab switch also re-reads the session; wait for the redraw it triggers.
  await page.waitForTimeout(1400);
  const after = await pane.evaluate((node) => node.scrollTop);
  check("切回对话回到原来的滚动位置", Math.abs(after - before) < 80,
    `before=${before} after=${after}`);

  // Returning near the top restores the offset by setting scrollTop, which is
  // not the reader scrolling up: it must not fetch the previous page.
  const nearTopRequests = state.recordRequests.filter((query) => query.includes("before=")).length;
  const nearTopTurns = await page.locator(".chat .cs-node").count();
  await pane.evaluate((node) => { node.scrollTop = 10; });
  await page.waitForTimeout(150);
  await page.click('.seg button[data-mode="raw"]');
  await page.waitForSelector(".raw-view tbody tr", { timeout: 8000 });
  await page.click('.seg button[data-mode="chat"]');
  await page.waitForSelector(".chat .cs-node", { state: "attached", timeout: 8000 });
  await page.waitForTimeout(1400);
  checkEqual("切回靠近顶部不自动翻页", await page.locator(".chat .cs-node").count(), nearTopTurns);
  checkEqual("切回不请求更早一页",
    state.recordRequests.filter((query) => query.includes("before=")).length, nearTopRequests);

  // At the bottom the reader is following the conversation: coming back stays
  // at the bottom rather than freezing at the old offset.
  await pane.evaluate((node) => { node.scrollTop = node.scrollHeight; });
  await page.waitForTimeout(150);
  await page.click('.seg button[data-mode="overview"]');
  await page.waitForSelector('.seg button[data-mode="overview"][aria-selected="true"]', { timeout: 5000 });
  await page.click('.seg button[data-mode="chat"]');
  await page.waitForSelector(".chat .cs-node", { state: "attached", timeout: 8000 });
  await page.waitForTimeout(1400);
  const bottom = await page.evaluate(() => {
    const node = document.getElementById("record-body");
    return Math.round(node.scrollHeight - node.scrollTop - node.clientHeight);
  });
  check("在底部时切回仍贴着底部", bottom < 160, String(bottom));

  check("无 console error", errors.length === 0, errors.join(" | "));
  await context.close();
});

/* ---------- 5b4. record: a turn the server folded ---------- */
await run("record: a folded turn brings its process when opened", async () => {
  // A record written before the call summary existed: its folded turn has no
  // calls to draw, so the block falls back to the turn renderer, which fetches
  // the process when the reader opens it.
  const { context, page, errors } = await newPage(browser, {});
  await page.goto(`${base}/s/fs_folded`);
  await page.waitForSelector(".chat .turn", { state: "attached", timeout: 5000 });

  // A page of turns does not pull the whole process of a folded turn on open.
  await page.waitForTimeout(300);
  checkEqual("折叠回合默认不带出过程", await page.locator(".chat .turn .tool").count(), 0);
  checkEqual("留下展开入口", await page.locator(".turn-expand").count(), 1);

  await page.locator(".turn-expand summary").click();
  await page.waitForSelector(".chat .turn .tool-group", { state: "attached", timeout: 8000 });
  check("展开后带出过程",
    await page.locator(".chat .turn .tool").count() >= 1,
    String(await page.locator(".chat .turn .tool").count()));
  checkEqual("带出之后不再留入口", await page.locator(".turn-expand").count(), 0);
  check("无 console error", errors.length === 0, errors.join(" | "));
  await context.close();
});

/* ---------- 5c. record: an older page that cannot be fetched ---------- */
await run("record: a failed older page keeps the rest", async () => {
  const { context, page, state, errors } = await newPage(browser, {});
  await page.goto(`${base}/s/fs_paged_broken`);
  await page.waitForSelector(".chat .cs-node", { state: "attached", timeout: 5000 });

  checkEqual("已取到的回合仍然渲染", await page.locator(".chat .cs-node").count(), 1);

  const brokenPane = page.locator("#record-body");
  // The walk back is triggered by reaching the top; a failure is reported once
  // and does not retry itself while the reader stays there.
  await brokenPane.evaluate((node) => { node.scrollTop = 0; });
  await page.waitForSelector(".refresh-note", { timeout: 8000 });
  const notice = await page.locator(".refresh-note").innerText();
  check("提示写明取更早的回合失败", notice.includes("读取更早的回合失败"), notice);
  checkEqual("失败后不再出现加载更早的块", await page.locator(".load-older").count(), 0);
  checkEqual("已有回合仍在", await page.locator(".chat .cs-node").count(), 1);
  const failedRequests = state.recordRequests.filter((query) => query.includes("before=")).length;
  await page.waitForTimeout(600);
  const retriedRequests = state.recordRequests.filter((query) => query.includes("before=")).length;
  checkEqual("失败后不自动重试", retriedRequests, failedRequests);
  // A page-level 500 is the expected failure here; the browser logs it too.
  const realErrors = errors.filter((text) => !text.includes("500"));
  check("无 console error（500 除外）", realErrors.length === 0, realErrors.join(" | "));
  await context.close();
});

/* ---------- 5d. record: switching views re-reads the open session ---------- */
await run("record: switching views re-reads the open session", async () => {
  const { context, page, state, errors } = await newPage(browser, {});
  await page.goto(`${base}/s/fs_refresh`);
  await page.waitForSelector(".chat .cs-node", { state: "attached", timeout: 5000 });
  const readsOnOpen = state.recordRequests.length;
  const listsOnOpen = state.listRequests;

  await page.click('.seg button[data-mode="raw"]');
  await page.waitForSelector(".raw-view tbody tr", { timeout: 5000 });
  // The view is drawn from what the page holds and redrawn from the answer, so
  // the extra event shows up without a reload.
  await page.waitForFunction(() => document.querySelectorAll(".raw-view tbody tr").length === 10, null, { timeout: 5000 });
  checkEqual("切 tab 后视图用新答案重绘", await page.locator(".raw-count").innerText(), "10 / 10 条");
  check("切 tab 重新读了一次记录", state.recordRequests.length > readsOnOpen,
    `${readsOnOpen} → ${state.recordRequests.length}`);
  checkEqual("切 tab 只读当前会话，不重新拉列表", state.listRequests, listsOnOpen);

  // Three tabs in a row ask once: the request in flight is shared.
  const beforeBurst = state.recordRequests.length;
  await page.click('.seg button[data-mode="overview"]');
  await page.click('.seg button[data-mode="tree"]');
  await page.click('.seg button[data-mode="raw"]');
  await page.waitForTimeout(1200);
  checkEqual("连续切 tab 只问一次", state.recordRequests.length - beforeBurst, 1);

  check("无 console error", errors.length === 0, errors.join(" | "));
  await context.close();
});

/* ---------- 6. multi-agent record: team prefixes disambiguate ---------- */
await run("record: multiple agents", async () => {
  const { context, page, errors } = await newPage(browser, {});
  await page.goto(`${base}/s/fs_multi_agent`);
  await page.waitForSelector(".chat .cs-node", { state: "attached", timeout: 5000 });
  await openTimeline(page);

  const who = (await page.locator(".msg:not(.delivery) .who").allTextContents()).map(speakerOf);
  checkEqual("同一回合内的发送者", who.join("|"),
    "你|default / coordinator|probe / terrain|facts / inspect|repo-info / inspect|analyze / analyst|答复");
  check("同名 agent 靠 team 区分", who.includes("facts / inspect") && who.includes("repo-info / inspect"));
  // Team and agent are two layers and both stay in the label. The analyze team's
  // analyze call is run by the analyst agent, and dropping the team would leave
  // the message signed with a word that names neither layer.
  check("署名同时给出 team 与 agent", who.includes("analyze / analyst"));

  // Every call is folded — including a lone one — and the folds follow the
  // messages, so this turn's three calls land in two groups.
  checkEqual("没有裸露的工具行",
    await page.locator(".tool").count() - await page.locator(".tool-group .tool").count(), 0);
  checkEqual("按消息边界分成两组", await page.locator(".tool-group").count(), 2);
  checkEqual("折叠组默认收起",
    await page.locator(".tool-group").first().evaluate((node) => node.open), false);
  const summaries = await page.evaluate(() => [...document.querySelectorAll(".tool-group > summary")]
    .map((node) => node.textContent.replace(/\s+/g, " ").trim()));
  check("单工具组摘要写出那次调用", summaries[0].startsWith("Team · "), summaries[0]);
  checkEqual("同名工具合并成一条并带失败数", summaries[1], "Read ×2 · 1 失败");
  checkEqual("组内保留每一条工具", await page.locator(".tool-group .tool").count(), 3);
  checkEqual("每条消息都有时间戳", await page.locator(".msg .when").count(), 7);
  await page.click('.seg button[data-mode="run"]');
  await page.waitForSelector(".run-node", { timeout: 3000 });
  check("运行看板每个 team 一个节点", await page.locator(".run-node").count() === 5,
    await page.locator(".run-node").count());
  // default -> probe, default -> facts, probe -> analyze.
  checkEqual("按 can_activate 画连线", await page.locator(".run-edge").count(), 3);
  // A live board marks what is running and nothing else: 空闲 / 未参与 made it
  // read as a history list.
  const quiet = await page.locator(".run-node:not(.running) .run-node-calls").allInnerTexts();
  check("非运行节点不带运行中字样", quiet.every((t) => !t.includes("运行中")), quiet.join(" | "));
  const runningNode = page.locator(".run-node.running").first();
  const runningTitle = await runningNode.getAttribute("title");
  const runningCalls = await runningNode.locator(".run-node-calls").innerText();
  check("运行中的 team 在 title 标运行中", runningTitle.includes("运行中"), runningTitle);
  check("运行节点正文只写 call 名", runningCalls.length > 0 && !runningCalls.includes("运行中"), runningCalls);

  // Two isolated instances of analyze run at once: the node says ×2 and the
  // summary counts instances, not Teams.
  const summary = await page.locator(".run-toolbar").innerText();
  check("工具条按实例计数", summary.includes("运行中 2 个 team") && summary.includes("3 个实例"), summary);
  checkEqual("并发实例数标在节点上",
    await page.locator('.run-node[data-team="analyze"] .run-parallel').innerText(), "×2");

  // Live dispatch edges move; idle ones do not.
  const animated = await page.locator(".run-edge.active").first()
    .evaluate((node) => getComputedStyle(node).animationName);
  checkEqual("高亮连线带流动动画", animated, "run-flow");
  const lifecycleTitles = await page.locator(".run-node")
    .evaluateAll((nodes) => nodes.map((node) => node.getAttribute("title") || ""));
  check("team 节点在 title 标注生命周期",
    lifecycleTitles.some((t) => t.includes("共享")) && lifecycleTitles.some((t) => t.includes("独立")),
    lifecycleTitles.join(" | "));

  await page.click('.seg button[data-mode="waterfall"]');
  await page.waitForSelector(".wf-row", { timeout: 3000 });
  check("时序视图列出 team 与 call", await page.locator(".wf-row").count() >= 5,
    await page.locator(".wf-row").count());

  // The completed event carries its result under team_result.turn. Reading only
  // team_turn left every finished Team row with no end time, so it rendered as
  // 运行中 forever.
  const wfTimes = await page.locator(".wf-row:not(.missing) .wf-time").allInnerTexts();
  check("时序的 team 行有真实时长", wfTimes.every((t) => t !== "运行中"), wfTimes.join(" | "));
  check("时序至少一行带时长", wfTimes.some((t) => /\d/.test(t)), wfTimes.join(" | "));

  check("时序区分 team 条与 call 条",
    (await page.locator(".wf-team").count()) >= 4 && (await page.locator(".wf-call").count()) >= 1);
  check("时序条带宽度", await page.locator(".wf-track i").first().evaluate((node) => node.style.width) !== "");

  check("无 console error", errors.length === 0, errors.join(" | "));
  await context.close();
});

/* ---------- 7. composer: text, paste, Enter ---------- */
await run("composer", async () => {
  // With a token: this case asserts the request the page sends, and the bearer
  // header is part of that request on any deployment that requires one.
  const { context, page, state, errors } = await newPage(browser, { token: TOKEN });
  await page.goto(`${base}/s/fs_single_agent`);
  await page.waitForSelector(".composer-input", { timeout: 5000 });

  await page.fill(".composer-input", "文字发送");
  await page.press(".composer-input", "Enter");
  await page.waitForFunction(() => window.__unused, null, { timeout: 100 }).catch(() => {});
  await page.waitForTimeout(400);
  check("Enter 发出请求", state.sent !== null);
  checkEqual("请求方法", state.sent && state.sent.method, "POST");
  check("请求带 Bearer", ((state.sent && state.sent.headers.authorization) || "").startsWith("Bearer "));
  checkEqual("请求体 input", state.sent && state.sent.body.input, "文字发送");
  check("发给当前会话", state.sent && state.sent.url.endsWith("/api/sessions/fs_single_agent/turns"));
  // Stop appears beside send, it does not replace it: a second message steers the
  // running turn, and hiding send also dropped the auto margin that kept the row
  // right-aligned.
  check("发送后出现停止按钮", await page.locator(".composer-stop").isVisible());
  checkEqual("停止出现时发送按钮仍在", await page.locator(".composer-send").isVisible(), true);
  const rowBox = await page.locator(".composer-bar").boundingBox();
  const sendBox = await page.locator(".composer-send").boundingBox();
  const stopBox = await page.locator(".composer-stop").boundingBox();
  check("发送与停止都在行的右端",
    sendBox.x > rowBox.x + rowBox.width / 2 && stopBox.x > rowBox.x + rowBox.width / 2,
    `row=${Math.round(rowBox.x)}+${Math.round(rowBox.width)} send=${Math.round(sendBox.x)} stop=${Math.round(stopBox.x)}`);

  state.sent = null;
  await page.evaluate(() => {
    const box = document.querySelector(".composer");
    const data = new DataTransfer();
    data.items.add(new File(["hello attachment"], "note.txt", { type: "text/plain" }));
    box.dispatchEvent(new ClipboardEvent("paste", { clipboardData: data, bubbles: true }));
  });
  await page.waitForSelector(".chip", { timeout: 3000 });
  checkEqual("粘贴文件生成附件标签", await page.locator(".composer .chip").count(), 1);
  check("附件标签显示文件名", (await page.locator(".composer .chip-name").first().innerText()).includes("note.txt"));

  await page.click(".composer-send");
  await page.waitForTimeout(400);
  const attachments = (state.sent && state.sent.body.attachments) || [];
  checkEqual("附件数量", attachments.length, 1);
  checkEqual("附件 kind", attachments[0] && attachments[0].kind, "file");
  check("附件是 base64", attachments[0] && attachments[0].data_base64 === "aGVsbG8gYXR0YWNobWVudA==");
  check("无 console error", errors.length === 0, errors.join(" | "));
  await context.close();
});

/* ---------- the draft is kept until the send is accepted ---------- */
await run("composer: a draft survives a reload and a refused send", async () => {
  const { context, page, state } = await newPage(browser, { token: TOKEN });
  await page.goto(`${base}/s/fs_single_agent`);
  await page.waitForSelector(".composer-input", { timeout: 5000 });

  // Typing and reloading: the text was in the browser the whole time, so it
  // comes back with the page instead of being lost to a refresh.
  await page.fill(".composer-input", "还没发出去的问题");
  await page.reload();
  await page.waitForSelector(".composer-input", { timeout: 5000 });
  checkEqual("刷新后草稿还在", await page.inputValue(".composer-input"), "还没发出去的问题");

  // A send the server refuses puts the text back: the box was emptied the moment
  // the request left, and the error line is not a place to retype from.
  await page.fill(".composer-input", "拒收的消息");
  await page.press(".composer-input", "Enter");
  await page.waitForTimeout(400);
  check("服务端拒收", state.sent !== null && (await page.locator(".composer-status").innerText()).includes("发送失败"));
  checkEqual("拒收后文字回到输入框", await page.inputValue(".composer-input"), "拒收的消息");
  await page.reload();
  await page.waitForSelector(".composer-input", { timeout: 5000 });
  checkEqual("拒收后刷新仍是草稿", await page.inputValue(".composer-input"), "拒收的消息");

  // Accepted: the text belongs to the turn now, so it must not come back.
  await page.fill(".composer-input", "正常发出");
  await page.press(".composer-input", "Enter");
  await page.waitForTimeout(400);
  await page.reload();
  await page.waitForSelector(".composer-input", { timeout: 5000 });
  checkEqual("发送成功后刷新不再回填", await page.inputValue(".composer-input"), "");
  await context.close();
});

/* ---------- 8. live stream: the turn grows while it runs ---------- */
await run("live stream", async () => {
  streamServed = false;
  // The conversation subscribes as soon as it is opened: the turn's events are
  // not a reply to the POST, they arrive on the session stream whether or not
  // this page sent anything.
  const { context, page, errors } = await newPage(browser, { stream: true });
  await page.goto(`${base}/s/fs_single_agent`);
  await page.waitForSelector(".composer-input", { timeout: 5000 });

  await page.waitForSelector(".chat .cs-row", { timeout: 8000 });
  check("订阅了会话事件流", streamServed);
  check("流到达时出现调用行", await page.locator(".chat .cs-node").count() >= 1);
  // session.created and mailbox notices carry no flow_turn_id. Falling back to a
  // placeholder id opened a second card for them: an empty "flow 运行中…" block
  // above the turn that had just started.
  // The visible "回合" label is gone; the block still carries its turn id for the
  // page, and that id must not leak into what the reader sees.
  checkEqual("不属于任何回合的事件不另起卡片",
    await page.locator('.user-turn[data-question="flow"]').count(), 0);
  const headLabel = await page.locator(".turn .turn-head").first().innerText().catch(() => "");
  check("卡片头不显示内部 turn id", !/ft_/.test(headLabel), headLabel);
  // The stop button lives on the running state; this case's frames are already
  // past the terminal one by the time it reads the DOM, so "it appears" is
  // asserted by the long-running case below, and "it goes away" at the end here.

  // 202 means accepted, not done: the box is free again the moment the server
  // takes the message, and stopping follows the stream.
  check("提交后输入框立即可用", await page.locator(".composer-input").isEditable());

  // Frames land 120ms apart: the row appears on started, its result on the next
  // frame. Waiting for the state, not the row, is what makes this assertion
  // about live updating rather than about timing.
  // The live class is dropped the moment the terminal frame lands, and frames
  // arrive 120ms apart: the newest turn is what carries the running call, so the
  // assertion follows the rows rather than the class. The result collapses its
  // process, so open the call row first to inspect the run it performed.
  await openTimeline(page);
  await page.waitForSelector(".turn .tool", { state: "attached", timeout: 5000 });
  await page.waitForFunction(() => {
    const states = [...document.querySelectorAll(".turn .tool .state")];
    return states.length > 0 && states[states.length - 1].textContent.trim().startsWith("成功");
  }, null, { timeout: 5000 });
  const liveToolState = (await page.locator(".turn .tool .state").last().textContent()).trim();
  check("实时工具行状态", liveToolState.startsWith("成功"), liveToolState);
  await page.waitForFunction(() => {
    const outs = [...document.querySelectorAll(".turn .tool pre.out")];
    return outs.length > 0 && outs[outs.length - 1].textContent.includes("drwxr-xr-x");
  }, null, { timeout: 5000 });
  check("实时工具输出已填入", (await page.locator(".turn .tool pre.out").last().textContent()).includes("drwxr-xr-x"));

  await page.waitForFunction(() =>
    document.querySelectorAll(".cs-state.run, .cs-running").length === 0, null, { timeout: 8000 });
  checkEqual("回合结束后不再有运行中的行", await page.locator(".chat .cs-state.run").count(), 0);

  // The answer is on the page, so the row is folded: open it to read what the
  // run did — the same body a reload draws.
  await openTimeline(page);
  const steps = await page.locator(".turn .step").allTextContents();
  check("team 派发行带 team 名", steps.some((text) => text.includes("live-probe")), steps.join(" | "));
  const finalStep = await page.locator(".turn .step").last().textContent();
  check("team 派发行补上完成与耗时", finalStep.includes("完成") && finalStep.includes("21"), finalStep);
  const agentText = await page.locator(".turn .msg.from-agent .body").last().innerText();
  check("agent 消息实时出现", agentText.includes("实时渲染的这条消息应该边跑边出现"), agentText.slice(0, 40));
  // Two failure modes this guards: switching tabs must not drop what the live
  // stream added, and a second send must not replay it.
  await page.click('.seg button[data-mode="tree"]');
  await page.click('.seg button[data-mode="chat"]');
  await openTimeline(page);
  check("切走再切回，实时回合仍在",
    (await page.locator(".chat").innerText()).includes("实时渲染的这条消息应该边跑边出现") &&
    (await page.locator(".chat .cs-node").count()) >= 1,
    String(await page.locator(".chat .cs-node").count()));
  const secondSend = page.locator(".composer-input");
  await secondSend.fill("第二次发送");
  await secondSend.press("Enter");
  await page.waitForTimeout(1500);
  const whoTexts = (await page.locator(".msg.from-user .body").allTextContents()).join("|");
  checkEqual("第二次发送不重放历史", (whoTexts.match(/实时用例/g) || []).length, 1);
  check("无 console error", errors.length === 0, errors.join(" | "));
  await context.close();
});

/* ---------- run board: configured graph, not just history ---------- */
await run("run board: configured graph", async () => {
  const { context, page, errors } = await newPage(browser, {});
  await page.goto(`${base}/s/fs_single_agent`);
  await page.waitForSelector(".composer", { timeout: 5000 });

  await page.click('.seg button[data-mode="run"]');
  await page.waitForSelector(".runboard", { timeout: 5000 });

  // The header describes the board, not the configuration it was built from:
  // "配置 3 个 team / 4 个 agent" told the reader nothing they could act on.
  const summary = await page.locator(".run-toolbar").innerText();
  check("工具条报出在跑数量", summary.includes("运行中 1 个 team"), summary);
  check("工具条带成员图例", await page.locator(".run-legend .run-kind").count() >= 1);

  // The whole point of the graph: a Team that never ran is still on the board.
  checkEqual("每个 team 一个节点", await page.locator(".run-node").count(), 3);
  check("未跑过的 team 也在板上", await page.locator('.run-node[data-run-key="cfg:fixer"]').count() === 1);

  const plannerTitle = await page.locator('.run-node[data-team="planner"]').getAttribute("title");
  check("在跑的 team 在 title 标运行中", plannerTitle.includes("运行中"), plannerTitle);
  const idleTexts = await page.locator(".run-node:not(.running) .run-node-calls").allInnerTexts();
  check("非运行节点不带运行中字样", idleTexts.every((t) => !t.includes("运行中")),
    idleTexts.join(" | "));

  // desk -> planner -> {fixer, checker}: the checker is not bound in this Flow,
  // so only two edges can be drawn.
  checkEqual("按 can_activate 画连线", await page.locator(".run-edge").count(), 2);
  check("在跑的 team 连入的边高亮", await page.locator(".run-edge.active").count() >= 1);

  const box = async (selector) => page.locator(selector).evaluate((node) => {
    const rect = node.getBoundingClientRect();
    return { left: Math.round(rect.left), top: Math.round(rect.top) };
  });
  const desk = await box('.run-node[data-team="desk"]');
  const plan = await box('.run-node[data-team="planner"]');
  const fix = await box('.run-node[data-team="fixer"]');
  check("入口在最左", desk.left < plan.left, JSON.stringify({ desk: desk.left, planner: plan.left }));
  check("被派发的 team 在右侧一列", plan.left < fix.left, JSON.stringify({ planner: plan.left, fixer: fix.left }));
  await page.click('.seg button[data-mode="waterfall"]');
  await page.waitForSelector(".wf-missing", { timeout: 3000 });
  // Folded by default: the execution timeline is what this view is for.
  checkEqual("未参与分组默认收起",
    await page.locator(".wf-missing").evaluate((node) => node.open), false);
  check("未参与分组标出数量",
    (await page.locator(".wf-missing > summary").innerText()).includes("（"));
  await page.click(".wf-missing > summary");
  const missingLabels = await page.locator(".wf-row.missing .wf-label").allInnerTexts();
  check("未参与行用 call 名而不是 agent 名",
    missingLabels.includes("fixer / patch") && !missingLabels.includes("fixer / fixer"),
    missingLabels.join(" | "));
  await page.click('.seg button[data-mode="run"]');
  await page.waitForSelector(".run-canvas", { state: "visible", timeout: 5000 });
  // The canvas is sized from the nodes that were just laid out, so its size lands
  // a frame after the element does, and a re-render replaces the element. Asking
  // for the size and asserting on that same answer avoids judging one node by a
  // measurement taken from another.
  const sized = await page.waitForFunction(() => {
    const node = document.querySelector(".run-canvas");
    if (!node) { return false; }
    const rect = node.getBoundingClientRect();
    if (rect.width <= 300 || rect.height <= 60) { return false; }
    return { width: rect.width, height: rect.height };
  }, { timeout: 8000 });
  const canvas = await sized.jsonValue();
  check("画布有确定的宽高（连线按同一套坐标画）", canvas.width > 300 && canvas.height > 60,
    JSON.stringify(canvas));
  check("无 console error", errors.length === 0, errors.join(" | "));
  await context.close();
});

/* ---------- run board: a repaint patches the nodes instead of rebuilding them ---------- */
await run("run board: a streamed event patches the board in place", async () => {
  // The topology snapshot was read when the tab opened and still says planner is
  // running. The stream ends it: the node has to go dark, and it has to be the
  // same DOM node as before — replacing it replayed run-in on every event and
  // read as the whole board flickering.
  streamStartDelayMs = 900;
  const { context, page, errors } = await newPage(browser, { stream: true });
  try {
    await page.goto(`${base}/s/fs_run_live`);
    await page.waitForSelector(".composer", { timeout: 5000 });
    // The tab switch draws the board, then re-reads the open session and redraws
    // it whole (refreshRecord -> applyRecord -> showMode clear+renderRunners).
    // Count the canvas generations so the snapshot is taken on the board the
    // refresh left behind, not on the one it replaces.
    await page.evaluate(() => {
      window.__canvasGens = 0;
      window.__lastCanvas = null;
      new MutationObserver(() => {
        const canvas = document.querySelector(".run-canvas");
        if (canvas && canvas !== window.__lastCanvas) {
          window.__lastCanvas = canvas;
          window.__canvasGens += 1;
        }
      }).observe(document.getElementById("record-body"), { childList: true, subtree: true });
    });
    await page.click('.seg button[data-mode="run"]');
    // The refresh always redraws; the timeout only keeps a future that patches
    // the canvas instead from stalling the case.
    await page.waitForFunction(() => window.__canvasGens >= 2, null, { timeout: 5000 }).catch(() => {});
    await page.waitForSelector('.run-node[data-team="planner"].running', { timeout: 5000 });
    check("快照时 team 仍在运行",
      await page.locator('.run-node[data-team="planner"].running').count() === 1);
    await page.evaluate(() => {
      window.__runNodes = [...document.querySelectorAll(".run-canvas .run-node")];
      window.__runCanvas = document.querySelector(".run-canvas");
    });

    await page.waitForFunction(() => {
      const node = document.querySelector('.run-node[data-team="planner"]');
      return Boolean(node) && !node.classList.contains("running");
    }, null, { timeout: 8000 });

    const kept = await page.evaluate(() => {
      const nodes = [...document.querySelectorAll(".run-canvas .run-node")];
      return {
        sameNodes: nodes.length === window.__runNodes.length &&
          nodes.every((node, index) => node === window.__runNodes[index]),
        sameCanvas: document.querySelector(".run-canvas") === window.__runCanvas,
        toolbar: document.querySelector(".run-toolbar").innerText,
        calls: document.querySelector('.run-node[data-team="planner"] .run-node-calls').textContent,
        title: document.querySelector('.run-node[data-team="planner"]').getAttribute("title"),
        activeEdges: document.querySelectorAll(".run-edge.active").length,
      };
    });
    check("节点是同一批元素，没有整块重建", kept.sameNodes && kept.sameCanvas, JSON.stringify(kept));
    check("已结束的 team 不再标运行中", !kept.toolbar.includes("运行中 1 个 team"), kept.toolbar);
    check("节点正文改回组成说明", !kept.calls.includes("运行中"), kept.calls);
    check("已结束的 team title 不再标运行中", !kept.title.includes("运行中"), kept.title);
    checkEqual("高亮连线随之熄灭", kept.activeEdges, 0);
    check("无 console error", errors.length === 0, errors.join(" | "));
  } finally {
    await context.close();
    streamStartDelayMs = 0;
  }
});

/* ---------- run board: an isolated instance finds its Call row ---------- */
await run("run board: an isolated instance lights its Team's Call", async () => {
  // An isolated Team's team_session_id reads <session>:<team>:<ordinal>. The
  // Call row used to look for the id's last segment as the Team name, so the
  // ordinal matched nothing and the Call stayed idle while the instance ran.
  const { context, page, errors } = await newPage(browser, { stream: true });
  try {
    await page.goto(`${base}/s/fs_run_isolated`);
    await page.waitForSelector(".composer", { timeout: 5000 });
    await page.click('.seg button[data-mode="run"]');
    await page.waitForFunction(() => {
      const node = document.querySelector('.run-node[data-team="planner"]');
      return Boolean(node) && node.classList.contains("running") &&
        (node.getAttribute("title") || "").includes("运行中");
    }, null, { timeout: 8000 });
    const runningNode = page.locator('.run-node[data-team="planner"]');
    const runningTitle = await runningNode.getAttribute("title");
    const runningCalls = await runningNode.locator(".run-node-calls").innerText();
    check("isolated 实例点亮所属 team 的 call",
      runningTitle.includes("运行中 plan") && runningCalls === "plan",
      runningTitle + " | " + runningCalls);
    await page.locator('.run-node[data-team="planner"]').click();
    await page.waitForSelector(".run-detail", { timeout: 5000 });
    const detailRunning = await page.locator(".run-detail .team-node.running").count();
    checkEqual("详情里同一个 call 也标运行中", detailRunning, 1);
    check("无 console error", errors.length === 0, errors.join(" | "));
  } finally {
    await context.close();
  }
});

/* ---------- run board: a new team arrives on the stream of a session ---------- */
await run("run board: a new team appears live on the session run tab", async () => {
  // The whole-session run tab draws the topology snapshot the first screen
  // carried. A Team that starts after the page opened is absent from it, and
  // the board used to keep only the Teams that snapshot named until a reload.
  // Structure events on the stream now re-read the graph and repaint the
  // board in place: a new node appears, and the next refresh patches it.
  streamStartDelayMs = 900;
  const { context, page, state, errors } = await newPage(browser, { stream: true });
  try {
    await page.goto(`${base}/s/fs_run_new_team`);
    await page.waitForSelector(".composer", { timeout: 5000 });
    await page.click('.seg button[data-mode="run"]');
    await page.waitForSelector(".runboard", { timeout: 5000 });
    await page.waitForSelector('.run-node[data-team="planner"]', { timeout: 5000 });
    checkEqual("快照里的 team 先画出来", await page.locator(".run-node").count(), 2);
    checkEqual("新 team 一开始不在板上", await page.locator('.run-node[data-team="runner"]').count(), 0);

    // No reload: the stream alone has to bring the new Team onto the board.
    await page.waitForSelector('.run-node[data-team="runner"].running', { timeout: 8000 });
    checkEqual("新 team 只能凭流事件出现", await page.locator('.run-node[data-team="runner"]').count(), 1);
    check("新节点按 topology 的 team 名画",
      await page.locator('.run-node[data-run-key="cfg:runner"]').count() === 1);

    const toolbar = await page.locator(".run-toolbar").innerText();
    check("工具条报出新的在跑数量", toolbar.includes("运行中 1 个 team"), toolbar);

    // A burst of structure events inside one debounce window asks for the graph
    // once, not once per event.
    const before = state.topologyPaths.filter((item) => item.startsWith("/api/sessions/fs_run_new_team/topology")).length;
    checkEqual("一段结构事件只触发一次 topology 刷新", before, 1);

    // Later structure events that do not change the Team set patch the nodes in
    // place: the same DOM elements stay on the board.
    await page.evaluate(() => {
      window.__runNodes = [...document.querySelectorAll(".run-canvas .run-node")];
      window.__runCanvas = document.querySelector(".run-canvas");
    });
    for (let i = 0; i < 120; i += 1) {
      const count = state.topologyPaths.filter((item) => item.startsWith("/api/sessions/fs_run_new_team/topology")).length;
      if (count >= 2) { break; }
      await page.waitForTimeout(100);
    }
    const after = state.topologyPaths.filter((item) => item.startsWith("/api/sessions/fs_run_new_team/topology")).length;
    check("后续结构事件再刷新一次 topology", after === 2, String(after));
    await page.waitForTimeout(400);
    const kept = await page.evaluate(() => {
      const nodes = [...document.querySelectorAll(".run-canvas .run-node")];
      return {
        sameNodes: nodes.length === window.__runNodes.length &&
          nodes.every((node, index) => node === window.__runNodes[index]),
        sameCanvas: document.querySelector(".run-canvas") === window.__runCanvas,
      };
    });
    check("节点是同一批元素，没有整块重建", kept.sameNodes && kept.sameCanvas, JSON.stringify(kept));
    check("无 console error", errors.length === 0, errors.join(" | "));
  } finally {
    await context.close();
    streamStartDelayMs = 0;
  }
});

/* ---------- layout regressions ---------- */
await run("layout: transcript scrolls, chrome stays", async () => {
  const { context, page, errors } = await newPage(browser, {});
  await page.setViewportSize({ width: 1280, height: 500 });
  await page.goto(`${base}/s/fs_single_agent`);
  await page.waitForSelector(".composer", { timeout: 5000 });

  const before = await page.evaluate(() => {
    const box = (selector) => {
      const rect = document.querySelector(selector).getBoundingClientRect();
      return { top: Math.round(rect.top), bottom: Math.round(rect.bottom) };
    };
    return { header: box(".top"), composer: box(".composer"), pageScroll: Math.round(window.scrollY) };
  });

  await page.evaluate(() => {
    const pane = document.getElementById("record-body");
    pane.scrollTop = pane.scrollHeight;
  });
  await page.waitForTimeout(250);

  const after = await page.evaluate(() => {
    const box = (selector) => {
      const rect = document.querySelector(selector).getBoundingClientRect();
      return { top: Math.round(rect.top), bottom: Math.round(rect.bottom) };
    };
    const pane = document.getElementById("record-body");
    return {
      header: box(".top"),
      composer: box(".composer"),
      pageScroll: Math.round(window.scrollY),
      paneScroll: Math.round(pane.scrollTop),
      paneScrollable: pane.scrollHeight > pane.clientHeight,
    };
  });

  check("会话记录区可滚动", after.paneScrollable);
  check("记录区确实滚动了", after.paneScroll > 0, String(after.paneScroll));
  check("窗口本身不滚动", after.pageScroll === 0, String(after.pageScroll));
  check("顶部栏不随内容滚动", after.header.top === before.header.top, before.header.top + " -> " + after.header.top);
  check("输入框不随内容滚动", after.composer.top === before.composer.top, before.composer.top + " -> " + after.composer.top);
  check("输入框贴在视口底部", after.composer.bottom <= 500 && after.composer.bottom > 380, String(after.composer.bottom));
  check("无 console error", errors.length === 0, errors.join(" | "));
  await context.close();
});

await run("layout: switching views lands at the view start", async () => {
  const { context, page, errors } = await newPage(browser, {});
  await page.setViewportSize({ width: 1280, height: 360 });
  await page.goto(`${base}/s/fs_multi_agent`);
  await page.waitForSelector(".chat .cs-node", { state: "attached", timeout: 5000 });

  await page.evaluate(() => {
    const pane = document.getElementById("record-body");
    pane.scrollTop = pane.scrollHeight;
  });
  await page.waitForTimeout(200);
  const scrolled = await page.evaluate(() => Math.round(document.getElementById("record-body").scrollTop));

  await page.click('.seg button[data-mode="run"]');
  await page.waitForSelector(".runboard", { timeout: 5000 });
  await page.waitForTimeout(200);
  const state = await page.evaluate(() => {
    const pane = document.getElementById("record-body");
    const board = document.querySelector(".runboard").getBoundingClientRect();
    return { paneScroll: Math.round(pane.scrollTop), boardTop: Math.round(board.top) };
  });

  check("切换前记录区已滚离顶部", scrolled > 0, String(scrolled));
  check("切换后记录区回到顶部", state.paneScroll === 0, String(state.paneScroll));
  check("新视图开头在视口内", state.boardTop >= 0 && state.boardTop < 500, JSON.stringify(state));
  check("无 console error", errors.length === 0, errors.join(" | "));
  await context.close();
});

/* ---------- stop button follows the turn, not the status field ---------- */
/* ---------- composer: naming a Team with @ ---------- */
await run("composer: @ names a Team after the message is written", async () => {
  const { context, page, state, errors } = await newPage(browser, {});
  await page.goto(`${base}/s/fs_single_agent`);
  await page.waitForSelector(".composer-input", { timeout: 5000 });
  const input = page.locator(".composer-input");
  checkEqual("未输入时不显示 Team 提示", await page.locator(".composer-target").count(), 0);

  // The list used to require the whole box to be a bare "@prefix", so it vanished
  // as soon as the message was typed — the Team could not be named after it.
  await input.fill("先看这个问题 @");
  await page.waitForSelector(".composer-target", { timeout: 3000 });
  // Both kinds of Team are offered: the shared one to talk to, the isolated one
  // as a template for a new instance.
  checkEqual("正文之后输入 @ 列出 shared 与 isolated 模板", await page.locator(".composer-target").count(), 2);
  checkEqual("shared Team 排在前面", await page.locator(".composer-target").first().innerText(), "@desk");
  checkEqual("只有 isolated 绑定带新建标记",
    await page.locator(".composer-target[data-new-instance]").count(), 1);

  await page.locator(".composer-target").first().click();
  checkEqual("只替换 @ 处的词，正文保留", await input.inputValue(), "先看这个问题 @desk ");
  checkEqual("选中后提示收起", await page.locator(".composer-targets").isHidden(), true);

  // An isolated binding is a template for a new instance: the name is the same
  // word in the box, and the send has to carry the task identity the text
  // cannot express.
  await input.fill("先看这个问题 @f");
  await page.waitForSelector(".composer-target", { timeout: 3000 });
  checkEqual("按名字匹配到 isolated 模板", await page.locator(".composer-target").count(), 1);
  checkEqual("isolated 模板写明 new",
    await page.locator(".composer-target").first().innerText(), "@fixer · new");
  await page.locator(".composer-target[data-new-instance]").first().click();
  checkEqual("选模板只替换 @ 处的词", await input.inputValue(), "先看这个问题 @fixer ");
  await input.press("Enter");
  await page.waitForTimeout(300);
  check("选模板发送带 new_instance",
    state.sent && state.sent.body && state.sent.body.new_instance === true,
    JSON.stringify(state.sent && state.sent.body));
  checkEqual("选模板发送带 team", state.sent && state.sent.body && state.sent.body.team, "fixer");

  // The pick belongs to the send it was made for: typing the next message by
  // hand must not keep the previous task identity or the new-instance flag.
  await page.waitForTimeout(300);
  state.sent = null;
  await input.fill("又问一句");
  await input.press("Enter");
  await page.waitForTimeout(300);
  check("手打的下一条不带 task_key",
    state.sent && state.sent.body && !state.sent.body.task_key,
    JSON.stringify(state.sent && state.sent.body));
  check("手打的下一条不带 new_instance",
    state.sent && state.sent.body && !state.sent.body.new_instance,
    JSON.stringify(state.sent && state.sent.body));
  checkEqual("手打的下一条不带 team", state.sent && state.sent.body && (state.sent.body.team || ""), "");
  check("提示条收起", await page.locator(".composer-targets").isHidden(), true);
  check("无 console error", errors.length === 0, errors.join(" | "));
  await context.close();
});

/* ---------- composer: @ groups the instances and offers the continuable ones ---------- */
await run("composer: @ groups instances under their Team", async () => {
  const { context, page, state, errors } = await newPage(browser, {});
  await page.goto(`${base}/s/fs_at_instances`);
  await page.waitForSelector(".composer-input", { timeout: 5000 });
  const input = page.locator(".composer-input");

  await input.fill("先说一句 @");
  await page.waitForSelector(".composer-target-group", { timeout: 3000 });
  // One row per Team, in the Flow's own binding order: the entry row first, its
  // instances after it. An isolated Team holds them; a flat list interleaved
  // them with the other Teams' entries.
  checkEqual("每个 team 一行", await page.locator(".composer-target-group").count(), 2);
  checkEqual("行的顺序跟 Flow 绑定一致",
    (await page.locator(".composer-target-group").evaluateAll((rows) => rows.map((row) => row.dataset.team))).join("|"),
    "desk|fixer");
  check("desk 行只有自己的入口",
    await page.locator('.composer-target-group[data-team="desk"] .composer-target').count() === 1);

  const fixer = page.locator('.composer-target-group[data-team="fixer"] .composer-target');
  checkEqual("fixer 行是模板加三个实例", await fixer.count(), 4);
  checkEqual("模板排在行首", await fixer.first().innerText(), "@fixer · new");
  checkEqual("实例按 running → 可继续 → closed 排序",
    (await fixer.evaluateAll((nodes) => nodes.slice(1).map((node) => node.dataset.taskKey))).join("|"),
    "task-running|task-idle|task-closed");

  // A row per Team only helps if the list stops growing tall: it is capped and
  // scrolls, so no instance becomes unreachable.
  const box = await page.locator(".composer-targets").evaluate((node) => {
    const style = getComputedStyle(node);
    return { overflow: style.overflowY, max: style.maxHeight };
  });
  check("候选区限高并在框内滚动", box.overflow === "auto" && box.max !== "none", JSON.stringify(box));

  // Clicking an instance carries its task identity to the send, the same way
  // the template does.
  await fixer.nth(1).click();
  checkEqual("点实例只替换 @ 处的词", await input.inputValue(), "先说一句 @fixer ");
  await input.press("Enter");
  await page.waitForTimeout(300);
  checkEqual("发送带 team", state.sent && state.sent.body && state.sent.body.team, "fixer");
  checkEqual("发送带 task_key", state.sent && state.sent.body && state.sent.body.task_key, "task-running");
  check("送实例不带 new_instance",
    state.sent && state.sent.body && !state.sent.body.new_instance,
    JSON.stringify(state.sent && state.sent.body));
  check("无 console error", errors.length === 0, errors.join(" | "));
  await context.close();
});

await run("composer: @ offers the instances the server says can be continued", async () => {
  // Who may be continued is the engine's rule, not the client's reading of the
  // dispatcher: the flow may allow continuing a task a Team dispatched, and a
  // server that predates the field only ever meant "started here".
  const { context, page, errors } = await newPage(browser, {});
  await page.goto(`${base}/s/fs_at_continuable`);
  await page.waitForSelector(".composer-input", { timeout: 5000 });
  const input = page.locator(".composer-input");

  await input.fill("@f");
  await page.waitForSelector(".composer-target", { timeout: 3000 });
  const keys = await page.locator('.composer-target-group[data-team="fixer"] .composer-target')
    .evaluateAll((nodes) => nodes.slice(1).map((node) => node.dataset.taskKey));
  checkEqual("列出 continuable 的实例，旧的 is_mine 兜底",
    keys.join("|"), "team-task|legacy-mine");
  check("不列 continuable=false 的候选", !keys.includes("mine-only") && !keys.includes("foreign"),
    keys.join("|"));
  checkEqual("模板仍在行首",
    await page.locator('.composer-target-group[data-team="fixer"] .composer-target').first().innerText(),
    "@fixer · new");
  check("无 console error", errors.length === 0, errors.join(" | "));
  await context.close();
});

await run("composer: a failed Team list is retried, not cached", async () => {
  const { context, page, state } = await newPage(browser, {});
  // The empty list used to be cached on failure, which left the hints dead until
  // the page was reloaded.
  state.configFailures = 1;
  await page.goto(`${base}/s/fs_single_agent`);
  await page.waitForSelector(".composer-input", { timeout: 5000 });
  const input = page.locator(".composer-input");

  await input.fill("@");
  await page.waitForTimeout(400);
  checkEqual("第一次拉取失败时不显示 Team", await page.locator(".composer-target").count(), 0);

  await input.fill("@d");
  await page.waitForSelector(".composer-target", { timeout: 3000 });
  check("再输入一次会重新拉取", (await page.locator(".composer-target").first().innerText()).includes("@desk"));
  await context.close();
});

await run("composer: stop button only while a turn runs", async () => {
  // A session whose status field still says "running" long after its last turn
  // ended: the process was killed mid-turn, so nothing rewrote the field. The
  // stop button used to stay on forever because it trusted that field.
  const stale = await newPage(browser, {});
  await stale.page.goto(`${base}/s/fs_stale_status`);
  await stale.page.waitForSelector(".composer", { timeout: 5000 });
  await stale.page.waitForTimeout(300);
  check("状态字段陈旧时不显示停止按钮",
    await stale.page.locator(".composer-stop").isVisible() === false,
    await stale.page.evaluate(() => document.body.className));
  check("陈旧状态下不出现执行中提示",
    !(await stale.page.locator(".composer-status").innerText()).includes("正在执行"));
  check("陈旧状态无 console error", stale.errors.length === 0, stale.errors.join(" | "));
  await stale.context.close();

  // The same status, but this turn really is still open: no terminal event after
  // its started one.
  const live = await newPage(browser, {});
  await live.page.goto(`${base}/s/fs_live_turn`);
  await live.page.waitForSelector(".composer", { timeout: 5000 });
  await live.page.waitForTimeout(300);
  check("回合未结束时显示停止按钮",
    await live.page.locator(".composer-stop").isVisible(),
    await live.page.evaluate(() => document.body.className));
  check("回合未结束时给出执行中提示",
    (await live.page.locator(".composer-status").innerText()).includes("正在执行"));
  // Stopping used to rebuild the whole page: the reader lost their scroll
  // position and every fold they had opened. The turn is closed in place now.
  await live.page.evaluate(() => {
    const pane = document.getElementById("record-body");
    pane.dataset.probe = "kept";
  });
  await live.page.locator(".composer-stop").click();
  await live.page.waitForSelector(".composer-status:has-text('已请求停止')", { timeout: 3000 }).catch(() => {});
  await live.page.waitForTimeout(400);
  check("停止请求发到服务端", live.state.cancelled === true, String(live.state.cancelled));
  check("停止不重建记录区",
    await live.page.evaluate(() => document.getElementById("record-body").dataset.probe === "kept"),
    "record-body 被替换");
  check("停止后不再显示运行态",
    await live.page.evaluate(() => document.body.classList.contains("turn-active")) === false,
    await live.page.evaluate(() => document.body.className));
  check("停止后无 console error", live.errors.length === 0, live.errors.join(" | "));
  await live.context.close();
});

/* ---------- a streamed call lands in its own row ---------- */
await run("live: a streamed call's process lands in that call's row", async () => {
  // The record arrived folded with the answer on screen and its summary
  // already says one call is running (the page drew the row from that summary,
  // with no open turn of its own). The process then arrives on the stream: it
  // has to land inside that call's row instead of floating below the block
  // with no team-agent to belong to. With an answer on screen the running row
  // stays folded — still labelled 进行中 — until the reader opens it.
  const { context, page, errors } = await newPage(browser, { stream: true });
  await page.goto(`${base}/s/fs_live_call`);
  await page.waitForSelector(".chat .cs-node", { timeout: 5000 });

  const row = '.chat .cs-node[data-call="tt_live_b:analyze"]';
  await page.waitForSelector(row + " .cs-state.run", { timeout: 5000 });
  const folded = await page.locator(row).evaluate((node) => node.open);
  check("有答复时运行中的行默认收起", folded === false);
  check("收起的行仍标进行中",
    (await page.locator(row + " .cs-state").innerText()).includes("进行中"));
  await page.locator(row + " > summary").click();
  await page.waitForSelector(row + "[open] .cs-body .think-text", { timeout: 5000 });
  const placed = await page.evaluate((sel) => {
    const node = document.querySelector(sel);
    const body = node ? node.querySelector(".cs-body").innerText : "";
    const outside = [...document.querySelectorAll(".chat .think-text")]
      .filter((text) => !text.closest(".cs-node")).length;
    return { open: node ? node.open : false, body: body.slice(0, 80), outside };
  }, row);
  check("打开后流里的思考落在这一行里",
    placed.open && placed.body.includes("先确认白名单报错的量级"), JSON.stringify(placed));
  checkEqual("没有浮在调用行外的实时块", placed.outside, 0);
  check("无 console error", errors.length === 0, errors.join(" | "));
  await context.close();
});

/* ---------- a running turn keeps the column ---------- */
await run("live: a running turn is as wide as the conversation", async () => {
  // A running call's body is drawn by the same renderer as a finished one; a
  // stray class must not turn it into an inline row narrower than its column.
  const { context, page, errors } = await newPage(browser, { stream: true });
  await page.goto(`${base}/s/fs_open_turn`);
  await page.waitForSelector(".chat .cs-node[open] .cs-body .turn", { timeout: 5000 });

  const measured = await page.evaluate(() => {
    const hostNode = document.querySelector(".chat .cs-node[open] .cs-body");
    const host = hostNode.getBoundingClientRect();
    const style = getComputedStyle(hostNode);
    const content = {
      x: host.x + parseFloat(style.paddingLeft) + parseFloat(style.borderLeftWidth),
      width: host.width - parseFloat(style.paddingLeft) - parseFloat(style.paddingRight) - parseFloat(style.borderLeftWidth) - parseFloat(style.borderRightWidth),
    };
    const turn = hostNode.querySelector(".turn");
    const rect = turn.getBoundingClientRect();
    return { hostWidth: Math.round(content.width), turnWidth: Math.round(rect.width),
      display: getComputedStyle(turn).display, left: Math.round(rect.x - content.x) };
  });
  checkEqual("运行中的回合仍占满所在调用体", measured.turnWidth, measured.hostWidth);
  checkEqual("运行中的回合是块级，不是行内 flex", measured.display, "block");
  checkEqual("运行中的回合不偏移", measured.left, 0);
  check("运行中回合无 console error", errors.length === 0, errors.join(" | "));
  await context.close();
});

/* ---------- a streamed call lands in its own row ---------- */
await run("live: a streamed call's process lands in that call's row", async () => {
  // The record arrived folded with the answer on screen and its summary
  // already says one call is running (the page drew the row from that summary,
  // with no open turn of its own). The process then arrives on the stream: it
  // has to land inside that call's row instead of floating below the block
  // with no team-agent to belong to. With an answer on screen the running row
  // stays folded — still labelled 进行中 — until the reader opens it.
  const { context, page, errors } = await newPage(browser, { stream: true });
  await page.goto(`${base}/s/fs_live_call`);
  await page.waitForSelector(".chat .cs-node", { timeout: 5000 });

  const row = '.chat .cs-node[data-call="tt_live_b:analyze"]';
  await page.waitForSelector(row + " .cs-state.run", { timeout: 5000 });
  const folded = await page.locator(row).evaluate((node) => node.open);
  check("有答复时运行中的行默认收起", folded === false);
  check("收起的行仍标进行中",
    (await page.locator(row + " .cs-state").innerText()).includes("进行中"));
  await page.locator(row + " > summary").click();
  await page.waitForSelector(row + "[open] .cs-body .think-text", { timeout: 5000 });
  const placed = await page.evaluate((sel) => {
    const node = document.querySelector(sel);
    const body = node ? node.querySelector(".cs-body").innerText : "";
    const outside = [...document.querySelectorAll(".chat .think-text")]
      .filter((text) => !text.closest(".cs-node")).length;
    return { open: node ? node.open : false, body: body.slice(0, 80), outside };
  }, row);
  check("打开后流里的思考落在这一行里",
    placed.open && placed.body.includes("先确认白名单报错的量级"), JSON.stringify(placed));
  checkEqual("没有浮在调用行外的实时块", placed.outside, 0);
  check("无 console error", errors.length === 0, errors.join(" | "));
  await context.close();
});

/* ---------- a refresh while the turn is live keeps its call rows ---------- */
await run("live: a refreshed record keeps the call rows and one answer", async () => {
  // The page opened with a turn whose call summary was still empty; the stream
  // then filled it (thinking, one tool, the reply). A tab switch re-reads the
  // session and gets the folded page, whose summary carries the call the
  // events no longer do. Both readings have to paint the same block: the call
  // row and one answer, never a second reply labelled as the turn's own.
  const { context, page, errors } = await newPage(browser, { stream: true });
  await page.goto(`${base}/s/fs_live_refresh`);
  await page.waitForSelector(".chat .cs-node", { state: "attached", timeout: 8000 });
  await page.waitForFunction(
    () => document.querySelectorAll(".chat .ut-answer").length === 1,
    null,
    { timeout: 8000 },
  );

  await page.click('.seg button[data-mode="overview"]');
  await page.waitForSelector('.seg button[data-mode="overview"][aria-selected="true"]', { timeout: 5000 });
  await page.click('.seg button[data-mode="chat"]');
  await page.waitForSelector(".chat .cs-node", { state: "attached", timeout: 8000 });
  await page.waitForTimeout(900);

  checkEqual("刷新后调用行还在", await page.locator(".chat .cs-node").count(), 1);
  checkEqual("答复只出现一次", await page.locator(".chat .ut-answer").count(), 1);
  checkEqual("不再多出一份回合答复", await page.locator(".chat .turn").count(), 0);
  const answer = await page.locator(".chat .ut-answer").innerText();
  check("答复仍是同一条", answer.includes("结论：这次失败来自旧缓存。"), answer);
  check("无 console error", errors.length === 0, errors.join(" | "));
  await context.close();
});

/* ---------- thinking folds into one process block ---------- */
await run("turn: a call body shows its thinking and its tools in order", async () => {
  // The call row is the fold now: opening it shows what the model thought and
  // what it ran, in the order it happened, without a second summary in between.
  const { context, page, errors } = await newPage(browser, {});
  await page.goto(`${base}/s/fs_reasoning`);
  await page.waitForSelector(".chat .cs-node", { state: "attached", timeout: 5000 });

  await page.locator(".chat .cs-node > summary").first().click();
  await page.waitForSelector(".chat .cs-node[open] .cs-body .think-text", { state: "attached", timeout: 5000 });
  const body = page.locator(".chat .cs-node[open] .cs-body").first();
  await body.waitFor({ state: "attached", timeout: 5000 });
  const inner = await body.evaluate((node) => {
    const first = node.querySelector(".think-text.md");
    const firstP = first && first.querySelector(":scope > p");
    return {
      texts: Array.from(node.querySelectorAll(".think-text")).map((t) => t.textContent.trim().slice(0, 20)),
      toolGroups: node.querySelectorAll(".tool-group").length,
      nestedDetails: node.querySelectorAll("details.tool-group").length,
      thinkMarkdown: Boolean(firstP) && getComputedStyle(firstP).display === "inline",
    };
  });
  check("调用体里有两段思考文字", inner.texts.length === 2, JSON.stringify(inner.texts));
  check("两段思考都在", inner.texts.some((t) => t.includes("ls -la")) && inner.texts.some((t) => t.includes("再看看")),
    JSON.stringify(inner.texts));
  check("思考按 markdown 渲染且首段与标签同行", inner.thinkMarkdown, JSON.stringify(inner));
  check("调用体里有两个工具组，且工具组自己还能展开", inner.toolGroups === 2 && inner.nestedDetails === 2,
    JSON.stringify(inner));

  // The answer is the block's conclusion: it stays outside the call body.
  const outside = await page.evaluate(() => {
    const body = document.querySelector(".chat .cs-node[open] .cs-body");
    return Array.from(document.querySelectorAll(".chat .msg.from-agent"))
      .filter((m) => !body.contains(m)).length;
  });
  check("回答留在调用之外", outside >= 1, String(outside));

  check("展开后能看到思考全文",
    (await body.innerText()).includes("ls -la"),
    (await body.innerText()).slice(0, 60));
  check("思考过程无 console error", errors.length === 0, errors.join(" | "));
  await context.close();
});

/* ---------- a pending question and the composer ---------- */
await run("ask: a question card leaves the composer usable, and says so", async () => {
  const { context, page, errors } = await newPage(browser, {});
  await page.goto(`${base}/s/fs_ask`);
  await page.waitForSelector(".ask-card", { timeout: 5000 });

  // The card is a structured answer, not a lock: the composer still sends.
  checkEqual("表单出现时输入框仍可用", await page.locator(".composer-input").isDisabled(), false);
  const placeholder = await page.locator(".composer-input").getAttribute("placeholder");
  check("输入框说明可以用文字回答", placeholder.includes("回答"), placeholder);

  // "等待你输入" is what every turn ends with; the card and the composer already say it.
  const outcomes = await page.locator(".chat .turn-outcome").allInnerTexts();
  check("普通回合不再写等待你输入",
    outcomes.every((text) => !text.includes("等待你输入")), outcomes.join(" | "));

  await page.fill(".composer-input", "repo: repo-a, version: v9.9.9");
  await page.click(".composer-send");
  await page.waitForSelector(".ask-card.ask-done", { timeout: 5000 });
  checkEqual("用文字回答后表单收起", await page.locator(".ask-card.ask-done").count(), 1);
  checkEqual("表单控件不再可填", await page.locator(".ask-input").first().isDisabled(), true);
  const status = await page.locator(".ask-status").first().innerText();
  check("表单说明已用文字回答", status.includes("文字回答"), status);
  check("无 console error", errors.length === 0, errors.join(" | "));
  await context.close();
});

/* ---------- run board: outline + detail ---------- */
await run("run: the board is an outline, a team opens its own detail", async () => {
  // The old header described the configuration ("配置 5 个 team / 6 个 agent ·
  // 当前没有在跑的 team 或 agent") instead of the board, and every member sat on
  // the canvas, which made a five-team flow unreadable.
  const { context, page, errors } = await newPage(browser, {});
  await page.goto(`${base}/s/fs_single_agent`);
  await page.waitForSelector(".seg button[data-mode='run']", { timeout: 5000 });
  await page.click(".seg button[data-mode='run']");
  await page.waitForSelector(".run-canvas .run-node", { timeout: 5000 });

  const toolbar = await page.locator(".run-toolbar").innerText();
  check("不再复述配置总量", !toolbar.includes("配置") && !toolbar.includes("个 agent"), toolbar);
  check("给出状态与图例",
    !toolbar.includes("空闲") && toolbar.includes("运行中"), toolbar);
  check("图例区分成员类型", await page.locator(".run-legend .run-kind.k-agent").count() === 1);

  // Composition, not a call list: the node says what the team is made of.
  const nodeText = await page.locator(".run-canvas .run-node").first().innerText();
  check("节点标出成员构成", /\d+ agent/.test(nodeText), nodeText.replace(/\n/g, " "));

  checkEqual("一开始没有打开详情", await page.locator(".run-detail").count(), 0);

  // A team's calls are wired: the one that waits on another sits to its right,
  // joined by an edge — a list of names cannot say that.
  await page.locator('.run-node[data-team="fixer"]').click();
  await page.waitForSelector(".run-detail .team-canvas", { timeout: 3000 });
  checkEqual("详情画出 team 内部节点", await page.locator(".team-canvas .team-node").count(), 2);
  checkEqual("依赖关系画成连线", await page.locator(".team-canvas .run-edge").count(), 1);
  // Down-then-across: a dependency sits above the call that waits for it.
  const patchY = await page.locator('.team-node[data-call="patch"]').evaluate((n) => n.getBoundingClientRect().y);
  const slotY = await page.locator('.team-node[data-call="slot"]').evaluate((n) => n.getBoundingClientRect().y);
  check("被依赖的 call 在上方", patchY < slotY, patchY + " vs " + slotY);
  checkEqual("有依赖时不再复述依赖文字", await page.locator(".team-caption").count(), 0);

  const callKind = page.locator('.team-node[data-call="patch"] .run-kind');
  check("节点标出 call 类型",
    (await callKind.getAttribute("title")) === "agent" &&
    (await callKind.getAttribute("aria-label")) === "agent" &&
    !(await page.locator('.team-node[data-call="patch"]').innerText()).includes("agent"),
    await callKind.evaluate((node) => node.outerHTML));

  // A team with one call is a single box; none of its calls declare depends_on.
  await page.locator('.run-node[data-team="desk"]').click();
  await page.waitForSelector(".team-canvas", { timeout: 3000 });
  check("单 call 的 team 只画一个节点",
    await page.locator(".team-canvas .team-node").count() === 1);
  check("没有依赖时说并行",
    (await page.locator(".team-caption").innerText()).includes("并行"),
    await page.locator(".team-caption").innerText());

  await page.click(".run-detail-close");
  checkEqual("可以关掉详情", await page.locator(".run-detail").count(), 0);
  check("运行板无 console error", errors.length === 0, errors.join(" | "));
  await context.close();
});

/* ---------- 概览 and 原始 are not coupled ---------- */
await run("overview: opening an event does not take over the tabs", async () => {
  // The timeline used to switch to 原始 by setting aria-pressed while the tab bar
  // reads aria-selected, so two tabs looked active and the summary was gone.
  const { context, page, errors } = await newPage(browser, {});
  await page.goto(`${base}/s/fs_single_agent`);
  await page.waitForSelector(".seg button[data-mode='overview']", { timeout: 5000 });
  await page.click(".seg button[data-mode='overview']");
  await page.waitForSelector(".timeline .bar i", { timeout: 5000 });

  const selected = () => page.evaluate(() => Array.from(
    document.querySelectorAll(".seg button[aria-selected='true']")).map((b) => b.getAttribute("data-mode")));
  checkEqual("概览只有一个激活的 tab", (await selected()).join(","), "overview");

  await page.locator(".timeline .bar i").nth(3).click();
  await page.waitForSelector(".event-detail", { timeout: 3000 });
  checkEqual("点事件后仍然只有一个激活的 tab", (await selected()).join(","), "overview");
  check("事件详情就地展开", await page.locator(".event-detail").isVisible());
  check("概览内容还在", await page.locator(".kpi").isVisible());

  const detail = await page.locator(".event-detail").innerText();
  check("详情给出序号与类型", /#\d+/.test(detail) && detail.includes("session."), detail.slice(0, 60));

  await page.click(".event-detail-link");
  await page.waitForSelector(".raw-view", { timeout: 5000 });
  checkEqual("跳到原始后只有一个激活的 tab", (await selected()).join(","), "raw");
  check("原始视图列出事件", await page.locator(".raw-view tbody tr").count() > 0);
  check("概览与原始无 console error", errors.length === 0, errors.join(" | "));
  await context.close();
});

/* ---------- markdown: inline styles and images ---------- */
await run("markdown: bold renders, images load from the workspace and are bounded", async () => {
  const { context, page, state, errors } = await newPage(browser, {});
  // Remote sources are usable as written, so the page fetches them itself; the
  // bytes come from a stubbed origin instead of the public network.
  const remotePng = Buffer.from(
    "iVBORw0KGgoAAAANSUhEUgAAAAQAAAAICAIAAABRUclSAAAAEUlEQVR4nGP4z8AARwy04wAAmiIf4YQYTyoAAAAASUVORK5CYII=",
    "base64");
  await context.route("https://example.com/**",
    (route) => route.fulfill({ status: 200, contentType: "image/png", body: remotePng }));
  await page.goto(`${base}/s/fs_images`);
  await page.waitForSelector(".chat .md", { state: "attached", timeout: 5000 });
  await openTimeline(page);

  const lastTurn = page.locator(".chat .turn").last();
  checkEqual("加粗渲染成 strong", (await lastTurn.locator(".md strong").first().innerText()).trim(), "加粗");
  checkEqual("斜体渲染成 em", (await lastTurn.locator(".md em").first().innerText()).trim(), "斜体");

  // A workspace path cannot be an <img src>: the token travels in a header, so the
  // bytes come through apiFetch and become an object URL.
  await page.waitForSelector(".chat .md-img", { state: "attached", timeout: 5000 });
  const workspaceImage = await page.evaluate(() => {
    const img = Array.from(document.querySelectorAll(".chat .md-img"))
      .find((node) => node.title === "./shot.png");
    if (!img) { return null; }
    return { src: img.getAttribute("src"), maxHeight: getComputedStyle(img).maxHeight };
  });
  check("工作区图片走预览接口", state.previewPaths.includes("./shot.png"), state.previewPaths.join(" | "));
  check("工作区图片渲染成 blob", Boolean(workspaceImage) && workspaceImage.src.startsWith("blob:"),
    workspaceImage ? workspaceImage.src.slice(0, 40) : "missing");
  checkEqual("图片高度被限制", workspaceImage.maxHeight, "360px");

  // Remote sources are usable as written.
  const remote = await page.evaluate(() => {
    const img = Array.from(document.querySelectorAll(".chat .md-img"))
      .find((node) => node.getAttribute("src") === "https://example.com/remote.png");
    return Boolean(img);
  });
  check("外链图片直连", remote);

  /* Clicking the image is how a reader asks for 1:1 inside the panel; a
   * double-click is how they ask for it on the whole window. */
  await page.locator(".chat .md-img").first().click();
  await page.waitForSelector(".p-stage .p-img", { timeout: 5000 });
  await page.locator(".p-stage .p-img").click();
  check("单击在面板内切到 1:1",
    await page.locator(".p-stage.actual").count() === 1);

  checkEqual("面板没有全屏按钮",
    await page.locator('.p-imgbar .p-imgstep[title="\u5168\u5c4f\u67e5\u770b"]').count(), 0);

  await page.locator(".p-stage .p-img").dispatchEvent("dblclick");
  await page.waitForSelector(".photo-viewer", { timeout: 3000 });
  checkEqual("双击进入全屏预览", await page.locator(".photo-viewer").count(), 1);
  await page.keyboard.press("Escape");
  await page.waitForSelector(".photo-viewer", { state: "detached", timeout: 3000 });

  // A path link is not an outbound link: it opens the panel beside the
  // conversation, the same door the image uses.
  const fileLink = page.locator(".chat .md-file-link").first();
  checkEqual("文件链接不带 target", await fileLink.getAttribute("target"), null);
  await fileLink.click();
  await page.waitForSelector("#preview:not([hidden])", { timeout: 5000 });
  check("点击文件链接请求预览接口", state.previewPaths.includes("./docs/note.md"), state.previewPaths.join(" | "));
  check("右侧面板打开", await page.locator("#preview").isVisible());

  // A path that cannot be served says so instead of leaving a broken icon.
  // The unreachable remote image also fails, and which of the two lands first
  // is a race; the assertion is about the missing workspace path, so it names
  // that one instead of taking whichever row arrived first.
  await page.waitForSelector('.chat .md-img-error:has-text("./missing.png")',
    { state: "attached", timeout: 5000 });
  const failure = await page.locator('.chat .md-img-error:has-text("./missing.png")').first().innerText();
  check("缺失图片给出原因", failure.includes("./missing.png"), failure);
  // The 404 for ./missing.png is the case under test; the browser logs it anyway.
  const unexpected = errors.filter((text) => !text.includes("404"));
  check("图片渲染无意外 console error", unexpected.length === 0, unexpected.join(" | "));
  await context.close();
});

/* ---------- preview: a step is a navigation, in the panel and full screen ---------- */
await run("preview: the picture on screen is the one the address names", async () => {
  const { context, page, errors } = await newPage(browser, {});
  await page.goto(`${base}/s/fs_images`);
  await page.waitForSelector(".chat .md", { state: "attached", timeout: 5000 });
  await openTimeline(page);

  await page.locator(".chat .md-img").first().click();
  await page.waitForSelector(".p-stage .p-img", { timeout: 5000 });
  checkEqual("面板列出同目录的两张图",
    (await page.locator(".p-imgcount").innerText()).trim(), "1 / 2");
  checkEqual("地址指向正在看的图",
    new URL(page.url()).searchParams.get("preview"), "shot.png");

  await page.locator(".p-imgbar .p-imgstep.next").click();
  await page.waitForFunction(() => {
    const img = document.querySelector(".p-stage .p-img");
    return img && img.alt === "frame.png";
  }, null, { timeout: 3000 });
  checkEqual("左右切换更新地址",
    new URL(page.url()).searchParams.get("preview"), "frame.png");
  checkEqual("切换后面板头部也跟着换",
    (await page.locator(".p-head .fname").innerText()).trim(), "frame.png");

  // A refresh has to land on the picture the reader stepped to, not back on
  // the one the panel was opened with.
  await page.reload();
  await page.waitForFunction(() => {
    const img = document.querySelector(".p-stage .p-img");
    return img && img.alt === "frame.png";
  }, null, { timeout: 5000 });
  checkEqual("刷新回到切换后的那张",
    await page.locator(".p-stage .p-img").getAttribute("alt"), "frame.png");

  // Full screen steps through the same album, and the panel follows so closing
  // the overlay leaves the reader where the album actually is.
  await page.locator(".p-stage .p-img").dispatchEvent("dblclick");
  await page.waitForSelector(".photo-viewer", { timeout: 3000 });
  checkEqual("全屏显示当前这张",
    await page.locator(".photo-viewer img").getAttribute("alt"), "frame.png");
  checkEqual("全屏显示它在相册里的位置",
    (await page.locator(".photo-count").innerText()).trim(), "2 / 2");

  await page.keyboard.press("ArrowRight");
  await page.waitForFunction(() => {
    const img = document.querySelector(".photo-viewer img");
    return img && img.alt === "shot.png";
  }, null, { timeout: 3000 });
  checkEqual("全屏切换也更新地址",
    new URL(page.url()).searchParams.get("preview"), "shot.png");
  // The panel follows the album asynchronously: the full-screen picture moves
  // first, and the panel re-reads the file the overlay landed on.
  await page.waitForFunction(() => {
    const img = document.querySelector(".p-stage .p-img");
    return img && img.alt === "shot.png";
  }, null, { timeout: 5000 });

  await page.keyboard.press("Escape");
  await page.waitForSelector(".photo-viewer", { state: "detached", timeout: 3000 });
  checkEqual("关闭全屏后面板停在同一张",
    await page.locator(".p-stage .p-img").getAttribute("alt"), "shot.png");
  // The fixture's ./missing.png 404s while the record renders; that is not
  // what this case is about.
  const unexpected = errors.filter((text) => !text.includes("404"));
  check("相册切换无意外 console error", unexpected.length === 0, unexpected.join(" | "));
  await context.close();
});

/* ---------- preview: a step crosses viewers, and the crumb names the file's own folder ---------- */
await run("preview: steps walk every file in the folder, whatever the viewer", async () => {
  const { context, page, errors } = await newPage(browser, {});
  await page.goto(`${base}/s/fs_images?preview=./mix/a.txt`);
  await page.waitForSelector(".p-code", { timeout: 5000 });
  checkEqual("起点是文本文件", (await page.locator(".p-head .fname").innerText()).trim(), "a.txt");

  await page.locator(".p-head .p-step-next").click();
  await page.waitForSelector(".p-stage .p-img", { timeout: 5000 });
  checkEqual("下一份是图片", (await page.locator(".p-head .fname").innerText()).trim(), "b.png");
  checkEqual("图片栏数的是目录里的文件",
    (await page.locator(".p-imgcount").innerText()).trim(), "2 / 3");

  await page.locator(".p-head .p-step-next").click();
  await page.waitForFunction(() => {
    const name = document.querySelector(".p-head .fname");
    return name && name.textContent.trim() === "c.md";
  }, null, { timeout: 5000 });
  checkEqual("再下一份回到文本", (await page.locator(".p-head .fname").innerText()).trim(), "c.md");
  checkEqual("地址跟着走",
    new URL(page.url()).searchParams.get("preview"), "./mix/c.md");

  await page.keyboard.press("ArrowLeft");
  await page.waitForSelector(".p-stage .p-img", { timeout: 5000 });
  checkEqual("← 回到上一份图片", (await page.locator(".p-head .fname").innerText()).trim(), "b.png");

  const unexpected = errors.filter((text) => !text.includes("404"));
  check("跨类型切换无意外 console error", unexpected.length === 0, unexpected.join(" | "));
  await context.close();
});

await run("preview: the crumb names the folder the open file is in", async () => {
  const { context, page, errors } = await newPage(browser, {});
  await page.goto(`${base}/s/fs_images?preview=./docs/note.md`);
  await page.waitForSelector(".p-crumb", { timeout: 5000 });
  checkEqual("面包屑是文件所在目录",
    (await page.locator(".p-crumb .nm").innerText()).trim(), "docs");

  // Clicking a file in another folder used to keep the old crumb above it.
  await page.locator(".chat .md-img").first().click();
  await page.waitForFunction(() => {
    const name = document.querySelector(".p-head .fname");
    return name && name.textContent.trim() === "shot.png";
  }, null, { timeout: 5000 });
  const crumb = (await page.locator(".p-crumb .nm").innerText()).trim();
  check("面包屑跟着文件换目录", crumb !== "docs", crumb);

  const unexpected = errors.filter((text) => !text.includes("404"));
  check("目录切换无意外 console error", unexpected.length === 0, unexpected.join(" | "));
  await context.close();
});

/* ---------- preview: documents have a reading layout and a source one ---------- */
await run("preview: markdown, html and svg open laid out and switch to source", async () => {
  const { context, page, state, errors } = await newPage(browser, {});
  await page.goto(`${base}/s/fs_images?preview=./docs/note.md`);
  await page.waitForSelector(".p-read .md", { timeout: 5000 });
  checkEqual("markdown 默认阅读版式", (await page.locator(".p-read .md h1").first().innerText()).trim(), "文档标题");
  checkEqual("阅读版式没有行号", await page.locator(".p-gutter").count(), 0);
  checkEqual("阅读版式请求带 mode=read", state.previewModes[state.previewModes.length - 1], "read");

  await page.locator(".p-foot .p-more").click();
  await page.waitForSelector(".p-code", { timeout: 5000 });
  check("切到源码后不带 mode=read", state.previewModes[state.previewModes.length - 1] === "",
    state.previewModes.join(" | "));
  checkEqual("源码版式有行号", await page.locator(".p-gutter").count(), 1);
  check("源码版式显示 markdown 原文",
    (await page.locator(".p-pre code").innerText()).includes("# 文档标题"));

  // The choice is remembered per file, so reopening keeps the source view.
  await page.reload();
  await page.waitForSelector(".p-code", { timeout: 5000 });
  checkEqual("重新打开仍是源码", await page.locator(".p-read").count(), 0);

  // HTML renders in a sandboxed frame: scripts off, no same-origin.
  await page.goto(`${base}/s/fs_images?preview=./docs/page.html`);
  await page.waitForSelector(".p-html .p-frame", { timeout: 5000 });
  checkEqual("html 阅读版式用 iframe", await page.locator(".p-html iframe").count(), 1);
  checkEqual("iframe 沙箱不放开脚本与同源", await page.locator(".p-frame").getAttribute("sandbox"), "");
  check("iframe 载入文件内容", (await page.locator(".p-frame").getAttribute("src") || "").startsWith("blob:"));
  check("html 页面标注脚本已禁用", (await page.locator(".p-foot .p-badge").innerText()).includes("脚本已禁用"));
  const frame = page.frameLocator(".p-frame");
  await frame.locator("h1").waitFor({ state: "attached", timeout: 5000 });
  checkEqual("html 文档在沙箱里渲染", (await frame.locator("h1").innerText()).trim(), "页面标题");

  await page.locator(".p-foot .p-more").click();
  await page.waitForSelector(".p-code", { timeout: 5000 });
  check("html 源码版式显示标签", (await page.locator(".p-pre code").innerText()).includes("<h1>"));

  // SVG renders as a picture, not as source.
  await page.goto(`${base}/s/fs_images?preview=./docs/icon.svg`);
  await page.waitForSelector(".p-stage .p-img", { timeout: 5000 });
  checkEqual("svg 阅读版式是图片", await page.locator(".p-stage .p-img").getAttribute("alt"), "icon.svg");
  check("svg 图片来自阅读版式", (await page.locator(".p-stage .p-img").getAttribute("src") || "").startsWith("blob:"));
  checkEqual("svg 阅读版式不显示源码", await page.locator(".p-code").count(), 0);

  // A document above the reading size cap stays on the source window and says
  // why the reading layout is not offered.
  await page.goto(`${base}/s/fs_images?preview=./docs/big.md`);
  await page.waitForSelector(".p-code", { timeout: 5000 });
  checkEqual("超限文档回落到源码版式", await page.locator(".p-read").count(), 0);
  const readToggle = page.locator(".p-foot .p-more").first();
  checkEqual("超限文档的阅读按钮不可点", await readToggle.isDisabled(), true);
  check("超限文档说明原因", (await readToggle.getAttribute("title") || "").includes("2 MiB"));

  const unexpected = errors.filter((text) => !text.includes("404"));
  check("阅读版式无意外 console error", unexpected.length === 0, unexpected.join(" | "));
  await context.close();
});

/* ---------- markdown: mermaid flowcharts ---------- */
await run("markdown: a mermaid fence renders as a flowchart", async () => {
  const { context, page, errors } = await newPage(browser, {});
  await page.goto(`${base}/s/fs_mermaid`);
  await page.waitForSelector(".chat .md", { state: "attached", timeout: 5000 });
  await openTimeline(page);

  const answer = page.locator(".ut-answer .md").first();
  const diagrams = answer.locator(".md-mermaid");
  // A recognised fence draws inside the code-block chrome: the language label
  // and the copy button stay, and the source is no longer shown.
  checkEqual("支持的 mermaid 渲染成图", await diagrams.locator("svg").count(), 3);
  checkEqual("图块保留语言标签", (await diagrams.first().locator(".code-lang").innerText()).trim(), "mermaid");
  checkEqual("图块保留复制按钮", await diagrams.first().locator(".code-copy").count(), 1);
  checkEqual("图块不显示源码", await diagrams.locator("pre").count(), 0);

  // The first chart: four nodes and four links from the statements, including
  // an unspaced arrow and the dotted link with its label.
  const first = diagrams.nth(0);
  checkEqual("节点数量", await first.locator(".mm-node-text").count(), 4);
  checkEqual("边数量", await first.locator(".mm-edge").count(), 4);
  checkEqual("虚线边", await first.locator(".mm-edge.dotted").count(), 1);
  const labels = (await first.locator(".mm-node-text").allTextContents()).join("|");
  check("节点取方括号里的标签", labels.includes("Flow") && labels.includes("Agent call"), labels);
  checkEqual("边标签", (await first.locator(".mm-edge-label").textContent()).trim(), "SharedRecord");

  // The second chart: a diamond, a back edge that bows out and a self loop.
  const second = diagrams.nth(1);
  checkEqual("判断图节点", await second.locator(".mm-node-text").count(), 3);
  checkEqual("判断图边数", await second.locator(".mm-edge").count(), 4);
  check("菱形节点", await second.locator("polygon.mm-node-shape").count() === 1);

  // The third chart: BT puts the first node below the second.
  const bottomUp = await page.evaluate(() => {
    const svg = document.querySelectorAll(".ut-answer .md-mermaid svg")[2];
    if (!svg) { return null; }
    const texts = Array.from(svg.querySelectorAll(".mm-node-text"));
    const low = texts.find((node) => node.textContent.includes("Bottom"));
    const high = texts.find((node) => node.textContent.includes("Top"));
    if (!low || !high) { return null; }
    return { low: low.getBBox().y, high: high.getBBox().y };
  });
  check("BT 方向自下而上", Boolean(bottomUp) && bottomUp.low > bottomUp.high, JSON.stringify(bottomUp));

  // Every diagram, including the bowed back edge and the self loop, has to stay
  // inside its own viewBox: content clipped by the frame is lost silently.
  const painted = await page.evaluate(() => Array.from(
    document.querySelectorAll(".ut-answer .md-mermaid svg")).map((svg) => {
    const box = svg.getBBox();
    const viewBox = svg.viewBox.baseVal;
    return {
      right: Math.round(box.x + box.width), bottom: Math.round(box.y + box.height),
      width: Math.round(viewBox.width), height: Math.round(viewBox.height)
    };
  }));
  check("图形不超出 viewBox", painted.length === 3 &&
    painted.every((item) => item.right <= item.width + 1 && item.bottom <= item.height + 1),
    JSON.stringify(painted));

  // A mermaid block this renderer does not understand stays a code block, so
  // the reader sees `sequenceDiagram` rather than an empty frame.
  const fallback = answer.locator(".code-block:not(.md-mermaid)");
  checkEqual("不认识的语法退回代码块", await fallback.count(), 2);
  checkEqual("回退块保留语言标签", (await fallback.first().locator(".code-lang").innerText()).trim(), "mermaid");
  check("回退块保留源码", (await fallback.first().locator("pre code").textContent()).includes("sequenceDiagram"),
    await fallback.first().locator("pre code").textContent());
  check("普通代码块不受影响", (await fallback.last().locator("pre code").textContent()).includes("ls -la"));

  check("无 console error", errors.length === 0, errors.join(" | "));
  await context.close();
});

/* ---------- markdown and tool output render by kind ---------- */
await run("record: code, JSON and diffs render by kind", async () => {
  const { context, page, errors } = await newPage(browser, {});
  await page.goto(`${base}/s/fs_formats_demo`);
  await page.waitForSelector(".chat .cs-node", { state: "attached", timeout: 5000 });
  await openTimeline(page);

  // A fence the user pasted renders like the answer's own.
  checkEqual("用户消息里的围栏渲染成代码块",
    await page.locator(".msg.from-user .code-block").count(), 1);

  const answer = page.locator(".ut-answer");
  const blocks = answer.locator(".code-block");
  checkEqual("答复里的代码块数量", await blocks.count(), 5);
  const goBlock = blocks.filter({ hasText: "func main" }).first();
  check("代码块按语言高亮", await goBlock.locator("code .hljs-keyword").count() > 0);
  const diffBlock = blocks.filter({ hasText: "@@" }).first();
  check("diff 块标出新增行", await diffBlock.locator("code .hljs-addition").count() > 0);
  const jsonBlock = blocks.filter({ hasText: "\"ok\"" }).first();
  check("压缩 JSON 围栏展开成多行",
    (await jsonBlock.locator("code").textContent()).includes("\n  \"ok\": true"));
  const unknownBlock = blocks.filter({ hasText: "plain body" }).first();
  checkEqual("未知语言保留标签", (await unknownBlock.locator(".code-lang").innerText()).trim(), "weirdlang");

  const longBlock = blocks.filter({ hasText: "line 01 of the generated fixture" }).first();
  check("长代码块只显示开头", !(await longBlock.locator("code").textContent()).includes("line 70"));
  const longMore = longBlock.locator(".code-more");
  check("长代码块给出剩余行数", (await longMore.innerText()).includes("还有 40 行"),
    await longMore.innerText());
  await longMore.click();
  check("展开后显示全文", (await longBlock.locator("code").textContent()).includes("line 70"));

  checkEqual("表格可横向滚动", await answer.locator(".md-table-wrap").count(), 1);
  check("表格对齐写出", await answer.locator(".md-align-right").count() > 0 &&
    await answer.locator(".md-align-center").count() > 0);
  check("目录路径可点开文件浏览",
    await answer.locator("code.path-link").filter({ hasText: "docs/" }).count() === 1);

  // Tools: arguments by what the tool does, output by what came back.
  await page.locator(".chat .tool-group").evaluateAll((nodes) => nodes.forEach((node) => { node.open = true; }));
  await page.locator(".chat .tool").evaluateAll((nodes) => nodes.forEach((node) => { node.open = true; }));

  const jsonTool = page.locator(".chat .tool").filter({ hasText: "cat data.json" }).first();
  check("JSON 输出格式化并高亮",
    (await jsonTool.locator("pre.out").textContent()).includes("\"name\": \"alpha\"") &&
    await jsonTool.locator("pre.out .hljs-attr").count() > 0);

  const readTool = page.locator(".chat .tool").filter({ hasText: "src/main.go" }).first();
  checkEqual("Read 摘要显示路径", (await readTool.locator(".arg").first().textContent()).trim(), "src/main.go");
  checkEqual("Read 行给出打开按钮", await readTool.locator(".tool-open").count(), 1);
  check("Read 行范围写明", (await readTool.locator(".tool-meta").first().textContent()).includes("行 1–120"),
    await readTool.locator(".tool-meta").first().textContent());
  check("Read 输出按扩展名高亮", await readTool.locator("pre.out .hljs-keyword").count() > 0);

  const diffTool = page.locator(".chat .tool").filter({ hasText: "git diff" }).first();
  check("diff 输出标出新增行", await diffTool.locator("pre.out .hljs-addition").count() > 0);

  const longTool = page.locator(".chat .tool").filter({ hasText: "tail -n 200" }).first();
  check("长输出默认折叠", !(await longTool.locator("pre.out").textContent()).includes("worker 150 processed"));
  const outMore = longTool.locator(".out-more");
  const moreText = await outMore.innerText();
  check("折叠行注明剩余行数与体积", moreText.includes("还有 110 行") && moreText.includes("~"), moreText);
  await outMore.click();
  check("展开后输出全文", (await longTool.locator("pre.out").textContent()).includes("worker 150 processed"));
  const longNotes = await longTool.locator(".tool-notes").textContent();
  check("工具结果标出退出码与截断", longNotes.includes("退出码 2") && longNotes.includes("输出已截断"), longNotes);

  const replTool = page.locator(".chat .tool").filter({ hasText: "REPL" }).first();
  checkEqual("REPL 代码参数用 javascript 块",
    await replTool.locator(".tool-args .code-lang").first().innerText(), "javascript");
  check("REPL 摘要取首行", (await replTool.locator(".arg").first().textContent()).startsWith("const r = tools.Bash"));
  check("REPL 标出步骤数", (await replTool.locator(".tool-notes").textContent()).includes("步骤 2"));

  checkEqual("每个工具输出都有复制按钮", await page.locator(".chat .tool .tool-copy").count(), 5);
  const rawReply = page.locator("details.raw-reply");
  check("原始输出 JSON 高亮",
    (await rawReply.locator("pre").innerHTML()).includes("hljs-attr") &&
    (await rawReply.locator("pre").textContent()).includes("intent_hint"));

  check("无 console error", errors.length === 0, errors.join(" | "));
  await context.close();
});

/* ---------- a long call body scrolls inside its own box ---------- */
await run("record: a long call body is capped and keeps its scroll across repaints", async () => {
  // One call's body can run to tens of thousands of pixels; capped to the
  // viewport it scrolls in place, and the repaint the stream causes leaves the
  // reader where they were instead of back at the top of the thought.
  streamStartDelayMs = 800;
  const { context, page, errors } = await newPage(browser, { stream: true });
  try {
    await page.goto(`${base}/s/fs_formats_demo`);
    await page.waitForSelector(".chat .cs-node", { state: "attached", timeout: 5000 });

    await page.locator(".chat .cs-node > summary").first().click();
    await page.waitForSelector(".chat .cs-node[open] .cs-body", { timeout: 5000 });
    await page.locator(".chat .cs-node[open] .tool-group")
      .evaluateAll((nodes) => nodes.forEach((node) => { node.open = true; }));
    await page.locator(".chat .cs-node[open] .tool")
      .evaluateAll((nodes) => nodes.forEach((node) => { node.open = true; }));

    const capped = await page.evaluate(() => {
      const body = document.querySelector(".chat .cs-node[open] .cs-body");
      const limit = Math.min(window.innerHeight * 0.5, 480);
      return {
        client: Math.round(body.clientHeight), scroll: Math.round(body.scrollHeight),
        limit: Math.round(limit), overflow: getComputedStyle(body).overflowY,
      };
    });
    check("展开的调用体限高在视口内", capped.client <= capped.limit + 1, JSON.stringify(capped));
    check("超出高度的内容在框内滚动",
      capped.scroll > capped.client && capped.overflow === "auto", JSON.stringify(capped));

    await page.evaluate(() => {
      const body = document.querySelector(".chat .cs-node[open] .cs-body");
      body.scrollTop = 300;
    });
    const scrolled = await page.evaluate(() =>
      Math.round(document.querySelector(".chat .cs-node[open] .cs-body").scrollTop));
    check("可以滚到框内中段", scrolled >= 250, String(scrolled));

    await page.waitForFunction(() => {
      const body = document.querySelector(".chat .cs-node[open] .cs-body");
      return Boolean(body) && body.innerText.includes("流式到达");
    }, null, { timeout: 8000 });
    const kept = await page.evaluate(() =>
      Math.round(document.querySelector(".chat .cs-node[open] .cs-body").scrollTop));
    check("流式重绘后停在原处", kept >= 250, String(kept));
    check("无 console error", errors.length === 0, errors.join(" | "));
  } finally {
    await context.close();
    streamStartDelayMs = 0;
  }
});

/* ---------- a call body reads from its end while the call runs ---------- */
await run("live: a call body opens at the bottom and follows new output", async () => {
  // A capped call body is read like the transcript: from the end. Opening it
  // lands at the bottom and output arriving while the call runs keeps it there.
  streamStartDelayMs = 800;
  const { context, page, errors } = await newPage(browser, { stream: true });
  try {
    await page.goto(`${base}/s/fs_formats_demo`);
    await page.waitForSelector(".chat .cs-node", { state: "attached", timeout: 5000 });
    await page.locator(".chat .cs-node > summary").first().click();
    await page.waitForSelector(".chat .cs-node[open] .cs-body", { timeout: 5000 });
    await page.waitForTimeout(200);

    const opened = await page.evaluate(() => {
      const body = document.querySelector(".chat .cs-node[open] .cs-body");
      return {
        height: Math.round(body.scrollHeight),
        distance: Math.round(body.scrollHeight - body.scrollTop - body.clientHeight),
        scrollable: body.scrollHeight > body.clientHeight,
      };
    });
    check("展开的调用体打开就在底部", opened.scrollable && opened.distance <= 24, JSON.stringify(opened));

    await page.waitForFunction(() => {
      const body = document.querySelector(".chat .cs-node[open] .cs-body");
      return Boolean(body) && body.innerText.includes("流式到达");
    }, null, { timeout: 8000 });
    const followed = await page.evaluate(() => {
      const body = document.querySelector(".chat .cs-node[open] .cs-body");
      return {
        height: Math.round(body.scrollHeight),
        distance: Math.round(body.scrollHeight - body.scrollTop - body.clientHeight),
      };
    });
    check("运行中追加内容后仍贴着底部", followed.distance <= 24, JSON.stringify(followed));
    check("新内容撑高了调用体", followed.height > opened.height,
      JSON.stringify(opened) + " -> " + JSON.stringify(followed));
    check("无 console error", errors.length === 0, errors.join(" | "));
  } finally {
    await context.close();
    streamStartDelayMs = 0;
  }
});

/* ---------- sidebar: three states, not two ---------- */
await run("sidebar: a session says whether it is running, waiting, or at rest", async () => {
  // The list derived "active" from "the last turn has an awaiting value", and
  // every turn ends with one -- so every row was a blue dot forever.
  const { context, page, errors } = await newPage(browser, {});
  await page.goto(`${base}/s/fs_single_agent`);
  await page.waitForSelector(".sidebar .row", { timeout: 5000 });

  const rows = await page.evaluate(() => Array.from(document.querySelectorAll(".sidebar .row")).map((row) => ({
    id: row.getAttribute("data-id"),
    state: row.getAttribute("data-state"),
    dot: row.querySelector(".dot").className,
    label: (row.querySelector(".row-state") || {}).textContent || "",
  })));
  const byID = {};
  rows.forEach((row) => { byID[row.id] = row; });

  checkEqual("执行结束的会话是 done", byID["fs_single_agent"].state, "done");
  check("执行结束不带状态字", byID["fs_single_agent"].label === "", byID["fs_single_agent"].label);
  checkEqual("执行中的会话是 running", byID["fs_multi_agent"].state, "running");
  checkEqual("执行中标出文字", byID["fs_multi_agent"].label, "执行中");
  checkEqual("等待确认的会话是 waiting", byID["fs_ask"].state, "waiting");
  checkEqual("等待确认标出文字", byID["fs_ask"].label, "等待确认");
  checkEqual("三种状态三种点", new Set(rows.map((row) => row.dot)).size, 3);
  check("无 console error", errors.length === 0, errors.join(" | "));

  await context.close();
});

/* ---------- sidebar: refreshing rows does not rebuild the rail ---------- */
await run("sidebar: a finished turn updates its row in place", async () => {
  streamServed = false;
  const { context, page, state, errors } = await newPage(browser, { stream: true });
  await page.goto(`${base}/s/fs_single_agent`);
  await page.waitForSelector('.side-rows .row[data-id="fs_single_agent"]', { timeout: 8000 });

  // Keep hold of the nodes the reader is looking at: a rebuilt rail swaps them
  // and stays empty until its request lands, which is the flash seen at every
  // finished turn and Team turn.
  await page.evaluate(() => {
    const rows = document.querySelector(".side-rows");
    const row = rows.querySelector('.row[data-id="fs_single_agent"]');
    window.__rail = { rows, search: document.querySelector(".side-search"), row };
    row.__kept = true;
  });

  await page.waitForFunction(() =>
    document.querySelectorAll(".cs-state.run, .cs-running").length === 0 &&
    !document.body.classList.contains("turn-active"), null, { timeout: 9000 });

  // The list now reports a state the row was not drawn with (it was at rest,
  // so it has no label node yet). The poll that reads it has to patch the row,
  // not replace it.
  state.sessionStates = { fs_single_agent: "waiting" };
  await page.waitForFunction(() => {
    const row = document.querySelector('.side-rows .row[data-id="fs_single_agent"]');
    const badge = row && row.querySelector(".row-state");
    return Boolean(row) && row.getAttribute("data-state") === "waiting" &&
      Boolean(badge) && badge.textContent.includes("\u7b49\u5f85\u786e\u8ba4");
  }, null, { timeout: 9000 });

  const after = await page.evaluate(() => {
    const rows = document.querySelector(".side-rows");
    const row = rows && rows.querySelector('.row[data-id="fs_single_agent"]');
    return {
      sameRows: rows === window.__rail.rows,
      sameSearch: document.querySelector(".side-search") === window.__rail.search,
      sameRow: row === window.__rail.row,
      kept: Boolean(row && row.__kept),
      state: row ? row.getAttribute("data-state") : "",
      label: (row && row.querySelector(".row-state") || {}).textContent || "",
    };
  });
  check("刷新后列表容器未被重建", after.sameRows);
  check("刷新后搜索框未被替换", after.sameSearch);
  check("刷新后会话行仍是同一节点", after.sameRow && after.kept);
  checkEqual("行状态跟着列表走", after.state, "waiting");
  check("行原地补出状态文字", after.label.includes("\u7b49\u5f85\u786e\u8ba4"), after.label);
  check("无 console error", errors.length === 0, errors.join(" | "));
  await context.close();
});

/* ---------- stream: a quiet connection is reconnected by the watchdog ---------- */
await run("stream: a connection that goes quiet is reconnected", async () => {
  // A half-open connection never errors and never ends, so the page used to sit
  // on it forever: no error, no retry, no events. The page counts a stream that
  // has been silent past the heartbeat window as dead and opens a new one.
  const { context, page, errors } = await newPage(browser, { hungStream: true });
  await page.clock.install();
  const streamRequests = [];
  page.on("request", (request) => {
    if (request.url().includes("/api/sessions/fs_hung_stream/stream")) { streamRequests.push(request.url()); }
  });
  await page.goto(`${base}/s/fs_hung_stream`);
  await page.waitForSelector(".chat .cs-node", { timeout: 5000 });
  await page.waitForTimeout(300);
  const opened = streamRequests.length;
  await page.clock.runFor(60000);
  await page.waitForTimeout(600);
  check("静默超时后重新建流", streamRequests.length > opened,
    "建流次数 " + opened + " -> " + streamRequests.length);
  check("无 console error", errors.length === 0, errors.join(" | "));
  await context.close();
});

/* ---------- sidebar: the workspace stream replaces polling ---------- */
await run("sidebar: workspace stream pushes row changes without polling", async () => {
  const { context, page, state, errors } = await newPage(browser, { stateStream: true });
  await page.goto(`${base}/`);
  await page.waitForSelector('.side-rows .row[data-id="fs_single_agent"]', { timeout: 8000 });

  await page.evaluate(() => {
    const rows = document.querySelector(".side-rows");
    const row = rows.querySelector('.row[data-id="fs_single_agent"]');
    window.__rail = { rows, search: document.querySelector(".side-search"), row };
    row.__kept = true;
  });

  // The fixture sends a snapshot on connect, then one row that moved: two
  // turns done and the session now waiting for an answer.
  await page.waitForFunction(() => {
    const row = document.querySelector('.side-rows .row[data-id="fs_single_agent"]');
    return Boolean(row) && row.getAttribute("data-state") === "waiting";
  }, null, { timeout: 8000 });
  await page.waitForTimeout(400);

  const after = await page.evaluate(() => {
    const rows = document.querySelector(".side-rows");
    const row = rows && rows.querySelector('.row[data-id="fs_single_agent"]');
    return {
      sameRows: rows === window.__rail.rows,
      sameSearch: document.querySelector(".side-search") === window.__rail.search,
      sameRow: row === window.__rail.row,
      kept: Boolean(row && row.__kept),
      state: row ? row.getAttribute("data-state") : "",
      meta: row ? row.querySelector(".meta").textContent : "",
    };
  });
  check("推送更新不重建列表容器", after.sameRows);
  check("推送更新不替换搜索框", after.sameSearch);
  check("推送更新保留同一行节点", after.sameRow && after.kept);
  checkEqual("行状态跟着推送走", after.state, "waiting");
  check("行计数跟着推送更新", after.meta.includes("2 \u8f6e"), after.meta);
  check("连接状态流后不再轮询状态接口", state.stateRequests === 0,
    `state 请求 ${state.stateRequests}`);
  check("无 console error", errors.length === 0, errors.join(" | "));
  await context.close();
});

/* ---------- first screen: one head request carries record, tasks, topology, recovery ---------- */
await run("first screen: opening a session asks /head once and nothing else", async () => {
  const { context, page, state, errors } = await newPage(browser, {});
  await page.goto(`${base}/s/fs_single_agent`);
  await page.waitForSelector(".chat .cs-node", { state: "attached", timeout: 5000 });
  await page.waitForTimeout(400);

  checkEqual("首屏只发一次 /head", state.headRequests.length, 1);
  check("首屏不再单独发 /record", state.recordRequests.length === 0,
    state.recordRequests.join(" | "));
  check("首屏不再单独发 /topology", state.topologyPaths.length === 0,
    state.topologyPaths.join(" | "));
  check("首屏不再单独发 /tasks", state.taskRequests.length === 0,
    state.taskRequests.join(" | "));
  check("首屏不再单独发 /recovery", state.recoveryRequests.length === 0,
    state.recoveryRequests.join(" | "));
  checkEqual("首屏请求仍是 limit_turns 分页", state.headRequests[0].includes("limit_turns="), true);
  check("无 console error", errors.length === 0, errors.join(" | "));
  await context.close();
});

/* ---------- first screen: a failed head shows an error, not a blank page ---------- */
await run("first screen: a failed head shows a visible error and does not fan out", async () => {
  const { context, page, state, errors } = await newPage(browser, {});
  let failed = 0;
  await context.route("**/api/sessions/fs_head_fail/head**", async (route) => {
    failed += 1;
    await route.fulfill({ status: 500, contentType: "text/plain", body: "boom" });
  });
  await page.goto(`${base}/s/fs_head_fail`);
  await page.waitForSelector(".error-box", { timeout: 5000 });
  const text = await page.locator(".error-box").innerText();
  check("首屏失败给出可见错误", text.includes("读取会话记录失败"), text);
  checkEqual("失败时只请求一次 /head（不并发旧接口）", failed, 1);
  check("失败时不回退到 /topology", state.topologyPaths.length === 0, state.topologyPaths.join(" | "));
  check("失败时不回退到 /tasks", state.taskRequests.length === 0, state.taskRequests.join(" | "));
  const realErrors = errors.filter((item) => !item.includes("500"));
  check("无 console error（500 除外）", realErrors.length === 0, realErrors.join(" | "));
  await context.close();
});

/* ---------- AC-4: the raw view fetches a payload body only when asked ---------- */
await run("raw: full payload is fetched on demand, never on open", async () => {
  const { context, page, state, errors } = await newPage(browser, { blobProjection: true });
  await page.goto(`${base}/s/fs_single_agent`);
  await page.waitForSelector(".chat .cs-node", { state: "attached", timeout: 5000 });
  await page.waitForTimeout(300);
  checkEqual("未点击前不取 blob 正文", state.blobRequests.length, 0);

  await page.click('.seg button[data-mode="raw"]');
  await page.waitForSelector(".raw-view tbody tr", { timeout: 5000 });
  // The fixture marks event 7 (agent_turn.completed) as a summary projection
  // with omitted fields; its row carries the "查看完整 payload" control.
  await page.locator('#ev-7 details summary').click();
  const button = page.locator('#ev-7 .payload-full');
  await button.waitFor({ state: "visible", timeout: 3000 });
  checkEqual("omitted 字段不写成输出已截断", await page.locator(".raw-view").innerText().then((t) => t.includes("输出已截断")), false);
  await button.click();
  await page.waitForFunction(() => {
    const pre = document.querySelector("#ev-7 details pre");
    return Boolean(pre) && pre.textContent.includes("完整正文");
  }, { timeout: 5000 });
  check("点击后才请求 blob", state.blobRequests.length === 1, state.blobRequests.join(" | "));
  check("blob 请求带 fields=blob", state.blobRequests[0].includes("fields=blob"), state.blobRequests[0]);
  checkEqual("同一事件只取一次完整正文", state.blobRequests.filter((q) => q.includes("after_seq=6")).length, 1);
  check("无 console error", errors.length === 0, errors.join(" | "));
  await context.close();
});

/* ---------- sidebar: an interrupted row is marked without opening it ---------- */
await run("sidebar: rows show interrupted without opening the session", async () => {
  // The row the list folds as done but a previous run left unfinished now
  // carries interrupted on the row itself: the rail marks it without asking
  // /recovery for the row.
  const { context, page, state, errors } = await newPage(browser, {});
  state.sessionInterrupted = { fs_single_agent: 1 };
  await page.goto(`${base}/`);
  await page.waitForSelector('.side-rows .row[data-id="fs_single_agent"]', { timeout: 8000 });

  await page.waitForFunction(() => {
    const row = document.querySelector('.side-rows .row[data-id="fs_single_agent"]');
    const badge = row && row.querySelector(".row-state");
    return Boolean(row) && row.getAttribute("data-state") === "interrupted" &&
      Boolean(badge) && badge.textContent.includes("\u5df2\u4e2d\u65ad");
  }, null, { timeout: 8000 });

  const rows = await page.evaluate(() => {
    const out = {};
    document.querySelectorAll(".side-rows .row").forEach((row) => {
      out[row.getAttribute("data-id")] = {
        state: row.getAttribute("data-state"),
        badge: (row.querySelector(".row-state") || {}).textContent || "",
      };
    });
    return out;
  });
  checkEqual("侧栏行标成已中断", rows.fs_single_agent.state, "interrupted");
  check("行上写出已中断", rows.fs_single_agent.badge.includes("\u5df2\u4e2d\u65ad"), rows.fs_single_agent.badge);
  check("其它行保持原状态",
    rows.fs_ask.state === "waiting" && rows.fs_multi_agent.state !== "interrupted", JSON.stringify(rows));
  // The open session's page still asks /recovery for its own continue bar;
  // the rail must not ask for any row (the old per-row probe).
  const rowProbes = state.recoveryRequests.filter((id) => id !== "fs_single_agent");
  checkEqual("非当前行不发 /recovery 探针", rowProbes.length, 0);
  check("无 console error", errors.length === 0, errors.join(" | "));
  await context.close();
});

/* ---------- sidebar: no per-row /recovery probe while browsing ---------- */
await run("sidebar: opening a session asks /recovery for that session only", async () => {
  // A page open across several settled rows: the rail reads interrupted from
  // the list row, so the only /recovery request is the open session's own.
  const { context, page, state, errors } = await newPage(browser, {});
  state.sessionInterrupted = { fs_single_agent: 2 };
  await page.goto(`${base}/s/fs_ask`);
  await page.waitForSelector('.side-rows .row[data-id="fs_single_agent"]', { timeout: 8000 });
  await page.waitForTimeout(800);

  const probes = state.recoveryRequests.filter((id) => id !== "fs_ask");
  checkEqual("其它行不发 /recovery 探针", probes.length, 0);
  const stateOf = async (id) => page.evaluate((sessionID) => {
    const row = document.querySelector(".side-rows .row[data-id=\"" + sessionID + "\"]");
    return row ? row.getAttribute("data-state") : "";
  }, id);
  checkEqual("非当前行状态来自行字段", await stateOf("fs_single_agent"), "interrupted");
  check("无 console error", errors.length === 0, errors.join(" | "));
  await context.close();
});

/* ---------- interrupted session: the page and rail agree with the row ---------- */
await run("interrupted: the detail page reads interrupted instead of running", async () => {
  // The row says 已中断. The page must not repaint the leftover open turn as
  // running: neither the status pill nor the call row may read 进行中.
  const { context, page, state, errors } = await newPage(browser, {});
  state.recoveryInterrupted = {
    fs_open_turn: [{ kind: "call_turn", call_turn_id: "tt_open:runner", team_turn_id: "tt_open", team_session_id: "fs_open_turn:runner:1" }],
  };
  await page.goto(`${base}/s/fs_open_turn`);
  await page.waitForSelector(".chat .cs-row", { timeout: 8000 });
  await page.waitForFunction(() => document.body.classList.contains("turn-interrupted"), null, { timeout: 5000 });

  const pill = await page.locator(".live-pill").innerText();
  check("页面状态条标成已中断", pill.includes("已中断"), pill);
  checkEqual("页面没有进入执行中", await page.locator("body.turn-active").count(), 0);
  const rows = await page.locator(".chat .cs-row").allInnerTexts();
  check("调用行不标成进行中", !rows.some((text) => text.includes("进行中")), rows.join(" | "));
  check("调用行标成已中断", rows.some((text) => text.includes("已中断")), rows.join(" | "));
  check("无 console error", errors.length === 0, errors.join(" | "));
  await context.close();
});

/* ---------- sidebar: a hidden tab stops asking ---------- */
await run("sidebar: a hidden tab stops polling and asks again when visible", async () => {
  const { context, page, state, errors } = await newPage(browser, {});
  await page.goto(`${base}/s/fs_single_agent`);
  await page.waitForSelector('.side-rows .row[data-id="fs_multi_agent"]', { timeout: 8000 });
  // A running row in the list is what would keep the fallback poll ticking.
  await page.waitForTimeout(200);

  await page.evaluate(() => {
    Object.defineProperty(document, "visibilityState", { configurable: true, get: () => "hidden" });
    document.dispatchEvent(new Event("visibilitychange"));
  });
  const statesHidden = state.stateRequests;
  const listsHidden = state.listRequests;
  await page.waitForTimeout(3600);
  check("隐藏后不再轮询状态", state.stateRequests === statesHidden,
    `state 请求 ${statesHidden} -> ${state.stateRequests}`);
  check("隐藏后不再拉列表", state.listRequests === listsHidden,
    `list 请求 ${listsHidden} -> ${state.listRequests}`);

  await page.evaluate(() => {
    Object.defineProperty(document, "visibilityState", { configurable: true, get: () => "visible" });
    document.dispatchEvent(new Event("visibilitychange"));
  });
  await page.waitForTimeout(1200);
  check("回到前台补问一次", state.stateRequests > statesHidden,
    `state 请求 ${statesHidden} -> ${state.stateRequests}`);
  check("无 console error", errors.length === 0, errors.join(" | "));
  await context.close();
});

/* ---------- sidebar: one row per session ---------- */
await run("sidebar: a row the stream adds is replaced by the list, not appended to it", async () => {
  // A rebuilt rail is empty while its request is in flight, so the stream adds a
  // row for the session on screen. Appending the list on top of that leaves the
  // same conversation on two rows — one of them frozen at the numbers the
  // stream-time guess carried — and it stays that way until the next rebuild.
  const { context, page, errors } = await newPage(browser, { firstTurn: true, listDelayMs: 1500 });
  await page.goto(`${base}/s/fs_single_agent`);
  // The row the stream added is named "(unnamed)" until the list names it; that
  // change is what says the list has landed and the count below means something.
  await page.waitForFunction(() => {
    const titles = Array.from(document.querySelectorAll('.sidebar .row[data-id="fs_single_agent"] .title'));
    return titles.some((node) => node.textContent !== "(\u672a\u547d\u540d)");
  }, { timeout: 9000 });
  await page.waitForTimeout(200);

  const rows = await page.locator('.sidebar .row[data-id="fs_single_agent"]').count();
  checkEqual("同一会话只有一行", rows, 1);
  check("无 console error", errors.length === 0, errors.join(" | "));
  await context.close();
});

/* ---------- renaming a conversation ---------- */
await run("sessions: a conversation can be renamed, and keeps the name", async () => {
  // The name was always derived from the first message. A rename is a deliberate
  // act, so it is stored as an event the list and the header both read.
  const { context, page, state, errors } = await newPage(browser, {});
  await page.goto(`${base}/s/fs_titled`);
  await page.waitForSelector(".session-title", { timeout: 5000 });
  checkEqual("已命名的会话显示这个名字", (await page.locator(".session-title").innerText()).trim(), "发布前检查清单");

  // Renaming happens where the title is read.
  const title = page.locator(".session-title").first();
  await title.dblclick();
  const input = page.locator(".session-title .title-input");
  await input.waitFor({ timeout: 3000 });
  await input.fill("发布前检查 · 已改名");
  await input.press("Enter");
  await page.waitForTimeout(400);

  checkEqual("重命名写到会话接口",
    JSON.stringify(state.titleUpdates[0]),
    JSON.stringify({ session_id: "fs_titled", title: "发布前检查 · 已改名" }));
  checkEqual("标题就地更新", (await page.locator(".session-title").innerText()).trim(), "发布前检查 · 已改名");
  check("无 console error", errors.length === 0, errors.join(" | "));
  await context.close();
});

/* ---------- appearance ---------- */

await run("theme: follows the system by default, and remembers a choice", async () => {
  const readTheme = (page) => page.evaluate(() => ({
    attr: document.documentElement.getAttribute("data-theme"),
    bg: getComputedStyle(document.body).backgroundColor,
  }));

  // No stored choice: the system decides, both ways.
  const darkSystem = await newPage(browser, { colorScheme: "dark", token: "e2e-token" });
  await darkSystem.page.goto(`${base}/s/fs_single_agent`);
  await darkSystem.page.waitForSelector(".composer", { timeout: 5000 });
  const darkDefault = await readTheme(darkSystem.page);
  checkEqual("深色系统下默认深色", darkDefault.attr, "dark");
  check("深色下背景是深色", darkDefault.bg === "rgb(13, 17, 23)", darkDefault.bg);
  await darkSystem.context.close();

  const lightSystem = await newPage(browser, { colorScheme: "light", token: "e2e-token" });
  await lightSystem.page.goto(`${base}/s/fs_single_agent`);
  await lightSystem.page.waitForSelector(".composer", { timeout: 5000 });
  const lightDefault = await readTheme(lightSystem.page);
  checkEqual("浅色系统下默认浅色", lightDefault.attr, "light");
  check("浅色下背景是浅色", lightDefault.bg === "rgb(255, 255, 255)", lightDefault.bg);
  await lightSystem.context.close();

  // A pinned choice outranks the system and survives a reload.
  const pinned = await newPage(browser, { colorScheme: "dark", token: "e2e-token" });
  await pinned.page.goto(`${base}/config`);
  await pinned.page.waitForSelector('.seg-choice[aria-label="主题"]', { timeout: 5000 });
  checkEqual("外观卡片在全局页顶部", await pinned.page.locator(".config-card h2").first().innerText(), "外观");
  await pinned.page.click('.seg-choice[aria-label="主题"] button:has-text("浅色")');
  const chosen = await readTheme(pinned.page);
  checkEqual("选浅色后立即生效（系统是深色）", chosen.attr, "light");
  checkEqual("选中态落在浅色上",
    await pinned.page.locator('.seg-choice[aria-label="主题"] button[aria-pressed="true"]').innerText(), "浅色");

  await pinned.page.reload();
  await pinned.page.waitForSelector('.seg-choice[aria-label="主题"]', { timeout: 5000 });
  const afterReload = await readTheme(pinned.page);
  checkEqual("刷新后仍是浅色", afterReload.attr, "light");
  checkEqual("刷新后选中态仍在浅色",
    await pinned.page.locator('.seg-choice[aria-label="主题"] button[aria-pressed="true"]').innerText(), "浅色");

  // Choosing "follow the system" again hands the decision back.
  await pinned.page.click('.seg-choice[aria-label="主题"] button:has-text("跟随系统")');
  const backToSystem = await readTheme(pinned.page);
  checkEqual("切回跟随系统后按系统解析", backToSystem.attr, "dark");
  await pinned.context.close();
});

/* ---------- type size ---------- */
await run("appearance: the type size is one choice per browser and survives a reload", async () => {
  const view = await newPage(browser, {});
  await view.page.goto(`${base}/config`);
  await view.page.waitForSelector('.seg-choice[aria-label="字号"]', { timeout: 5000 });
  const readScale = () => view.page.evaluate(() =>
    getComputedStyle(document.documentElement).getPropertyValue("--fs-scale").trim());
  checkEqual("默认是标准字号", await readScale(), "1");

  // The larger steps have to move the type scale itself, not only the pressed
  // state: a control that highlights without resizing anything is the failure
  // this asserts against.
  const baseSize = await view.page.evaluate(() =>
    parseFloat(getComputedStyle(document.querySelector(".config-card h2")).fontSize));
  await view.page.click('.seg-choice[aria-label="字号"] button:text-is("大")');
  checkEqual("选大后缩放生效", await readScale(), "1.08");
  const grownSize = await view.page.evaluate(() =>
    parseFloat(getComputedStyle(document.querySelector(".config-card h2")).fontSize));
  check("选大后字号真的变大", grownSize > baseSize, `${baseSize} → ${grownSize}`);

  await view.page.reload();
  await view.page.waitForSelector('.seg-choice[aria-label="字号"]', { timeout: 5000 });
  checkEqual("刷新后仍是大字号", await readScale(), "1.08");
  checkEqual("刷新后选中态仍在「大」",
    await view.page.locator('.seg-choice[aria-label="字号"] button[aria-pressed="true"]').innerText(), "大");
  await view.context.close();
});

/* ---------- the new-conversation hint ---------- */
await run("empty: the hint leaves when the first turn starts", async () => {
  // Without a stream the session stays empty, so the hint is the only content.
  const idle = await newPage(browser, {});
  await idle.page.goto(`${base}/s/fs_created_from_ui`);
  await idle.page.waitForSelector(".chat", { timeout: 5000 });
  checkEqual("空会话给出提示", await idle.page.locator(".chat .empty").count(), 1);
  await idle.context.close();

  // The first turn arrives over the stream, not through a redraw: the hint has
  // to be dropped by whoever appends it, or it sits above the conversation the
  // reader just started.
  const live = await newPage(browser, { firstTurn: true });
  await live.page.goto(`${base}/s/fs_created_from_ui`);
  await live.page.waitForSelector(".chat .turn", { state: "attached", timeout: 5000 });
  checkEqual("首条消息到达后提示消失", await live.page.locator(".chat .empty").count(), 0);
  check("首条消息渲染成回合",
    await live.page.locator(".chat .turn, .chat .cs-node, .chat .user-turn").count() >= 1,
    String(await live.page.locator(".chat .turn, .chat .cs-node, .chat .user-turn").count()));
  check("空态切换无 console error", live.errors.length === 0, live.errors.join(" | "));
  await live.context.close();
});

/* ---------- a turn that was already running when the page opened ---------- */
await run("live: an open turn keeps growing", async () => {
  // The record is a snapshot: it was read while the turn was still running, so
  // it holds a tool that has started and a message that has been said. The
  // stream then delivers what happened next. Those events belong to a turn the
  // page already drew, and the page used to drop them on the floor — the
  // transcript only caught up after a reload.
  const { context, page, errors } = await newPage(browser, { stream: true });
  await page.setViewportSize({ width: 1280, height: 360 });
  await page.goto(`${base}/s/fs_open_turn`);
  await page.waitForSelector(".chat .cs-node", { state: "attached", timeout: 5000 });
  // By name, not by count: the stream then delivers two more tools for the same
  // turn, and a count would race that.
  check("记录里的工具先画出来",
    (await page.locator(".chat .tool").first().textContent()).includes("sleep 30"),
    String(await page.locator(".chat .tool").count()));
  check("记录里的消息已渲染", (await page.locator(".chat").innerText()).includes("已经开始执行"));

  // A running turn has to say how long it has been running: "执行中" alone
  // cannot tell a slow turn from a stuck one.
  const runningSince = await page.locator(".chat .cs-running").first().getAttribute("data-started");
  check("执行中的调用带开始时间，页面自己走表", Boolean(runningSince), String(runningSince));

  // The question's header follows the run: the session is listed as running
  // and carries the moment it started, so the page can tick on its own.
  const runningRow = page.locator(".chat .cs-row", { hasText: "进行中" });
  checkEqual("运行中的调用在流里标出来", await runningRow.count(), 1);
  check("运行中的行带开始时间",
    Boolean(await page.locator(".chat .cs-running").first().getAttribute("data-started")));

  await page.waitForFunction(() => {
    const chat = document.querySelector(".chat");
    return Boolean(chat) && chat.innerText.includes("第二个工具也回来了");
  }, null, { timeout: 8000 });

  const text = await page.locator(".chat").innerText();
  check("流推送的消息出现在页面上", text.includes("第二个工具也回来了"), text.slice(0, 120));
  checkEqual("没有重复画回合", await page.locator(".chat .cs-node").count(), 1);
  const followed = await page.evaluate(() => {
    const pane = document.getElementById("record-body");
    return {
      distance: Math.round(pane.scrollHeight - pane.scrollTop - pane.clientHeight),
      scrollable: pane.scrollHeight > pane.clientHeight,
    };
  });
  check("读到新输出时仍贴着底部", followed.scrollable && followed.distance <= 2, JSON.stringify(followed));

  // The terminal event arrives a frame later; the stop button follows it.
  await page.waitForFunction(() => !document.body.classList.contains("turn-active"),
    null, { timeout: 5000 });
  check("回合结束后不再显示运行中",
    await page.locator(".composer-stop").isVisible() === false);

  // Once nothing in the question runs any more the block settles into the same
  // shape a reload would produce: the tree drops the running mark and the
  // answer takes its place at the end of the block.
  await page.waitForSelector(".chat .ut-answer", { timeout: 5000 });
  checkEqual("结束后不再有运行中的调用", await page.locator(".chat .cs-running").count(), 0);
  checkEqual("有结果后调用过程全部收起", await page.locator(".chat .cs-node[open]").count(), 0);
  // Expanding after the result shows the run's tools; before a reader opens
  // it the collapsed row carries only its summary.
  await page.locator(".chat .cs-node > summary").first().click();
  await page.waitForSelector(".chat .tool", { state: "attached", timeout: 5000 });
  checkEqual("流推送的工具追加到当前回合", await page.locator(".chat .tool").count(), 2);
  await page.locator(".chat .cs-node > summary").first().click();
  checkEqual("结束后调用行写成已完成",
    await page.locator(".chat .cs-row", { hasText: "完成" }).count(), 1);
  check("结束后答复落在块末",
    (await page.locator(".chat .ut-answer").innerText()).includes("第二个工具也回来了"),
    await page.locator(".chat .ut-answer").innerText());
  check("无 console error", errors.length === 0, errors.join(" | "));
  await context.close();
});

/* ---------- a turn that was stopped ---------- */
await run("cancelled: the turn says how it ended", async () => {
  // finishTurn writes stop_reason on the terminal event. The turn has to read as
  // stopped there, not as one that ended normally — and a cancelled turn is not
  // a failure: no red row, no error box.
  const { context, page, errors } = await newPage(browser, {});
  await page.goto(`${base}/s/fs_cancelled`);
  await page.waitForSelector(".chat .cs-node", { state: "attached", timeout: 5000 });
  await openTimeline(page);

  check("块头标出已中断", (await page.locator(".chat .ut-stopped").innerText()).includes("已中断"),
    await page.locator(".chat .ut-stopped").innerText());
  const outcome = await page.locator(".chat .turn-outcome").first().innerText().catch(() => "");
  check("写清结束原因是取消", outcome.includes("已取消"), outcome);
  checkEqual("取消的调用不算失败", await page.locator(".chat .cs-state.bad").count(), 0);
  checkEqual("不把取消当错误弹红框", await page.locator(".chat .turn .error-box").count(), 0);
  check("无 console error", errors.length === 0, errors.join(" | "));
  await context.close();
});

/* ---------- a failed answer ---------- */
await run("failed answer: the error is a failure, not a conclusion", async () => {
  // A failed turn's `reply` is the engine's error text: it has to read as a
  // failure (error box), not as an answer.
  const { context, page, errors } = await newPage(browser, {});
  await page.goto(`${base}/s/fs_answers`);
  await page.waitForSelector(".chat .ut-answer", { timeout: 5000 });

  checkEqual("三块三个答复", await page.locator(".chat .ut-answer").count(), 3);
  checkEqual("失败答复单独标出", await page.locator(".chat .ut-answer.failed").count(), 1);
  const failed = page.locator(".chat .ut-answer.failed");
  checkEqual("失败答复用错误框而不是正文", await failed.locator(".error-box").count(), 1);
  checkEqual("失败答复不按 markdown 正文渲染", await failed.locator(".body.markdown").count(), 0);
  const errorText = await failed.locator(".error-box").innerText();
  check("错误框写出原因", errorText.includes("verify_write"), errorText.slice(0, 80));
  check("不把引擎前缀当结论", !errorText.includes("The request could not be completed"), errorText.slice(0, 80));
  checkEqual("正常答复不受影响", await page.locator(".chat .ut-answer:not(.failed) .body.markdown").count(), 2);
  check("无 console error", errors.length === 0, errors.join(" | "));
  await context.close();
});

/* ---------- the answers menu in the view-switch row ---------- */
await run("answers bar: every answer is one click away", async () => {
  // Each answer sits at the bottom of its block. The menu lives at the right
  // end of the view-switch row instead of on its own row above the
  // transcript, and lists the loaded answers newest first.
  const { context, page, errors } = await newPage(browser, { viewport: { width: 1280, height: 600 } });
  await page.goto(`${base}/s/fs_answers`);
  await page.waitForSelector(".chat .ut-answer", { timeout: 5000 });

  const trigger = page.locator(".modes .ab-trigger");
  check("入口在视图切换行右侧",
    await trigger.evaluate((node) => Boolean(node.closest(".modes .modes-slot"))));
  checkEqual("对话列不再被答复栏占一行", await page.locator(".chat-shell > .answer-bar").count(), 0);
  check("入口显示总数", (await trigger.innerText()).includes("3"), await trigger.innerText());
  checkEqual("下拉默认关着", await page.locator(".ab-menu.hidden").count(), 1);

  await trigger.click();
  await page.waitForSelector(".ab-menu:not(.hidden)", { state: "visible", timeout: 3000 });
  const items = page.locator(".ab-menu .ab-item");
  checkEqual("菜单列出每个答复", await items.count(), 3);
  const titles = await items.allInnerTexts();
  check("最新的在最上面",
    (await items.first().getAttribute("data-index")) === "2" &&
    (await items.last().getAttribute("data-index")) === "0" &&
    titles[0].includes("3") && titles[2].includes("结论一"), titles.join(" | "));
  checkEqual("失败答复在菜单里有标记", await page.locator(".ab-menu .ab-item.failed").count(), 1);

  const started = await page.evaluate(() => {
    const pane = document.getElementById("record-body");
    return { scrollable: pane.scrollHeight - pane.clientHeight > 200, top: Math.round(pane.scrollTop) };
  });
  check("页面可以滚动", started.scrollable, JSON.stringify(started));

  await page.locator('.ab-menu .ab-item[data-index="0"]').click();
  await settleScroll(page);

  const landed = await page.evaluate(() => {
    const pane = document.getElementById("record-body");
    const answers = document.querySelectorAll(".chat .ut-answer");
    const offsetOf = (node) => Math.round(node.getBoundingClientRect().top - pane.getBoundingClientRect().top);
    return {
      firstOffset: offsetOf(answers[0]),
      flash: answers[0].classList.contains("flash"),
      current: document.querySelector(".modes .ab-count")?.textContent || "",
      closed: !!document.querySelector(".ab-menu.hidden"),
    };
  });
  check("点第 1 条落在第一个答复上", landed.firstOffset >= 0 && landed.firstOffset < 40, JSON.stringify(landed));
  check("落点答复被闪标", landed.flash, JSON.stringify(landed));
  check("跳转后下拉关闭", landed.closed, JSON.stringify(landed));
  check("当前条目跟着走", landed.current === "1/3", landed.current);

  await trigger.click();
  await page.waitForSelector(".ab-menu:not(.hidden)", { state: "visible", timeout: 3000 });
  await page.locator('.ab-menu .ab-item[data-index="2"]').click();
  await settleScroll(page);
  const bottom = await page.evaluate(() => {
    const answers = document.querySelectorAll(".chat .ut-answer");
    return {
      flash: answers[2].classList.contains("flash"),
      current: document.querySelector(".modes .ab-count")?.textContent || "",
    };
  });
  check("点失败答复落到块底并闪标", bottom.flash, JSON.stringify(bottom));
  check("最后一条成为当前条目", bottom.current === "3/3", bottom.current);
  check("无 console error", errors.length === 0, errors.join(" | "));
  await context.close();
});

await run("answers bar: a long list scrolls, filters and closes", async () => {
  // Twenty answers do not fit an unconstrained dropdown: the menu is capped in
  // height and its list scrolls, filters by text or number, closes on Escape or
  // a click outside, and keeps the newest answer at the top.
  const { context, page, errors } = await newPage(browser, { viewport: { width: 1280, height: 600 } });
  await page.goto(`${base}/s/fs_many_answers`);
  await page.waitForSelector(".chat .ut-answer", { timeout: 5000 });

  const trigger = page.locator(".modes .ab-trigger");
  check("入口显示当前/总数", (await trigger.innerText()).includes("/20"), await trigger.innerText());
  await trigger.click();
  await page.waitForSelector(".ab-menu:not(.hidden)", { state: "visible", timeout: 3000 });

  checkEqual("菜单列出全部 20 条", await page.locator(".ab-menu .ab-item").count(), 20);
  check("最新的一条在最上面",
    (await page.locator(".ab-menu .ab-item").first().getAttribute("data-index")) === "19" &&
    (await page.locator(".ab-menu .ab-item").first().innerText()).includes("第 20 条"),
    await page.locator(".ab-menu .ab-item").first().innerText());

  const cap = await page.locator(".ab-menu").evaluate((node) => ({
    maxHeight: getComputedStyle(node).maxHeight,
    height: Math.round(node.getBoundingClientRect().height),
    vh: innerHeight,
  }));
  const limit = Number.isFinite(parseFloat(cap.maxHeight)) ? parseFloat(cap.maxHeight) : cap.vh * 0.6;
  check("下拉有最大高度", cap.maxHeight !== "none" && limit <= cap.vh * 0.6 + 1 && cap.height <= limit + 1,
    JSON.stringify(cap));
  check("列表在下拉里滚动", await page.locator(".ab-list").evaluate((box) =>
    box.scrollHeight > box.clientHeight + 100));
  check("菜单有搜索框", await page.locator(".ab-menu .ab-search").isVisible());

  await page.locator(".ab-menu .ab-search").fill("第 17 条");
  checkEqual("搜索过滤到一条", await page.locator(".ab-menu .ab-item").count(), 1);
  check("过滤结果带编号与摘要",
    (await page.locator(".ab-menu .ab-item").getAttribute("data-index")) === "16" &&
    (await page.locator(".ab-menu .ab-item").innerText()).includes("处理完成"),
    await page.locator(".ab-menu .ab-item").innerText());
  await page.locator(".ab-menu .ab-search").fill("");
  checkEqual("清空恢复全部", await page.locator(".ab-menu .ab-item").count(), 20);

  await page.keyboard.press("Escape");
  checkEqual("Escape 关闭菜单", await page.locator(".ab-menu.hidden").count(), 1);
  check("焦点回到入口", await page.evaluate(() =>
    document.activeElement?.classList.contains("ab-trigger")));

  await trigger.click();
  await page.waitForSelector(".ab-menu:not(.hidden)", { state: "visible", timeout: 3000 });
  await page.mouse.click(400, 300);
  checkEqual("点外面关闭菜单", await page.locator(".ab-menu.hidden").count(), 1);

  await trigger.click();
  await page.waitForSelector(".ab-menu:not(.hidden)", { state: "visible", timeout: 3000 });
  await page.locator('.ab-menu .ab-item[data-index="19"]').click();
  await settleScroll(page);
  const ended = await page.evaluate(() => {
    const answers = document.querySelectorAll(".chat .ut-answer");
    return {
      flash: answers[19].classList.contains("flash"),
      current: document.querySelector(".modes .ab-count")?.textContent || "",
      closed: !!document.querySelector(".ab-menu.hidden"),
    };
  });
  check("跳到第 20 条并闪标", ended.flash, JSON.stringify(ended));
  check("当前条目是 20/20", ended.current === "20/20", ended.current);
  check("跳转后菜单关闭", ended.closed, JSON.stringify(ended));
  check("无 console error", errors.length === 0, errors.join(" | "));
  await context.close();
});

await run("answers bar: the menu fits a phone screen", async () => {
  const { context, page, errors } = await newPage(browser, {
    viewport: { width: 390, height: 844 }, isMobile: true, hasTouch: true,
  });
  await page.goto(`${base}/s/fs_many_answers`);
  await page.waitForSelector(".chat .ut-answer", { timeout: 5000 });
  await page.locator(".modes .ab-trigger").click();
  await page.waitForSelector(".ab-menu:not(.hidden)", { state: "visible", timeout: 3000 });

  const box = await page.locator(".ab-menu").evaluate((node) => {
    const rect = node.getBoundingClientRect();
    const trigger = document.querySelector(".ab-trigger").getBoundingClientRect();
    return {
      left: Math.round(rect.left), right: Math.round(rect.right),
      top: Math.round(rect.top), bottom: Math.round(rect.bottom),
      triggerBottom: Math.round(trigger.bottom), vw: innerWidth, vh: innerHeight,
      rows: node.querySelectorAll(".ab-item").length,
    };
  });
  check("手机上下拉不超出视口", box.left >= 0 && box.right <= box.vw && box.bottom <= box.vh, JSON.stringify(box));
  check("下拉在入口下面", box.top >= box.triggerBottom, JSON.stringify(box));
  check("手机上也列出全部答复", box.rows === 20, JSON.stringify(box));
  checkEqual("手机上没有遮罩弹层", await page.locator(".ab-overlay, .ab-panel").count(), 0);
  check("无 console error", errors.length === 0, errors.join(" | "));
  await context.close();
});

await run("call body: an opened call fits one screen with its row header", async () => {
  // A call body longer than its cap scrolls inside itself. That cap has to
  // leave room for the page chrome and the row header above it: otherwise
  // opening a call pushes the row header — the only control that folds it
  // again — out of the viewport.
  const viewports = [
    ["桌面", { viewport: { width: 1280, height: 600 } }],
    ["手机", { viewport: { width: 390, height: 844 }, isMobile: true, hasTouch: true }],
  ];
  for (const [label, options] of viewports) {
    const { context, page, errors } = await newPage(browser, options);
    await page.goto(`${base}/s/fs_call_height`);
    await page.waitForSelector(".chat .cs-row", { timeout: 5000 });

    const call = page.locator(".chat .cs-node").first();
    await call.locator("> summary").click();
    await call.locator(".cs-body .think-text").waitFor({ state: "attached", timeout: 5000 });
    await call.evaluate((node) => node.scrollIntoView({ block: "start" }));

    const fit = await page.evaluate(() => {
      const pane = document.getElementById("record-body");
      const node = document.querySelector(".chat .cs-node[open]");
      const row = node.querySelector(".cs-row");
      const body = node.querySelector(".cs-body");
      const pr = pane.getBoundingClientRect();
      return {
        viewport: innerHeight,
        paneHeight: pane.clientHeight,
        nodeHeight: Math.round(node.getBoundingClientRect().height),
        rowTop: Math.round(row.getBoundingClientRect().top - pr.top),
        rowBottom: Math.round(row.getBoundingClientRect().bottom - pr.top),
        bodyHeight: Math.round(body.getBoundingClientRect().height),
        bodyScrollHeight: body.scrollHeight,
        bodyMaxHeight: getComputedStyle(body).maxHeight,
      };
    });

    check(`${label}：调用体内容超过高度上限`, fit.bodyScrollHeight > fit.bodyHeight + 50, JSON.stringify(fit));
    check(`${label}：调用体高度上限不超过半屏`,
      parseFloat(fit.bodyMaxHeight) <= fit.viewport * 0.5 + 1, JSON.stringify(fit));
    check(`${label}：展开的调用连同行头能在一屏内放下`, fit.nodeHeight <= fit.paneHeight, JSON.stringify(fit));
    check(`${label}：行头留在可视区内`, fit.rowTop >= -1 && fit.rowBottom <= fit.paneHeight, JSON.stringify(fit));
    check(`${label}：无 console error`, errors.length === 0, errors.join(" | "));
    await context.close();
  }
});

/* ---------- what a running turn shows while it runs ---------- */
await run("process: the running work stays visible", async () => {
  const { context, page, errors } = await newPage(browser, {});
  await page.goto(`${base}/s/fs_process`);
  await page.waitForSelector(".chat .cs-node[open] .cs-body .tool-group", { timeout: 5000 });

  const groups = await page.locator(".chat .tool-group > summary .count").allTextContents();
  checkEqual("两个 Team 的工具各成一组", groups.length, 2);
  const rowNames = await page.locator(".chat .cs-name").allTextContents();
  check("调用行写出归属的 Team",
    rowNames.some((name) => name.startsWith("default-")) &&
    rowNames.some((name) => name.startsWith("probe-")), rowNames.join(" | "));
  check("在跑的调用写在组头上", groups[1].includes("Bash"), groups[1]);
  /* A turn that rewrote its own layout on every call chunk spent the whole run
     jumping; the header line is what says something is happening, so the folds
     stay closed while it runs. */
  checkEqual("执行中的组默认收起",
    await page.locator(".chat .tool-group").evaluateAll((nodes) => nodes.every((node) => !node.open)), true);
  checkEqual("执行中的工具行默认收起",
    await page.locator(".chat .tool.running").evaluateAll((nodes) => nodes.every((node) => !node.open)), true);

  const thinkTag = await page.locator(".chat .think-text").first()
    .evaluate((node) => getComputedStyle(node, "::before").content);
  check("思考带标识", thinkTag.includes("思考"), thinkTag);
  const runningState = await page.locator(".chat [data-tool-running]").first().textContent();
  check("在跑的工具行写着进行中", runningState.includes("\u8fdb\u884c\u4e2d"), runningState);
  // textContent, not innerText: the row is inside a closed fold, so nothing in
  // it is rendered — the label still has to be there when the reader opens it.
  const firstState = (await page.locator(".chat .tool .state").first().textContent()).trim();
  check("工具行给出自己的耗时", /成功 · \d/.test(firstState), firstState);
  checkEqual("中间回复标出是过程",
    await page.locator(".chat .msg.from-agent.interim .interim-tag").count(), 1);
  check("无 console error", errors.length === 0, errors.join(" | "));
  await context.close();
});

/* ---------- an answered approval stops reading as pending ---------- */
await run("record: an answered approval stops reading as pending", async () => {
  const { context, page, errors } = await newPage(browser, {});
  await page.goto(`${base}/s/fs_approval_pending`);
  await page.waitForSelector(".chat .cs-node", { state: "attached", timeout: 5000 });
  await openTimeline(page);
  await page.waitForSelector(".chat .approval-step", { state: "attached", timeout: 5000 });

  const first = (await page.locator(".approval-step .step-state").innerText()).trim();
  check("确认前显示等待审批", first.includes("等待审批"), first);

  const card = page.locator(".ask-card.ask-approval");
  checkEqual("审批卡片出现", await card.count(), 1);
  check("理由换成中文",
    (await card.locator(".ask-question").innerText()).includes("命令包含"),
    await card.locator(".ask-question").innerText());
  const actionsBox = await card.locator(".ask-actions").boundingBox();
  const approveBox = await card.locator(".ask-approve").boundingBox();
  check("操作按钮在右下",
    approveBox.x - actionsBox.x > actionsBox.width / 2,
    `${Math.round(approveBox.x)} in ${Math.round(actionsBox.x)}+${Math.round(actionsBox.width)}`);
  const cardBox = await card.boundingBox();
  const composerBox = await page.locator(".composer").boundingBox();
  check("卡片与输入框同宽",
    Math.abs(cardBox.width - composerBox.width) <= 1,
    `${Math.round(cardBox.width)} vs ${Math.round(composerBox.width)}`);

  await card.locator(".ask-approve").click();
  await page.waitForSelector(".ask-card.ask-done", { timeout: 5000 });
  const decided = (await page.locator(".approval-step .step-state").innerText()).trim();
  check("确认后回合里的审批行跟着改", decided.includes("已批准"), decided);
  check("无 console error", errors.length === 0, errors.join(" | "));
  await context.close();
});

/* ---------- chat opens at the bottom, with a way back there ---------- */
await run("chat: opens at the bottom, jump button returns", async () => {
  const { context, page, errors } = await newPage(browser, {});
  await page.setViewportSize({ width: 1280, height: 500 });
  await page.goto(`${base}/s/fs_multi_agent`);
  await page.waitForSelector(".chat .cs-node", { state: "attached", timeout: 5000 });
  await page.waitForTimeout(200);

  const opened = await page.evaluate(() => {
    const pane = document.getElementById("record-body");
    return { distance: Math.round(pane.scrollHeight - pane.scrollTop - pane.clientHeight) };
  });
  check("打开会话就在底部", opened.distance <= 2, JSON.stringify(opened));
  checkEqual("在底部时不显示悬浮按钮", await page.locator(".scroll-bottom").isVisible(), false);

  // A finished turn folds its process, so the page is short until it is opened:
  // unfold first, then check that there is something to scroll back from.
  await page.evaluate(() => {
    document.querySelectorAll(".cs-node, .tool-group, .tool")
      .forEach((node) => { node.open = true; });
  });
  await page.waitForTimeout(200);
  check("展开过程后内容可滚动",
    await page.evaluate(() => {
      const pane = document.getElementById("record-body");
      return pane.scrollHeight > pane.clientHeight;
    }));

  /* Wheel, not scrollTop: setting scrollTop here has to fight scroll anchoring
     and may leave the button's own state untouched, which made this assertion
     depend on how the browser settled rather than on what a reader sees. */
  await page.evaluate(() => {
    const pane = document.getElementById("record-body");
    pane.scrollTop = 0;
    // Programmatic scrolling does not guarantee a scroll event in this harness;
    // the listener is what a reader's own scroll fires.
    pane.dispatchEvent(new Event("scroll"));
  });
  await page.waitForTimeout(300);
  const metrics = await page.evaluate(() => {
    const pane = document.getElementById("record-body");
    return { sh: pane.scrollHeight, ch: pane.clientHeight, st: pane.scrollTop,
      sb: document.querySelectorAll(".scroll-bottom").length,
      rb: document.querySelectorAll("#record-body").length,
      classes: Array.from(document.querySelectorAll(".scroll-bottom")).map((n) => n.className) };
  });
  check("滚上去后出现悬浮按钮", await page.locator(".scroll-bottom").isVisible(), JSON.stringify(metrics));

  await page.click(".scroll-bottom");
  await page.waitForTimeout(300);
  const after = await page.evaluate(() => {
    const pane = document.getElementById("record-body");
    return { distance: Math.round(pane.scrollHeight - pane.scrollTop - pane.clientHeight) };
  });
  check("点击后回到最底部", after.distance <= 2, JSON.stringify(after));
  checkEqual("回到底部后按钮收起", await page.locator(".scroll-bottom").isVisible(), false);
  check("无 console error", errors.length === 0, errors.join(" | "));
  await context.close();
});

/* ---------- a dispatch and an approval both survive a reload ---------- */
await run("record: dispatch and approval rows", async () => {
  // Two event kinds the live renderer drew but the static one did not: a Team
  // dispatch line and the approval request that paused the turn. A reload used
  // to drop the dispatch row and never show the approval at all.
  const { context, page, errors } = await newPage(browser, {});
  await page.goto(`${base}/s/fs_approval`);
  await page.waitForSelector(".chat .cs-node", { state: "attached", timeout: 5000 });
  await openTimeline(page);

  checkEqual("静态渲染有 team 派发行", await page.locator(".chat .team-step").count(), 1);
  check("派发行标出完成与耗时",
    (await page.locator(".chat .team-step").textContent()).includes("完成"),
    await page.locator(".chat .team-step").textContent());
  checkEqual("审批行出现", await page.locator(".chat .approval-step").count(), 1);
  check("审批行标出工具与结果",
    (await page.locator(".chat .approval-step").innerText()).includes("Bash") &&
    (await page.locator(".chat .approval-step").innerText()).includes("已批准"),
    await page.locator(".chat .approval-step").innerText());
  check("无 console error", errors.length === 0, errors.join(" | "));
  await context.close();
});

/* ---------- tools are folded per message, not per turn ---------- */
await run("chat: tool folds follow the message that led to them", async () => {
  // A turn that reads: message, two tools, message, two tools, message. Folding
  // every tool of the turn into one block put the second message below calls it
  // never made, so the reader could not tell why it was said.
  const { context, page, errors } = await newPage(browser, {});
  await page.goto(`${base}/s/fs_interleave`);
  await page.waitForSelector(".chat .cs-node", { state: "attached", timeout: 5000 });
  await openTimeline(page);

  checkEqual("按消息边界分成两个工具折组", await page.locator(".chat .tool-group").count(), 2);
  const counts = await page.evaluate(() => [...document.querySelectorAll(".chat .tool-group > summary")]
    .map((node) => node.textContent.replace(/\s+/g, " ").trim()));
  check("每组只含自己那两个工具",
    counts.every((text) => text.endsWith("2 \u6b21")) && counts[0] !== counts[1], counts.join(" | "));

  // Inside the call body the messages and the tool folds alternate; the answer
  // stays outside it, at the bottom of the block.
  const shape = await page.evaluate(() => {
    const body = document.querySelector(".chat .cs-node[open] .cs-body");
    const turn = body ? body.querySelector(".turn") : null;
    const kind = (node) => {
      if (node.classList.contains("msg")) {
        return node.classList.contains("from-agent") ? "msg" : null;
      }
      if (node.classList.contains("tool-group")) { return "tools"; }
      return null;
    };
    return {
      inside: [...(turn ? turn.children : [])].map(kind).filter(Boolean).join(">"),
      answers: document.querySelectorAll(".chat .user-turn .ut-answer").length,
    };
  });
  checkEqual("调用体里消息与工具交替", shape.inside, "msg>tools>msg>tools>msg");
  checkEqual("块底只有一个答复", shape.answers, 1);
  check("无 console error", errors.length === 0, errors.join(" | "));
  await context.close();
});

/* ---------- a program's calls are drawn inside it ---------- */
await run("chat: calls a program made render inside the call that ran it", async () => {
  // A REPL call and the Bash/Read calls its program made used to render as four
  // sibling rows, so the reader could not tell which calls the model made itself
  // and which the program made. The pair the events already carry — the inner
  // call's `script_call_id` and the outer call's `script_id` — is what fixes it.
  const { context, page, errors } = await newPage(browser, {});
  await page.goto(`${base}/s/fs_repl_calls`);
  await page.waitForSelector(".chat .cs-node", { state: "attached", timeout: 5000 });
  await openTimeline(page);
  await page.waitForSelector(".chat .cs-node[open] .cs-body .tool-group", { state: "attached", timeout: 5000 });

  const groups = page.locator(".chat .tool-group");
  checkEqual("两个程序各自成组", await groups.count(), 2);

  const topLevel = await page.evaluate(() => [...document.querySelectorAll(".chat .tool-group")]
    .map((group) => group.querySelectorAll(":scope > .tool-group-body > .tool").length));
  checkEqual("组内只有 REPL 这一层", topLevel.join(","), "1,1");

  await groups.first().locator(":scope > summary").click();
  await groups.nth(1).locator(":scope > summary").click();

  const badges = await page.evaluate(() => [...document.querySelectorAll(".chat .tool-group-body > .tool")]
    .map((tool) => (tool.querySelector("summary > .calls") || {}).textContent || ""));
  checkEqual("REPL 行标出自己内部的调用数", badges.join(","), "↳ 2,↳ 1");

  // Open the first program: its two inner calls are there, in the order they ran.
  const firstRepl = groups.first().locator(".tool").first();
  await firstRepl.locator(":scope > summary").click();
  const inner = await firstRepl.evaluate((node) => ({
    names: [...node.querySelectorAll(":scope > .tool-body > .tool-children > .tool .name")]
      .map((name) => name.textContent.trim()),
    out: [...node.querySelectorAll(":scope > .tool-body > .tool-children > .tool .out")]
      .map((out) => out.textContent.trim()),
  }));
  checkEqual("内层调用是 Bash 与 Read", inner.names.join(","), "Bash,Read");
  check("内层调用带着自己的输出", inner.out[0] === "7", JSON.stringify(inner.out));

  // The block header counts the calls the model made, not the steps inside them.
  const summary = await page.locator(".chat .ut-meta").first().innerText();
  check("块头统计只数顶层调用", summary.includes("2 次工具"), summary);
  check("无 console error", errors.length === 0, errors.join(" | "));
  await context.close();
});

/* ---------- recalling a turn ---------- */
await run("recall: the control sits on the latest turn and takes it back", async () => {
  // The button belongs to the user's own message and only to the turn the server
  // says is recallable; confirming removes the turn, puts its text back in the
  // box, and leaves the draft there across a reload.
  const { context, page, state, errors } = await newPage(browser, { token: TOKEN });
  await page.goto(`${base}/s/fs_recall_calls`);
  await page.waitForSelector(".chat .msg.from-user", { timeout: 5000 });

  checkEqual("只有最新一轮带撤回按钮", await page.locator(".recall-msg").count(), 1);
  const owner = page.locator(".msg.from-user:has(.recall-msg)");
  check("按钮在最新一轮的气泡里", (await owner.innerText()).includes("第二问"), await owner.innerText());

  // The page asks in its own dialog now: no native confirm to auto-accept.
  await page.locator(".recall-msg").click();
  await page.waitForSelector(".confirm-card", { timeout: 3000 });
  checkEqual("撤回前先问一次", await page.locator(".confirm-card").count(), 1);
  check("确认框说明文字去向",
    (await page.locator(".confirm-body").innerText()).includes("输入框"),
    await page.locator(".confirm-body").innerText());
  await page.locator(".confirm-ok").click();
  await page.waitForTimeout(500);

  checkEqual("撤回请求带会话与轮次", JSON.stringify(state.recalled), JSON.stringify({
    session_id: "fs_recall_calls", flow_turn_id: "ft_recall_two",
  }));

  const turns = await page.locator(".chat .msg.from-user").allTextContents();
  check("被撤回的一轮从会话流里消失", !turns.some((text) => text.includes("第二问")), turns.join(" | "));
  check("更早的一轮还在", turns.some((text) => text.includes("第一问")), turns.join(" | "));
  checkEqual("文字回到输入框", await page.inputValue(".composer-input"), "第二问：把结论写成报告");

  await page.reload();
  await page.waitForSelector(".composer-input", { timeout: 5000 });
  checkEqual("刷新后回填的文字还在草稿里", await page.inputValue(".composer-input"), "第二问：把结论写成报告");
  check("无 console error", errors.length === 0, errors.join(" | "));
  await context.close();
});

/* ---------- the control follows a turn that ends while the page is open ---------- */
await run("recall: a turn that ends on screen brings the control with it", async () => {
  // The stream delivers one whole turn (ft_live) and the record answers that the
  // control moved to it: the control has to land on that turn without a reload.
  const { context, page, state, errors } = await newPage(browser, { stream: true });
  state.recallableAfter = "ft_live";
  await page.goto(`${base}/s/fs_recall_calls`);
  await page.waitForSelector(".chat .msg.from-user", { timeout: 5000 });

  await page.waitForFunction(() => {
    const control = document.querySelector(".recall-msg");
    const host = control && control.closest(".user-turn");
    return Boolean(host) && host.getAttribute("data-question") === "ft_live";
  }, null, { timeout: 8000 });

  checkEqual("回合结束后按钮自己出现，且只有一个", await page.locator(".recall-msg").count(), 1);
  checkEqual("按钮落在刚结束那一轮的用户消息里",
    await page.locator('.user-turn[data-question="ft_live"] .msg.from-user .recall-msg').count(), 1);
  // Asked for what the page is missing, not for the conversation again: a full
  // reload here would drop the reader's scroll position and open folds.
  check("只为可撤回判定取增量",
    state.recordRequests.some((query) => query.includes("after_seq=") && query.includes("limit=1")),
    state.recordRequests.join(" | "));
  check("无 console error", errors.length === 0, errors.join(" | "));
  await context.close();
});

/* ---------- overview: the counters have their own tab ---------- */
await run("overview: kpi lives in its own tab", async () => {
  const { context, page, errors } = await newPage(browser, {});
  await page.goto(`${base}/s/fs_single_agent`);
  await page.waitForSelector(".composer", { timeout: 5000 });

  // Both used to sit above every view: six counters and a clickable timeline
  // strip floating over the transcript and the tree alike.
  checkEqual("对话视图不显示 KPI", await page.locator(".kpi").count(), 0);
  checkEqual("对话视图不显示时间条", await page.locator(".timeline").count(), 0);

  await page.click('.seg button[data-mode="overview"]');
  await page.waitForSelector(".kpi", { timeout: 3000 });
  const text = await page.locator(".kpi").innerText();
  check("概览列出回合", text.includes("回合"), text.replace(/\n/g, " "));
  const turnsCell = await page.locator(".kpi div").first().innerText();
  check("回合只数用户回合", turnsCell.startsWith("回合\n1"), turnsCell.replace(/\n/g, " "));
  check("执行轮作为副标注", turnsCell.includes("+2 执行轮"), turnsCell.replace(/\n/g, " "));
  // The summary answers what the turn headers do not: cost and where the time went.
  check("概览列出 token", text.includes("Token"));
  check("概览给出总耗时", text.includes("总耗时"), text.replace(/\n/g, " "));
  check("概览列出最慢工具调用", text.includes("最慢工具调用"), text.replace(/\n/g, " "));
  check("模型不再重复出现在概览", !text.includes("demo-model"), text.replace(/\n/g, " "));

  // The strip indexes the session's events and stays clickable from here.
  checkEqual("概览里有一根时间条", await page.locator(".timeline").count(), 1);
  const legend = await page.locator(".timeline .legend").innerText();
  check("时间条带图例", legend.includes("用户") && legend.includes("工具"), legend.replace(/\n/g, " "));
  // A segment opens the event in place: the summary answers its own question
  // instead of handing the reader to another tab.
  await page.locator(".timeline .bar i").first().click();
  await page.waitForSelector(".event-detail", { timeout: 3000 });
  check("点时间条就地展开事件", await page.locator(".event-detail").count() === 1);
  checkEqual("点时间条不切换视图", await page.locator(".kpi").count(), 1);

  await page.click('.seg button[data-mode="tree"]');
  await page.waitForTimeout(250);
  checkEqual("切到结构视图后 KPI 不在", await page.locator(".kpi").count(), 0);

  check("无 console error", errors.length === 0, errors.join(" | "));
  await context.close();
});

/* ---------- tree: one user turn, its execution turns underneath ---------- */
await run("tree: execution turns nest under the user turn", async () => {
  const { context, page, errors } = await newPage(browser, {});
  await page.goto(`${base}/s/fs_multi_agent`);
  await page.waitForSelector(".composer", { timeout: 5000 });

  await page.click('.seg button[data-mode="tree"]');
  await page.waitForSelector('.tnode[data-node="ft_multi"]', { timeout: 3000 });

  const userRow = await page.locator('.tnode[data-node="ft_multi"]').innerText();
  check("用户轮标为回合", userRow.includes("回合"), userRow.replace(/\n/g, " "));

  const execRow = await page.locator('.tnode[data-node="ft_exec"]');
  const execText = await execRow.innerText();
  check("派发轮标为执行轮", execText.includes("执行轮"), execText.replace(/\n/g, " "));
  checkEqual("执行轮挂在用户回合下", await execRow.getAttribute("data-parent"), "ft_multi");

  const indentOf = (selector) => page.locator(selector)
    .evaluate((node) => parseFloat(getComputedStyle(node).paddingLeft) || 0);
  // The indent comes from CSS, and a re-render can replace a node right after
  // the row shows up. Poll until the deeper indent is measurable instead of
  // snapshotting paddingLeft once, which can land on 0 before layout settles.
  let pads;
  try {
    const settled = await page.waitForFunction(() => {
      const userNode = document.querySelector('.tnode[data-node="ft_multi"]');
      const execNode = document.querySelector('.tnode[data-node="ft_exec"]');
      if (!userNode || !execNode) { return false; }
      const userPad = parseFloat(getComputedStyle(userNode).paddingLeft) || 0;
      const execPad = parseFloat(getComputedStyle(execNode).paddingLeft) || 0;
      if (execPad <= userPad || execPad <= 0 || userPad <= 0) { return false; }
      return { user: userPad, exec: execPad };
    }, null, { timeout: 3000 });
    pads = await settled.jsonValue();
  } catch {
    // Fall through to a one-shot read so the assertion still reports the
    // values it saw instead of dying on the wait.
    pads = {
      user: await indentOf('.tnode[data-node="ft_multi"]'),
      exec: await indentOf('.tnode[data-node="ft_exec"]'),
    };
  }
  check("执行轮缩进更深", pads.exec > pads.user, pads.user + " -> " + pads.exec);

  check("无 console error", errors.length === 0, errors.join(" | "));
  await context.close();
});

/* ---------- raw: find the event, copy it ---------- */
await run("raw: filter by type and copy a payload", async () => {
  const { context, page, errors } = await newPage(browser, {});
  await page.goto(`${base}/s/fs_single_agent`);
  await page.waitForSelector(".composer", { timeout: 5000 });

  await page.click('.seg button[data-mode="raw"]');
  await page.waitForSelector(".raw-view tbody tr", { timeout: 3000 });
  const total = await page.locator(".raw-view tbody tr").count();
  check("原始视图列出全部事件", total >= 9, String(total));
  check("默认显示全部计数",
    (await page.locator(".raw-count").innerText()).startsWith(String(total)),
    await page.locator(".raw-count").innerText());

  // The raw view is rebuilt whenever the session record repaints, so the wait
  // goes on the visible row count rather than on a fixed sleep, and the filter
  // text has to survive the rebuild that replaces the input.
  const visibleRows = () => page.locator(".raw-view tbody tr:not(.hidden)").count();
  const waitVisibleRows = (want) => page.waitForFunction(
    (expected) => document.querySelectorAll(".raw-view tbody tr:not(.hidden)").length === expected,
    want, { timeout: 3000 }).catch(() => {});

  await page.fill(".raw-filter", "tool_call");
  await waitVisibleRows(2);
  const filtered = await visibleRows();
  check("按 type 过滤后只剩工具事件", filtered === 2, String(filtered));
  check("过滤后计数同步更新",
    (await page.locator(".raw-count").innerText()) === `${filtered} / ${total} 条`,
    await page.locator(".raw-count").innerText());

  await page.click('.seg button[data-mode="tree"]');
  await page.click('.seg button[data-mode="raw"]');
  await page.waitForSelector(".raw-filter", { timeout: 3000 });
  checkEqual("重绘后过滤词仍在", await page.inputValue(".raw-filter"), "tool_call");
  checkEqual("重绘后过滤结果仍在", await visibleRows(), 2);

  // A record repaint rebuilds the raw view with a fresh input: text typed into
  // the replaced input is lost with the old node, and the row count read from
  // it is stale. Keep filling until the current input holds the text and the
  // visible rows match it.
  const filterTo = async (text, want) => {
    for (let attempt = 0; attempt < 20; attempt += 1) {
      await page.fill(".raw-filter", text);
      await waitVisibleRows(want);
      if (await page.inputValue(".raw-filter") === text && await visibleRows() === want) { return; }
      await page.waitForTimeout(50);
    }
  };

  await filterTo("no-such-type", 0);
  checkEqual("无匹配时没有行", await visibleRows(), 0);

  await filterTo("", total);
  checkEqual("清空过滤后恢复全部", await visibleRows(), total);
  checkEqual("每行都有复制按钮", await page.locator(".raw-view .copy-payload").count(), total);

  check("无 console error", errors.length === 0, errors.join(" | "));
  await context.close();
});

/* ---------- node detail: cost and output, not just event names ---------- */
await run("tree: node detail aggregates the node", async () => {
  const { context, page, errors } = await newPage(browser, {});
  await page.goto(`${base}/s/fs_multi_agent`);
  await page.waitForSelector(".composer", { timeout: 5000 });

  await page.click('.seg button[data-mode="tree"]');
  await page.waitForSelector('.tnode[data-node="tt_probe"]', { timeout: 3000 });
  await page.click('.tnode[data-node="tt_probe"]');
  await page.waitForSelector("#node-detail .node-metrics", { timeout: 3000 });

  const metrics = await page.locator("#node-detail .node-metrics").innerText();
  check("详情给出模型", metrics.includes("模型"), metrics.replace(/\n/g, " "));
  check("详情给出事件条数", metrics.includes("事件"), metrics.replace(/\n/g, " "));
  check("详情仍列出节点事件",
    (await page.locator("#node-detail table.raw tbody tr").count()) >= 1);

  check("无 console error", errors.length === 0, errors.join(" | "));
  await context.close();
});

/* ---------- tree on demand: the record page does not ship the execution tree ---------- */
await run("tree: the execution tree is fetched when its view is opened", async () => {
  const { context, page, state, errors } = await newPage(browser, { stripNodes: true });
  await page.goto(`${base}/s/fs_team_tree`);
  await page.waitForSelector(".chat .cs-node", { state: "attached", timeout: 5000 });
  await page.waitForTimeout(200);
  checkEqual("打开对话不拉执行树", state.nodesRequests, 0);

  await page.click('.seg button[data-mode="tree"]');
  await page.waitForSelector(".tnode[data-node]", { timeout: 5000 });
  checkEqual("切到结构视图才拉执行树", state.nodesRequests, 1);
  check("结构视图仍画出节点", (await page.locator(".tnode").count()) >= 1,
    String(await page.locator(".tnode").count()));

  check("无 console error", errors.length === 0, errors.join(" | "));
  await context.close();
});

/* ---------- links in a model message are clickable ---------- */
await run("links: a URL in a message is clickable", async () => {
  const { context, page, errors } = await newPage(browser, {});
  await page.goto(`${base}/s/fs_links`);
  await page.waitForSelector(".chat .md", { timeout: 5000 });

  const hrefs = await page.evaluate(() =>
    Array.from(document.querySelectorAll(".chat .md a")).map((node) => node.getAttribute("href")));
  const has = (href) => hrefs.includes(href);

  // The reported case: the model bolds the URL, so the link sits inside <strong>.
  check("粗体里的链接可点", has("https://github.com/janostudio/heron-ai/pull/88"), hrefs.join(" | "));
  // Bare URLs are what models paste most: no [](), no <>.
  check("裸链接可点", has("https://example.com/paren"), hrefs.join(" | "));
  check("列表里的链接可点", has("https://example.com/list"), hrefs.join(" | "));
  check("表格里的链接可点", has("https://example.com/table"), hrefs.join(" | "));
  check("[文字](链接) 仍可点", has("https://example.com/md-link"), hrefs.join(" | "));

  // The sentence, not the URL, owns the punctuation after it.
  check("句末句号不进链接", has("https://example.com/a") && !has("https://example.com/a."), hrefs.join(" | "));
  check("URL 自带的右括号保留", has("https://en.wikipedia.org/wiki/Foo_(bar)"), hrefs.join(" | "));
  // A CJK sentence runs straight into the URL; neither side should swallow the other.
  check("中文不进链接", has("https://example.com/zh"), hrefs.join(" | "));

  // Two things that must stay text: code is shown as written, and a path on
  // this page is not an outbound link.
  const code = await page.locator(".chat .md code").first().textContent();
  checkEqual("代码里的 URL 保持原样", code, "https://example.com/code");
  check("页面内路径不当外链", !hrefs.some((href) => href && href.startsWith("/s/")), hrefs.join(" | "));

  // An outbound link must not be routed by the page's own click handler, which
  // would turn a click into a pushState to an unknown path.
  checkEqual("外链不走页面路由", await page.locator(".chat .md a[data-link]").count(), 0);
  const target = await page.locator(".chat .md a").first().getAttribute("target");
  checkEqual("外链新窗口打开", target, "_blank");

  check("无 console error", errors.length === 0, errors.join(" | "));
  await context.close();
});

/* ---------- the config entry opens and closes the page it names ---------- */
/* ---------- config: a model switch is a change on its own ---------- */
/* ---------- sidebar: state of a session nobody is looking at ---------- */
await run("sidebar: a running session keeps reporting after you leave it", async () => {
  const { context, page, state, errors } = await newPage(browser, { token: TOKEN });
  await page.goto(`${base}/s/fs_single_agent`);
  await page.waitForSelector('.row[data-id="fs_multi_agent"]', { timeout: 8000 });

  const row = page.locator('.row[data-id="fs_multi_agent"]');
  checkEqual("打开别的会话时，它在侧栏标着执行中", await row.getAttribute("data-state"), "running");

  // The turn ends while the reader is looking at a different conversation: the
  // row has to follow, or the only place to watch work they are not reading says
  // "running" forever.
  const statesBefore = state.stateRequests;
  state.sessionStates = { fs_multi_agent: "done" };
  await page.waitForTimeout(4500);
  check("侧栏会问状态接口确认状态", state.stateRequests > statesBefore,
    `state 请求 ${statesBefore} -> ${state.stateRequests}`);
  checkEqual("离开后仍能看到它结束", await row.getAttribute("data-state"), "done");
  check("结束状态不再占着标签位", (await row.locator(".row-state").count()) === 0);
  check("无 console error", errors.length === 0, errors.join(" | "));
  await context.close();
});

await run("config: changing the default model is a change", async () => {
  const { context, page, state, errors } = await newPage(browser, { token: TOKEN });
  await page.goto(`${base}/config`);
  await page.waitForSelector(".config-tab", { timeout: 8000 });
  await page.click('[data-config-action="edit"]');
  // The chosen value lives in a hidden input, so "attached" is the state to wait
  // for: waiting for it to be visible never resolves.
  await page.waitForSelector("[data-default-model]", { state: "attached", timeout: 5000 });

  const select = page.locator(".combo:has([data-default-model])");
  await select.locator(".combo-trigger").click();
  await select.locator(".combo-opt").filter({ hasText: "model-b" }).first().click();
  await page.click('[data-config-action="save"]');
  await page.waitForTimeout(500);

  // The default model travels to its own endpoint, so the "nothing changed"
  // gate has to account for it: it looked only at settings paths and agent
  // edits, and answered 没有改动 for a model switch that never got sent.
  const notice = await page.locator(".config-notice").innerText();
  check("只改默认模型不算没改动", !notice.includes("没有改动"), notice);
  checkEqual("默认模型改动发出一次", state.defaultModelUpdates.length, 1);
  checkEqual("请求带新模型", (state.defaultModelUpdates[0] || {}).model, "model-b");
  check("无 console error", errors.length === 0, errors.join(" | "));
  await context.close();
});

await run("config: the sidebar entry closes the page it opened", async () => {
  const { context, page } = await newPage(browser, { token: TOKEN });
  await page.goto(`${base}/`);
  await page.waitForSelector(".row", { timeout: 5000 });
  const metas = await page.locator(".row .meta").evaluateAll((nodes) => nodes.map((n) => n.textContent.trim()));
  check("列表元信息不再带 tok", metas.every((text) => !/\btok\b/.test(text)), metas[0]);

  await page.click(".side-foot-link");
  await page.waitForFunction(() => location.pathname === "/config");
  checkEqual("首次点击进入配置", new URL(page.url()).pathname, "/config");
  await page.click(".side-foot-link");
  await page.waitForFunction(() => location.pathname === "/", null, { timeout: 3000 });
  checkEqual("再次点击关闭配置", new URL(page.url()).pathname, "/");
  await context.close();
});

/* ---------- every agent reply ends with a copy icon ---------- */
await run("record: every agent reply ends with a copy icon", async () => {
  const { context, page, errors } = await newPage(browser, { token: TOKEN });
  await context.grantPermissions(["clipboard-read", "clipboard-write"]);
  await page.goto(`${base}/s/fs_single_agent`);
  await page.waitForSelector(".msg.from-agent", { timeout: 5000 });
  const last = page.locator(".ut-answer").first();
  const copy = last.locator(".copy-msg");
  checkEqual("每条回复一个复制按钮", await copy.count(), 1);
  check("复制按钮在消息末尾",
    await last.evaluate((node) => node.lastElementChild === node.querySelector(".copy-msg")));
  check("复制按钮是图标", (await copy.innerText()).trim() === "", await copy.innerText());
  await copy.click();
  const clip = await page.evaluate(() => navigator.clipboard.readText());
  check("复制的是回复原文", clip.includes("**要点**") && clip.includes("```bash"), clip.slice(0, 60));
  check("无 console error", errors.length === 0, errors.join(" | "));
  await context.close();
});

/* ---------- a folded turn says what it cost, at its own end ---------- */
await run("record: a folded turn carries its own usage, at the turn's end", async () => {
  const { context, page } = await newPage(browser, { token: TOKEN });
  await page.goto(`${base}/s/fs_folded_usage`);
  await page.waitForSelector(".turn", { state: "attached", timeout: 5000 });
  await openTimeline(page);
  // The turn arrived without its agent events, so the numbers can only come from
  // the page's turn record — that is the whole point of carrying them there.
  const foot = await page.locator(".turn .turn-foot .turn-usage").innerText();
  check("折叠轮有用量", /demo-model/.test(foot) && /12k \/ 244/.test(foot), foot);
  check("折叠轮有缓存命中", /缓存 73%/.test(foot), foot);
  const last = await page.locator(".turn").first().evaluate((node) => node.lastElementChild.className);
  check("用量在回合末尾", last.includes("turn-foot"), last);
  const headCount = await page.locator(".turn-head").count();
  const head = headCount ? await page.locator(".turn-head").first().innerText() : "";
  check("回合头不再带用量", !/demo-model/.test(head) && !/\d+k \//.test(head), head);
  await context.close();
});

/* ---------- the header totals open a card with the rest ---------- */
await run("record: the header totals open a card with the rest", async () => {
  const { context, page } = await newPage(browser, { token: TOKEN });
  await page.goto(`${base}/s/fs_single_agent`);
  await page.waitForSelector(".stats-toggle", { timeout: 5000 });
  const shown = await page.locator(".stats-toggle .stat")
    .evaluateAll((nodes) => nodes.map((node) => node.getAttribute("data-stat")));
  checkEqual("页头只留输入与输出", JSON.stringify(shown), JSON.stringify(["input", "output"]));
  check("卡片默认收起", await page.locator(".stats-pop").isHidden());
  const modesBefore = await page.locator(".modes").boundingBox();
  await page.locator(".stats-toggle").click();
  check("点击后展开卡片", await page.locator(".stats-pop").isVisible());
  const modesAfter = await page.locator(".modes").boundingBox();
  check("展开不推动下方内容", Math.abs(modesAfter.y - modesBefore.y) < 1,
    `${modesBefore.y} → ${modesAfter.y}`);
  check("卡片是浮层", await page.locator(".stats-pop").evaluate(
    (node) => getComputedStyle(node).position) === "absolute");
  const card = (await page.locator(".stats-pop").innerText()).replace(/\s+/g, " ");
  check("卡片含回合与工具", /回合/.test(card) && /工具/.test(card), card);
  check("卡片含缓存命中与明细", /缓存命中/.test(card) && /命中 \/ 未命中/.test(card), card);
  await page.mouse.click(20, 600);
  check("点外部关闭", await page.locator(".stats-pop").isHidden());
  await page.locator(".stats-toggle").click();
  await page.keyboard.press("Escape");
  check("Esc 关闭", await page.locator(".stats-pop").isHidden());
  await context.close();
});

/* ---------- the card's cache numbers follow the stream ---------- */
await run("record: the card's cache numbers follow the stream", async () => {
  // The card is painted from the record snapshot, so the usage the stream
  // reports afterwards has to be folded into its two cache rows as it arrives.
  streamStartDelayMs = 800;
  const { context, page, errors } = await newPage(browser, { stream: true });
  try {
    await page.goto(`${base}/s/fs_open_turn`);
    await page.waitForSelector(".stats-toggle", { timeout: 5000 });
    await page.locator(".stats-toggle").click();
    const cardRows = () => page.evaluate(() => {
      const rows = {};
      document.querySelectorAll(".stats-pop .pop-row").forEach((node) => {
        rows[node.querySelector(".pop-label").textContent] = node.querySelector("b").textContent;
      });
      return rows;
    });
    const before = await cardRows();
    checkEqual("卡片先显示快照的缓存命中率", before["缓存命中"], "90%");
    checkEqual("卡片先显示快照的命中与未命中", before["命中 / 未命中"], "900 / 100");
    await page.waitForFunction(() => {
      const hit = Array.from(document.querySelectorAll(".stats-pop .pop-row"))
        .find((node) => node.querySelector(".pop-label").textContent === "缓存命中");
      return Boolean(hit) && hit.querySelector("b").textContent !== "90%";
    }, null, { timeout: 8000 });
    const after = await cardRows();
    checkEqual("流里的用量计入缓存命中率", after["缓存命中"], "85%");
    checkEqual("流里的用量计入命中与未命中", after["命中 / 未命中"], "1.1k / 200");
    check("无 console error", errors.length === 0, errors.join(" | "));
  } finally {
    await context.close();
    streamStartDelayMs = 0;
  }
});

/* ---------- snapshot reports the cache, stream does not: AND shows a dash ---------- */
await run("record: the card's cache flag folds snapshot and stream with AND", async () => {
  // The snapshot says cache_reported=true (90% hit); the streamed model response
  // reports no cache at all (cache_reported=false). Go's Accumulate folds usage
  // with AND, so the card must stop showing a rate and print a dash — the same
  // rule the Go side uses for an aggregate over an unreported contributor.
  streamStartDelayMs = 800;
  const { context, page, errors } = await newPage(browser, { stream: true });
  try {
    await page.goto(base + "/s/fs_open_turn_unreported");
    await page.waitForSelector(".stats-toggle", { timeout: 5000 });
    await page.locator(".stats-toggle").click();
    const hitRow = () => page.evaluate(() => {
      const node = Array.from(document.querySelectorAll(".stats-pop .pop-row"))
        .find((item) => item.querySelector(".pop-label").textContent === "缓存命中");
      return node ? node.querySelector("b").textContent : "";
    });
    checkEqual("卡片先显示快照的缓存命中率", await hitRow(), "90%");
    await page.waitForFunction(() => {
      const node = Array.from(document.querySelectorAll(".stats-pop .pop-row"))
        .find((item) => item.querySelector(".pop-label").textContent === "缓存命中");
      return Boolean(node) && node.querySelector("b").textContent === "—";
    }, null, { timeout: 8000 });
    checkEqual("流里未报告缓存后命中率显示破折号", await hitRow(), "—");
    check("无 console error", errors.length === 0, errors.join(" | "));
  } finally {
    await context.close();
    streamStartDelayMs = 0;
  }
});

/* ---------- the page title is the conversation's, not the loaded page's ---------- */
await run("record: the title is the server's, not the loaded page's", async () => {
  const { context, page } = await newPage(browser, { token: TOKEN });
  await page.goto(`${base}/s/fs_title_server`);
  await page.waitForSelector(".session-title", { timeout: 5000 });
  // The fixture's turns say 第一问的内容 while the session carries its own name:
  // the header has to show the name, so a paged record does not retitle itself.
  checkEqual("标题取服务端字段", (await page.locator(".session-title").innerText()).trim(), "服务端定的名字");
  await context.close();
});

/* ---------- mobile: the narrow layout ----------
 * The layout under test lives entirely in media queries, so it is only reachable
 * from a context that reports itself as a phone: a small viewport alone leaves
 * `pointer` and `hover` at their desktop values. */
const MOBILE = { viewport: { width: 390, height: 844 }, deviceScaleFactor: 3, isMobile: true, hasTouch: true };

await run("mobile: no page scrolls sideways", async () => {
  const { context, page, errors } = await newPage(browser, { ...MOBILE, token: TOKEN });
  for (const target of ["/", "/s/fs_single_agent", "/s/fs_links", "/config"]) {
    await page.goto(`${base}${target}`);
    await page.waitForTimeout(300);
    const width = await page.evaluate(() => ({
      scroll: document.documentElement.scrollWidth,
      client: document.documentElement.clientWidth,
    }));
    check(`${target} 无横向溢出`, width.scroll <= width.client, `${width.scroll} > ${width.client}`);
  }
  check("无 console error", errors.length === 0, errors.join(" | "));
  await context.close();
});

await run("mobile: touch targets and the composer field", async () => {
  const { context, page } = await newPage(browser, { ...MOBILE, token: TOKEN });

  await page.goto(`${base}/`);
  await page.waitForSelector(".row", { timeout: 5000 });
  const row = await page.locator(".row").first().boundingBox();
  check("会话行 ≥ 56", row.height >= 56, String(row.height));
  const archive = page.locator(".row-archive").first();
  const archiveStyle = await archive.evaluate((node) => getComputedStyle(node).opacity);
  // Reachable without hover, but held back so a bin on every row does not shout
  // louder than the titles beside it.
  check("归档入口在触屏上可见且不抢眼", Number(archiveStyle) > 0.3 && Number(archiveStyle) < 0.6, archiveStyle);
  const archiveBox = await archive.boundingBox();
  check("归档入口 ≥ 40", archiveBox.width >= 40 && archiveBox.height >= 40,
    `${archiveBox.width}x${archiveBox.height}`);

  await page.goto(`${base}/s/fs_single_agent`);
  await page.waitForSelector(".composer-input", { timeout: 5000 });
  const heading = page.locator(".session-title");
  check("会话页显示标题", await heading.isVisible());
  checkEqual("标题取第一句", (await heading.innerText()).trim(), "看看当前目录");
  const headingBox = await heading.boundingBox();
  check("标题在屏幕内", headingBox.x >= 0 && headingBox.x + headingBox.width <= 391,
    JSON.stringify(headingBox));
  const field = await page.locator(".composer-input").evaluate((node) => parseFloat(getComputedStyle(node).fontSize));
  check("输入框字号 ≥ 16", field >= 16, String(field));
  const send = await page.locator(".composer-send").boundingBox();
  check("发送键 ≥ 40", send.height >= 40, String(send.height));
  await context.close();
});

await run("mobile: one panel at a time", async () => {
  const { context, page, errors } = await newPage(browser, { ...MOBILE, token: TOKEN });
  await page.goto(`${base}/`);
  await page.waitForSelector(".row", { timeout: 5000 });
  const list = await page.evaluate(() => {
    const sidebar = document.getElementById("sidebar");
    const app = document.getElementById("app");
    return {
      listView: document.querySelector(".shell").classList.contains("list-view"),
      sidebarDisplay: getComputedStyle(sidebar).display,
      appDisplay: getComputedStyle(app).display,
      sidebarHeight: Math.round(sidebar.getBoundingClientRect().height),
      viewport: window.innerHeight,
    };
  });
  check("列表页标记 list-view", list.listView);
  check("列表页侧栏占满屏幕",
    list.sidebarDisplay === "flex" && list.sidebarHeight >= list.viewport - 2,
    `${list.sidebarDisplay}/${list.sidebarHeight}/${list.viewport}`);
  check("列表页不显示聊天区", list.appDisplay === "none", list.appDisplay);

  await page.locator(".side-rows .row").first().click();
  await page.waitForSelector(".composer-input", { timeout: 15000 });
  const record = await page.evaluate(() => {
    const sidebar = document.getElementById("sidebar");
    const app = document.getElementById("app");
    const back = document.querySelector(".back-link.back-left");
    const box = back && back.getBoundingClientRect();
    return {
      sidebarDisplay: getComputedStyle(sidebar).display,
      appDisplay: getComputedStyle(app).display,
      appHeight: Math.round(app.getBoundingClientRect().height),
      viewport: window.innerHeight,
      backVisible: Boolean(box && box.width > 0),
      backLeft: box ? Math.round(box.x) : null,
      title: (document.querySelector(".session-title") || {}).textContent || "",
    };
  });
  check("会话页不再显示侧栏", record.sidebarDisplay === "none", record.sidebarDisplay);
  check("会话页占满屏幕",
    record.appDisplay !== "none" && record.appHeight >= record.viewport - 2,
    `${record.appDisplay}/${record.appHeight}/${record.viewport}`);
  check("会话页左上角有返回", record.backVisible && record.backLeft < 40, JSON.stringify(record));
  check("会话页仍有标题", record.title.trim().length > 0, record.title);
  const visibleStats = await page.evaluate(() => [...document.querySelectorAll(".stats-toggle .stat")]
    .filter((node) => getComputedStyle(node).display !== "none")
    .map((node) => node.getAttribute("data-stat")));
  check("移动端页头留输入与输出",
    JSON.stringify(visibleStats) === JSON.stringify(["input", "output"]),
    JSON.stringify(visibleStats));

  await page.locator(".back-link.back-left").click();
  await page.waitForFunction(() => location.pathname === "/");
  check("返回回到列表", new URL(page.url()).pathname === "/", page.url());
  check("无 console error", errors.length === 0, errors.join(" | "));
  await context.close();
});

await run("mobile: the preview sheet closes by button and by pull", async () => {
  const { context, page } = await newPage(browser, { ...MOBILE, token: TOKEN });
  await page.goto(`${base}/s/fs_links?preview=./docs/note.md`);
  await page.waitForSelector("#preview:not([hidden])", { timeout: 5000 });

  const close = await page.locator(".p-close").boundingBox();
  check("关闭按钮 ≥ 44", close.width >= 44 && close.height >= 44, `${close.width}x${close.height}`);
  const actions = await page.locator(".p-actions .iconbtn").evaluateAll((nodes) =>
    nodes.map((node) => {
      const box = node.getBoundingClientRect();
      return `${Math.round(box.width)}x${Math.round(box.height)}`;
    }));
  check("预览头动作 ≥ 44", actions.length > 0 && actions.every((size) => {
    const [width, height] = size.split("x").map(Number);
    return width >= 44 && height >= 44;
  }), actions.join(" | "));

  await page.evaluate(() => {
    const panel = document.getElementById("preview");
    const make = (y) => new Touch({ identifier: 1, target: panel, clientX: 200, clientY: y });
    panel.dispatchEvent(new TouchEvent("touchstart", { touches: [make(200)], bubbles: true }));
    panel.dispatchEvent(new TouchEvent("touchmove", { touches: [make(400)], bubbles: true }));
    panel.dispatchEvent(new TouchEvent("touchend", { touches: [], bubbles: true }));
  });
  await page.waitForSelector("#preview[hidden]", { state: "attached", timeout: 3000 });
  check("下滑关闭预览", await page.evaluate(() => document.getElementById("preview").hidden));
  await context.close();
});

await run("mobile: the keyboard lifts the composer, not the card", async () => {
  const { context, page } = await newPage(browser, { ...MOBILE, token: TOKEN });
  await page.goto(`${base}/s/fs_ask`);
  await page.waitForSelector(".ask-card", { timeout: 5000 });
  await page.evaluate(() => document.documentElement.style.setProperty("--kb-h", "300px"));
  await page.waitForTimeout(120);
  const layout = await page.evaluate(() => {
    const composer = document.querySelector(".composer").getBoundingClientRect();
    const card = document.querySelector(".ask-card").getBoundingClientRect();
    return { bottom: composer.bottom, top: composer.top, inner: window.innerHeight,
      cardBottom: card.bottom };
  });
  check("让位后卡片仍在 composer 之上", layout.cardBottom <= layout.top + 1, `${layout.cardBottom} / ${layout.top}`);
  // The keyboard's height is what the composer gives way by; with the sidebar
  // band above it, both can end up scrolled rather than all on screen at once.
  const margin = await page.locator(".composer").evaluate((node) => getComputedStyle(node).marginBottom);
  check("键盘让位生效", margin === "300px", margin);
  await context.close();
});

await run("mobile: the two wider layouts are untouched", async () => {
  const wide = await newPage(browser, { viewport: { width: 1024, height: 768 }, token: TOKEN });
  await wide.page.goto(`${base}/s/fs_single_agent`);
  await wide.page.waitForSelector(".composer-input", { timeout: 5000 });
  const three = await wide.page.evaluate(() => ({
    sidebar: document.getElementById("sidebar").getBoundingClientRect().width,
    position: getComputedStyle(document.getElementById("sidebar")).position,
  }));
  check("1024 侧栏常驻 288", Math.round(three.sidebar) === 288, String(three.sidebar));
  // relative is still in the flow (the rail owns an absolutely positioned line
  // for its loading state); what this guards against is fixed/absolute, which
  // would take the rail out of the column.
  check("1024 侧栏在文档流内", ["static", "relative"].includes(three.position), three.position);
  await wide.context.close();

  const mid = await newPage(browser, { viewport: { width: 700, height: 900 }, token: TOKEN });
  await mid.page.goto(`${base}/`);
  await mid.page.waitForSelector(".row", { timeout: 5000 });
  const narrow = await mid.page.evaluate(() => ({
    listView: document.querySelector(".shell").classList.contains("list-view"),
    sidebarDisplay: getComputedStyle(document.getElementById("sidebar")).display,
    appDisplay: getComputedStyle(document.getElementById("app")).display,
  }));
  check("700 也是单视图", narrow.listView && narrow.sidebarDisplay === "flex" && narrow.appDisplay === "none",
    JSON.stringify(narrow));
  await mid.context.close();
});

await run("mobile: the config page has a way back and every field is 16px", async () => {
  const { context, page, errors } = await newPage(browser, { ...MOBILE, token: TOKEN });
  await page.goto(`${base}/config`);
  await page.waitForSelector(".config-panel", { timeout: 5000 });
  const back = page.locator(".back-link");
  check("配置页有返回列表入口", await back.isVisible());
  const backBox = await back.boundingBox();
  check("返回入口 ≥ 44 高", backBox.height >= 44, String(backBox.height));
  // The list is a band above the page here, so the way back belongs in the
  // header's right corner rather than on the edge the sidebar used to occupy.
  // Its y is below that band: the sidebar keeps its share of the screen.
  const header = await page.evaluate(() => {
    const sidebar = document.getElementById("sidebar").getBoundingClientRect();
    return { sidebarBottom: Math.round(sidebar.bottom) };
  });
  check("返回入口在右上角", backBox.x > 390 / 2 && backBox.y < header.sidebarBottom + 80,
    JSON.stringify({ x: backBox.x, y: backBox.y, sidebarBottom: header.sidebarBottom }));

  // The config page only grows fields in edit mode, which is where a phone's
  // automatic zoom would hit hardest.
  const edit = page.locator('[data-config-action="edit"]');
  if (await edit.count()) {
    await edit.tap();
    await page.waitForTimeout(300);
  }
  const small = await page.evaluate(() => {
    const out = [];
    for (const node of document.querySelectorAll("input, textarea, select")) {
      const type = (node.getAttribute("type") || "").toLowerCase();
      // Checkboxes and radios have no text to zoom; a hidden file input has no size.
      if (type === "hidden" || type === "file" || type === "checkbox" || type === "radio") { continue; }
      const box = node.getBoundingClientRect();
      if (box.width === 0 || box.height === 0) { continue; }
      const size = parseFloat(getComputedStyle(node).fontSize);
      if (size < 16) { out.push(`${node.className}:${size}`); }
    }
    return out;
  });
  check("可见输入框字号 ≥ 16", small.length === 0, small.join(" | "));

  await back.click();
  await page.waitForFunction(() => location.pathname === "/");
  check("返回入口回到列表", new URL(page.url()).pathname === "/", page.url());
  check("无 console error", errors.length === 0, errors.join(" | "));
  await context.close();
});

/* ---------- one runtime state shared by the sidebar, header and composer ---------- */
await run("runtime state: waiting reads the same in the row, the header and the composer", async () => {
  const { context, page, errors } = await newPage(browser, { viewport: { width: 1280, height: 720 } });
  await page.goto(`${base}/s/fs_ask`);
  await page.waitForSelector(".composer-input", { timeout: 5000 });
  await page.waitForFunction(() => {
    const row = document.querySelector('.row[data-id="fs_ask"]');
    return Boolean(row) && row.getAttribute("data-state") === "waiting";
  }, null, { timeout: 5000 });

  const row = page.locator('.row[data-id="fs_ask"]');
  checkEqual("侧边栏一行标着等待确认", await row.getAttribute("data-state"), "waiting");
  const pill = page.locator(".live-pill");
  check("顶栏状态同样标着等待确认",
    await pill.isVisible() && (await pill.innerText()).includes("等待确认"),
    `${await pill.isVisible()} / ${await pill.innerText()}`);
  const status = page.locator(".composer-status");
  check("输入框状态也是等待确认",
    (await status.innerText()).includes("等待确认"), await status.innerText());
  check("等待确认时不显示停止按钮", await page.locator(".composer-stop").isVisible() === false);
  check("无 console error", errors.length === 0, errors.join(" | "));
  await context.close();
});

/* ---------- tasks: rail, focus view, composer target ---------- */
await run("tasks: rail lists tasks, focus filters the transcript and aims the composer", async () => {
  const { context, page, state, errors } = await newPage(browser, { viewport: { width: 1280, height: 720 } });
  await page.goto(`${base}/s/fs_tasks`);
  await page.waitForSelector(".task-row", { timeout: 5000 });
  checkEqual("任务区按 task_key 列出两件事", await page.locator(".task-row").count(), 2);
  checkEqual("进行中的任务排在前面",
    await page.locator(".task-row").first().getAttribute("data-state"), "running");
  checkEqual("任务计数", await page.locator(".task-head .task-count").innerText(), "2");
  checkEqual("状态筛选带计数",
    await page.locator('.task-chip[data-state="running"] .task-chip-count').innerText(), "1");
  checkEqual("未聚焦时任务列没有选中行", await page.locator(".task-row.active").count(), 0);
  const whole = await page.locator(".chat").innerText();
  check("整会话包含入口与两个任务",
    whole.includes("入口先分头安排") && whole.includes("任务 A 的排查") && whole.includes("任务 B 的排查"));

  const taskRecordLoaded = page.waitForResponse((response) =>
    response.url().includes("/head") && response.url().includes("task_key=task-a"));
  await page.locator('.task-row[data-task-key="task-a"]').click();
  await Promise.all([taskRecordLoaded]);
  await page.waitForSelector('.task-row.active[data-task-key="task-a"]', { timeout: 5000 });
  await page.waitForTimeout(100);
  check("地址带 task 参数", page.url().includes("task=task-a"), page.url());
  check("任务列选中行显示标题", (await page.locator(".task-row.active .task-row-title").innerText()).includes("查一下发布失败"));
  checkEqual("任务列选中行写状态", await page.locator(".task-row.active .task-row-state").innerText(), "已完成");
  checkEqual("聊天列不再有置顶焦点条", await page.locator(".task-focus").count(), 0);
  const focused = await page.locator(".chat").innerText();
  check("只显示本任务的执行", focused.includes("任务 A 的排查"));
  check("别的任务不出现", !focused.includes("任务 B 的排查"));
  check("共享入口的过程不出现", !focused.includes("入口先分头安排"));
  check("问题的答复还留着", focused.includes("已安排两路排查"));
  checkEqual("任务列表里选中行高亮",
    await page.locator(".task-row.active").getAttribute("data-task-key"), "task-a");

  checkEqual("任务视图保留运行与结构页签",
    (await page.locator('.seg button[data-mode="run"]').count()) +
    (await page.locator('.seg button[data-mode="tree"]').count()), 2);
  check("任务页的首屏请求带 task_key",
    state.headRequests.some((query) => query.includes("task_key=task-a")),
    state.headRequests.join(" | "));

  // The tree view reads the task's nodes through the same filter.
  const treeRequest = page.waitForRequest((request) => request.url().includes("/nodes?task_key=task-a"), { timeout: 5000 });
  await page.locator('.seg button[data-mode="tree"]').click();
  const treeURL = new URL((await treeRequest).url());
  check("结构页签按任务取执行树", treeURL.searchParams.get("task_key") === "task-a", treeURL.search);
  await page.waitForTimeout(200);
  check("任务结构页签无读取错误", await page.locator(".error-box").count() === 0);

  // The run board draws this task's Team only, from the task-scoped topology.
  await page.locator('.seg button[data-mode="run"]').click();
  await page.waitForSelector(".run-node", { timeout: 5000 });
  const runTeams = await page.locator(".run-node").evaluateAll((nodes) => nodes.map((node) => node.getAttribute("data-team")));
  check("运行板只画本任务的 team", runTeams.length === 1 && runTeams[0] === "worker", runTeams.join(" | "));
  await page.locator('.seg button[data-mode="chat"]').click();
  await page.waitForSelector(".composer-input", { timeout: 5000 });
  checkEqual("输入框带任务目标", await page.locator(".composer-task-key").innerText(), "task-a");
  checkEqual("没有发给下拉框", await page.locator(".composer-task-target").count(), 0);
  check("任务条说明回复默认发给入口",
    (await page.locator(".composer-task-hint").innerText()).includes("入口"),
    await page.locator(".composer-task-hint").innerText());
  await page.fill(".composer-input", "接着看这个问题");
  await page.press(".composer-input", "Enter");
  await page.waitForTimeout(300);
  check("发送请求体按默认入口并带 reply_task_key",
    state.sent && state.sent.body.reply_task_key === "task-a" && !state.sent.body.team && !state.sent.body.task_key,
    JSON.stringify(state.sent && state.sent.body));
  check("回复后仍留在任务视图",
    page.url().includes("task=task-a") && await page.locator(".task-row.active").count() === 1, page.url());

  // An explicit @ leaves the task: the page returns to the whole conversation.
  await page.fill(".composer-input", "@other 单独问这个");
  await page.press(".composer-input", "Enter");
  await page.waitForFunction(() => !location.search.includes("task=") && !document.querySelector(".task-row.active"),
    null, { timeout: 5000 });
  check("显式 @ 回到整会话", !page.url().includes("task="), page.url());
  checkEqual("回到整会话后任务列没有选中行", await page.locator(".task-row.active").count(), 0);
  check("显式 @ 的消息不继承任务目标",
    state.sent && !state.sent.body.task_key && !state.sent.body.team && !state.sent.body.reply_task_key,
    JSON.stringify(state.sent && state.sent.body));

  await page.goto(`${base}/s/fs_tasks?task=task-b`);
  await page.waitForSelector('.task-row.active[data-task-key="task-b"]', { timeout: 5000 });
  check("直达任务链接生效", (await page.locator(".task-row.active .task-row-title").innerText()).includes("查一下回滚记录"));
  await page.locator('.task-row.active[data-task-key="task-b"]').click();
  await page.waitForFunction(() => !location.search.includes("task=") && !document.querySelector(".task-row.active"),
    null, { timeout: 5000 });
  check("再点选中任务行退出任务视图", !page.url().includes("task="), page.url());
  checkEqual("退出后任务列没有选中行", await page.locator(".task-row.active").count(), 0);
  await page.waitForFunction(() => {
    const chat = document.querySelector(".chat");
    return Boolean(chat) && chat.innerText.includes("入口先分头安排");
  }, null, { timeout: 5000 });
  check("退出后回到整会话内容", (await page.locator(".chat").innerText()).includes("入口先分头安排"));

  check("无 console error", errors.length === 0, errors.join(" | "));

  // A task_key that names nothing answers 404 and the page says so instead of
  // showing an empty conversation (the browser logs the 404 itself, so this
  // runs after the console assertion above).
  await page.goto(`${base}/s/fs_tasks?task=task-zzz`);
  await page.waitForSelector(".error-box", { timeout: 5000 });
  check("未知任务提示任务不存在", (await page.locator(".error-box").innerText()).includes("该任务不存在"));

  await context.close();
});

/* ---------- the task rail and a task view follow the stream ---------- */
await run("tasks: the rail follows the stream without a reload", async () => {
  // The rail is the page's own panel, not part of the transcript: it used to
  // be drawn on the route change only, so a task ending in the open stream
  // kept its old state until a reload.
  const { context, page, state, errors } = await newPage(browser, { viewport: { width: 1280, height: 720 }, stream: true });
  await page.goto(`${base}/s/fs_task_live`);
  await page.waitForSelector('.task-row[data-task-key="task-live"]', { timeout: 5000 });
  checkEqual("打开时任务在跑", await page.locator('.task-row[data-task-key="task-live"]').getAttribute("data-state"), "running");
  checkEqual("打开时任务计数", await page.locator(".task-head .task-count").innerText(), "1");

  const before = state.taskRequests.filter((id) => id === "fs_task_live").length;
  await page.evaluate(() => { window.__stay = 1; });

  await page.waitForFunction(() => {
    const row = document.querySelector('.task-row[data-task-key="task-live"]');
    return Boolean(row) && row.getAttribute("data-state") === "done";
  }, null, { timeout: 5000 });
  checkEqual("流里结束的任务改成已完成",
    await page.locator('.task-row[data-task-key="task-live"] .task-row-state').innerText(), "已完成");
  check("流推送后任务列重新取过", state.taskRequests.filter((id) => id === "fs_task_live").length > before,
    state.taskRequests.join(" | "));
  check("任务列没有刷新页面", await page.evaluate(() => window.__stay === 1));
  check("无 console error", errors.length === 0, errors.join(" | "));
  await context.close();
});

await run("tasks: a task view follows the stream without a reload", async () => {
  // In a task view the transcript is the server's filtered projection. A new
  // instance of the task arriving on the stream has to re-read that
  // projection: the old gate only matched instances the record already named,
  // so the task's later work and its question card waited for a reload.
  const { context, page, state, errors } = await newPage(browser, { viewport: { width: 1280, height: 720 }, stream: true });
  await page.goto(`${base}/s/fs_task_focus?task=task-focus`);
  await page.waitForSelector('.task-row.active[data-task-key="task-focus"]', { timeout: 5000 });
  checkEqual("任务视图打开时只读一次记录", state.taskRecordReads, 1);
  checkEqual("打开时没有等待确认卡片", await page.locator(".ask-card").count(), 0);
  await page.evaluate(() => { window.__stay = 1; });

  await page.waitForFunction(() => {
    const chat = document.querySelector(".chat");
    return Boolean(chat) && chat.innerText.includes("第二轮结果已经回来了。");
  }, null, { timeout: 5000 });
  check("流推送后任务视图的会话流已更新",
    (await page.locator(".chat").innerText()).includes("第二轮结果已经回来了。"));
  check("任务视图重新读过记录", state.taskRecordReads > 1, String(state.taskRecordReads));
  await page.waitForSelector(".ask-card", { timeout: 5000 });
  check("等待确认卡片不刷新就出现",
    (await page.locator(".ask-card").innerText()).includes("继续下一步吗？"),
    await page.locator(".ask-card").innerText());
  check("任务视图没有刷新页面", await page.evaluate(() => window.__stay === 1));
  check("无 console error", errors.length === 0, errors.join(" | "));
  await context.close();
});

await run("tasks: the run board follows the stream without a reload", async () => {
  // The run tab is a status board drawn from the topology snapshot and the
  // live event fold. In a task view the stream used to move neither: the
  // board kept the snapshot's running Team until the page was reloaded.
  streamStartDelayMs = 900;
  const { context, page, state, errors } = await newPage(browser, { viewport: { width: 1280, height: 720 }, stream: true });
  try {
    await page.goto(`${base}/s/fs_task_run?task=task-run`);
    await page.waitForSelector('.task-row.active[data-task-key="task-run"]', { timeout: 5000 });
    await page.locator('.seg button[data-mode="run"]').click();
    await page.waitForSelector('.run-node[data-team="worker"].running', { timeout: 5000 });
    checkEqual("打开运行板时 team 在跑", await page.locator('.run-node[data-team="worker"].running').count(), 1);
    await page.evaluate(() => { window.__stay = 1; });

    await page.waitForFunction(() => {
      const node = document.querySelector('.run-node[data-team="worker"]');
      return Boolean(node) && !node.classList.contains("running");
    }, null, { timeout: 8000 });
    check("流里结束的 team 不再标运行中",
      await page.locator('.run-node[data-team="worker"].running').count() === 0);
    await page.waitForSelector('.run-node[data-team="checker"].running', { timeout: 5000 });
    check("任务新起的 team 出现在运行板并标运行中", true);
    await page.waitForTimeout(500);
    checkEqual("记录刷新后旧的运行状态没有回来",
      await page.locator('.run-node[data-team="worker"].running').count(), 0);
    check("运行板没有刷新页面", await page.evaluate(() => window.__stay === 1));
    check("无 console error", errors.length === 0, errors.join(" | "));
  } finally {
    streamStartDelayMs = 0;
    await context.close();
  }
});

if (listOnly) {
  server.close();
  process.exit(0);
}
if (onlyFilters.length > 0 && matchedCases === 0) {
  console.error(`没有匹配 --only ${onlyFilters.join(" / ")} 的用例（先用 node run.mjs --list 看用例名）`);
  await browser.close();
  server.close();
  process.exit(2);
}
await browser.close();
server.close();

/* ---------- report ---------- */
const failed = checks.filter((item) => !item.ok);
const report = {
  ran_at: new Date().toISOString(),
  total: checks.length,
  passed: checks.length - failed.length,
  failed: failed.length,
  checks,
};
await writeFile(path.join(resultsDir, "report.json"), JSON.stringify(report, null, 2));

for (const item of checks) {
  console.log(`  ${item.ok ? "PASS" : "FAIL"}  ${item.name}${item.ok ? "" : `  → ${item.detail}`}`);
}
console.log(`\n${report.passed}/${report.total} 通过，报告：${path.relative(process.cwd(), path.join(resultsDir, "report.json"))}`);
process.exit(failed.length === 0 ? 0 : 1);
