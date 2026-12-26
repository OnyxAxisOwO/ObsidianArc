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

响应的 `Content-Type` 与上游一致（如 `audio/mpeg`、`audio/wav`）。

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

请求体上限为 25 MiB，超出返回 413。响应体与 `Content-Type` 原样透传（通常是 `application/json` 或 `text/plain`）。

## 用量与限制

两个端点按**每次请求**计费：使用模型配置的每次请求价格（传统模式为 `request_weight`，按百万 Token 模式为 `request_price`），再乘以模型倍率与用户组倍率。上游失败或请求被取消时不扣费，预占额度会释放。上游非 2xx 响应会按统一的 OpenAI 错误格式返回，不包含上游地址或错误原文。

注意：`request_weight` 默认是 0，管理员需要为音频模型设置价格，否则调用免费。
