# 语音接口

OpenAI 兼容的语音合成与语音转文字接口，使用与其他 `/v1` 路由相同的 API Key、模型授权、并发与计费规则。

模型需在后台标记对应能力：语音合成使用 `supports_tts`，语音转文字使用 `supports_asr`。标记为音频能力的模型不会出现在聊天的模型选择中，但仍会出现在 `/v1/models` 与钥匙的模型限制列表里。

## 语音合成

`POST /v1/audio/speech` 接受 OpenAI TTS 格式的 JSON，返回上游的原始音频字节（不包装成 Base64 或 JSON）。

```bash
curl https://ai.example.com/v1/audio/speech \
  -H "Authorization: Bearer $OBSIDIAN_API_KEY" \
  -H "Content-Type: application/json" \
  -d '{
    "model": "your-tts-model",
    "input": "你好，这是一段测试语音。",
    "voice": "alloy",
    "response_format": "mp3"
  }' --output speech.mp3
```

除 `model` 外，请求中的字段原样转发给上游；`model` 始终替换为该模型的上游模型 ID。模型配置里的 `request_override` 会覆盖同名请求字段（设为 `null` 可删除字段），但不能覆盖 `model`。

上游必须以 HTTP 200、`Content-Type` 为 `audio/*`（或 `application/octet-stream`），且响应体至少包含 1 个字节作答；符合时响应的 `Content-Type` 与上游一致（如 `audio/mpeg`、`audio/wav`），音频字节（包括首个字节）原样流式转发。其他 2xx 状态（如 204/206）、文本、HTML、JSON 等非音频内容、空响应体（包括 `Content-Length: 0` 与分块响应在首字节前立即结束）、首字节读取失败，以及非 `identity` 的 `Content-Encoding`（如 `gzip`/`deflate`/`br`）都会被拒绝并返回 502，不转发给调用方也不计费。

## 语音转文字

`POST /v1/audio/transcriptions` 接受 OpenAI Whisper 格式的 `multipart/form-data`，其中 `file` 为必填音频文件，`model` 为必填模型名。其余表单字段（如 `language`、`response_format`、`prompt` 及扩展字段）原样转发；文件的字节、文件名与 `Content-Type` 保持不变，`model` 替换为该模型的上游模型 ID。

```bash
curl https://ai.example.com/v1/audio/transcriptions \
  -H "Authorization: Bearer $OBSIDIAN_API_KEY" \
  -F model=your-asr-model \
  -F language=zh \
  -F response_format=json \
  -F file=@meeting.wav
```

请求体上限为 25 MiB，超出返回 413。只转发第一个 `file` 文件部分，多余的文件部分会被丢弃。解析后的上传文件与重建后的外发 multipart 各占一份内存，单请求持有量约为 2 × 25 MiB 上限；超过 1 MiB 的解析文件会先落临时文件，请求结束时清理。

上游必须以 HTTP 200 且 `Content-Type` 为 `application/json`、`text/*`（`text/html` 除外，含 `text/plain`、`text/vtt`、`text/srt`）、`application/x-subrip` 或 `application/srt` 作答，响应体与 `Content-Type` 原样透传；其他 2xx 状态或 `text/html` 等内容返回 502。若 `application/json` 响应是非法 JSON，或是在 HTTP 200 下带有非空顶层 `error` 字段的错误包络，同样视为上游失败（返回 502 中性错误，不扣费、不泄露上游内容）。与语音合成不同，转写不要求响应体非空：静音音频可以合法返回空的 `text/plain` 文本，原样透传并计费；空的 `application/json` 仍按非法 JSON 拒绝。

## 用量与限制

两个端点按**每次请求**计费：使用模型配置的每次请求价格（兼容权重模式为 `request_weight`，按百万 Token 模式为 `request_price`），再乘以模型倍率与用户组倍率。当前版本仅支持按次计费，按字符数或音频时长计费尚未实现。

注意：按次价格默认是 0，管理员需要为音频模型设置价格，否则调用免费。在按百万 Token 模式下，`price_multiplier` 为 0 会让请求费用同为 0（全局既有语义，管理后台切换音频能力时会为缺省价格填入非零种子值，但不会强制）。

上游非 2xx 响应以及不符合预期类型的 2xx 响应会返回统一的 OpenAI 错误格式（502 等，不包含上游地址或错误原文），不扣费且释放预占额度。语音合成会在提交 200 前先确认首字节可读，空响应或首字节读取失败因此同样返回 502、不扣费并释放预占额度。上游已经返回 200 后，如果客户端中途断开或上游音频流读取失败，也不会扣费并释放预占额度（流复制失败会记录服务端错误日志）。响应体上限沿用适配器的 64 MiB `responseLimit`；上游返回响应头后不再有单独的流空闲超时，连接由客户端断开或全局上游超时约束。
