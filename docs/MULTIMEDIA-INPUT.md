# Multimedia Input

Heron accepts structured multimedia content while keeping the execution
architecture unchanged:

```text
Flow → Team → Agent
```

Multimedia is a property of an Agent input message, not a new orchestration
layer.

## Supported transports

### HTTP

`POST /api/sessions`, `POST /api/sessions/{id}/turns`, and `POST /api/sessions/{id}/resume` accept either
provider-neutral content blocks:

（读回附件用 `GET /api/media?path=...`：Web UI 靠它把消息里的图片渲染出来。）

```json
{
  "input": "请分析图片",
  "content": [
    {
      "type": "image",
      "source": {
        "type": "base64",
        "media_type": "image/png",
        "data": "..."
      }
    }
  ]
}
```

or a separate attachment list:

```json
{
  "input": "请分析附件",
  "attachments": [
    {
      "name": "diagram.png",
      "kind": "image",
      "mime_type": "image/png",
      "source_type": "base64",
      "data_base64": "..."
    }
  ]
}
```

### `stream-json`

The CLI accepts the common user message shape:

```json
{
  "type": "user",
  "message": {
    "role": "user",
    "content": [
      {"type": "text", "text": "请分析图片"},
      {
        "type": "image",
        "source": {
          "type": "base64",
          "media_type": "image/png",
          "data": "..."
        }
      }
    ]
  }
}
```

The parser also accepts OpenAI-style `image_url` blocks and file/path blocks.
The CLI keeps the existing `stream-json` result envelope.

## Durable storage and safety

Incoming base64 data is validated and stored below:

```text
.agents/data/uploads/<sha256>
```

Session events, Flow turns, and Agent checkpoints retain only media metadata
and `storage_ref`; they do not retain the large base64 body.

The default store:

- limits an attachment to 32 MiB;
- validates the MIME allowlist;
- calculates SHA-256 for deduplication and audit;
- rejects unsafe relative paths and absolute paths;
- disables remote URL downloads by default;
- resolves bytes only immediately before a Provider request.

The workspace-relative `path` source is allowed only inside the configured
workspace. Remote URLs are parsed for compatibility but require an explicitly
configured URL-enabled MediaStore.

## Provider mapping

The core uses `types.ContentPart` and `types.MediaAttachment`, so provider
wire formats do not leak into Flow/Team/Agent:

- OpenAI-compatible Chat Completions: text plus `image_url`; document/file
  parts use an inline file data URL when the model profile advertises
  document support.
- Anthropic Messages: text plus native `image` blocks; PDF documents use
  native `document` blocks.

Unsupported media is returned as an explicit error. It is never silently
dropped.

Model profiles can advertise:

```json
{
  "supportsImages": true,
  "supportsAudio": false,
  "supportsVideo": false,
  "supportsDocuments": true
}
```

## Context and compaction

Media is not inserted into ordinary prompt text and base64 bytes are not
counted as normal context characters. Context compaction preserves the
structured media reference. The Provider resolves the stored bytes only at
request construction time.

`ModelRequestStats.media_part_count` records whether a request contained
structured media parts without persisting the media body.

## Tool results with media

MCP tools may return image content blocks alongside their text (for example a
screenshot). Those blocks are stored in the media store as references
(`ToolResult.Media`); the base64 body never enters a tool message, a task
record, a checkpoint or a session event. One result keeps at most
`MaxToolImagesPerResult` images of at most `MaxToolImageBytes` each; anything
dropped is noted in the result text.

When a result carries images and the selected model accepts image input
(`supportsImages`, default true), the loop appends a user message holding the
images after the tool results of that round. The images travel as the next user
message rather than inside the tool message: OpenAI-compatible Chat Completions
accept only text on a tool message, and strict providers reject another role
between an assistant `tool_calls` message and its tool results.

When the model does not accept images, the images are omitted and the tool
result text says so. The active context keeps at most `DefaultMaxContextImages`
image messages; older images become a text note. Image parts are charged a fixed
token budget by the context estimator, so screenshots are not treated as free
while the provider charges for them.

Audio and video tool results are not attached to the model context: a tool that
produces them returns a file path or a transcript instead.

## Tests

From `heron-ai`:

```bash
GOCACHE=/tmp/heron-ai-go-cache go test ./...
```

Covered cases include:

- stream-json content block parsing;
- HTTP content block propagation;
- base64 persistence and SHA-256 references;
- MIME, size, and path safety checks;
- OpenAI-compatible image wire JSON;
- Anthropic image wire JSON;
- checkpoint/session-safe media metadata.
