// Source: crates/goose/src/providers/base.rs  +  crates/goose/src/providers/anthropic.rs
// Upstream: block/goose @ 6251e563479d525398dd59ce5b729d7f8e14c5c9
// License: Apache-2.0 (Copyright 2024 Block, Inc.). Excerpted and annotated for
//          teaching; comments prefixed with `// >>>` are ours, not upstream.
// Permalinks:
//   https://github.com/block/goose/blob/6251e563479d525398dd59ce5b729d7f8e14c5c9/crates/goose/src/providers/base.rs#L864-L901
//   https://github.com/block/goose/blob/6251e563479d525398dd59ce5b729d7f8e14c5c9/crates/goose/src/providers/base.rs#L1210-L1272
//   https://github.com/block/goose/blob/6251e563479d525398dd59ce5b729d7f8e14c5c9/crates/goose/src/providers/anthropic.rs#L336-L387
//
// This is the spine of s03: the Provider trait (one required streaming method +
// a defaulted `complete`), the MessageStream type with its text/tool asymmetry,
// the `collect_stream` reducer, and the Anthropic SSE `stream` impl. Our Go
// Provider interface + collectStream + AnthropicProvider.parseSSE are the same
// shape with the production concerns (retry, telemetry spans, think-tag
// filtering, model-config plumbing) stripped away.

// ============================================================================
// base.rs L864-901 — the trait. Note `stream` is the ONLY required method.
// ============================================================================

/// Base trait for AI providers (OpenAI, Anthropic, etc)
#[async_trait]
pub trait Provider: Send + Sync {
    /// Get the name of this provider instance
    fn get_name(&self) -> &str;                       // >>> our Provider.Name()

    /// Primary streaming method that all providers must implement.
    // >>> The whole abstraction hinges on this: every backend implements `stream`
    // >>> and nothing else is mandatory. ModelConfig (temperature, model id, fast
    // >>> model) is a param here; we bake it into the provider struct instead.
    async fn stream(
        &self,
        model_config: &ModelConfig,
        session_id: &str,
        system: &str,
        messages: &[Message],
        tools: &[Tool],
    ) -> Result<MessageStream, ProviderError>;        // >>> our StreamChat -> <-chan StreamChunk

    /// Complete with a specific model config.
    // >>> A DEFAULT trait method: providers inherit it for free. Its entire body
    // >>> is "stream, then collect". Go interfaces can't carry a body, so each of
    // >>> our providers writes a one-line Complete that calls collectStream(ch).
    async fn complete(
        &self,
        model_config: &ModelConfig,
        session_id: &str,
        system: &str,
        messages: &[Message],
        tools: &[Tool],
    ) -> Result<(Message, ProviderUsage), ProviderError> {
        let stream = self
            .stream(model_config, session_id, system, messages, tools)
            .await?;
        collect_stream(stream).await                  // >>> our collectStream(ch)
    }
    // (complete_fast at L904, get_model_config at L938, fetch_supported_models,
    //  retry_config, canonical-model filtering ... all elided — none are required
    //  to make a backend work, which is the point.)
}

// ============================================================================
// base.rs L1210-1272 — the stream item type + the reducer.
// ============================================================================

/// A message stream yields partial text content but complete tool calls, all
/// within the Message object. So a message with text will contain potentially
/// just a word of a longer response, but tool calls messages will only be
/// yielded once concatenated.
// >>> THIS comment is the load-bearing insight of the chapter. Text streams in
// >>> deltas; tool_use is held back until whole. Our StreamChunk encodes the same
// >>> rule: "text" chunks are fragments, a "tool_use" chunk carries a finished
// >>> Content. Anthropic's wire even streams tool args as `input_json_delta`
// >>> fragments — our parseSSE accumulates them and emits one tool_use at STOP.
pub type MessageStream = Pin<
    Box<dyn Stream<Item = Result<(Option<Message>, Option<ProviderUsage>), ProviderError>> + Send>,
>;

/// Collect all chunks from a MessageStream into a single Message and ProviderUsage
pub async fn collect_stream(
    mut stream: MessageStream,
) -> Result<(Message, ProviderUsage), ProviderError> {
    let mut final_message: Option<Message> = None;
    let mut final_usage: Option<ProviderUsage> = None;

    while let Some(result) = stream.next().await {
        let (msg_opt, usage_opt) = result?;          // >>> our "error" chunk -> early return
        if let Some(msg) = msg_opt {
            final_message = Some(match final_message {
                Some(mut prev) => {
                    for new_content in msg.content {
                        match (&mut prev.content.last_mut(), &new_content) {
                            // >>> Coalesce consecutive text blocks — exactly our
                            // >>> appendText(): if the last block is text, append;
                            // >>> otherwise push a new block. Keeps a 200-token
                            // >>> reply as ONE text block, not 200.
                            (Some(MessageContent::Text(last)), MessageContent::Text(new)) => {
                                last.text.push_str(&new.text);
                            }
                            _ => prev.content.push(new_content),
                        }
                    }
                    prev
                }
                None => msg,
            });
        }
        if let Some(usage) = usage_opt {
            final_usage = Some(usage);               // >>> our "done" chunk's Usage
        }
    }
    // >>> No message at all is an error, not an empty success — our collectStream
    // >>> returns "stream yielded no content" for the same reason.
    match final_message {
        Some(msg) => Ok((msg, final_usage.unwrap_or_else(|| ProviderUsage::new("unknown".into(), Usage::default())))),
        None => Err(ProviderError::ExecutionError("Stream yielded no message".to_string())),
    }
}

// ============================================================================
// anthropic.rs L336-387 — the concrete SSE implementation of `stream`.
// ============================================================================

async fn stream(
    &self,
    model_config: &ModelConfig,
    session_id: &str,
    system: &str,
    messages: &[Message],
    tools: &[Tool],
) -> Result<MessageStream, ProviderError> {
    let mut payload =
        create_request_with_options(model_config, system, messages, tools, self.format_options)?;
    // >>> The one line that turns the response into SSE. Our anthropicRequest has
    // >>> a `Stream bool` field we always set true.
    payload.as_object_mut().unwrap().insert("stream".to_string(), Value::Bool(true));

    let conditional_headers = self.get_conditional_headers();
    let mut log = RequestLog::start(model_config, &payload)?;

    // >>> with_retry wraps the POST in goose's RetryConfig (exponential backoff on
    // >>> 429/5xx). We DON'T retry — a teaching simplification. handle_status maps
    // >>> non-2xx into a ProviderError; our StreamChat instead emits a single
    // >>> "error" chunk so callers handle every failure through the stream.
    let response = self
        .with_retry(|| async {
            let mut request = self.api_client.request(Some(session_id), "v1/messages");
            for (key, value) in &conditional_headers {
                request = request.header(key, value)?;
            }
            let resp = request.response_post(&payload).await?;
            handle_status(resp).await
        })
        .await
        .inspect_err(|e| { let _ = log.error(e); })?;

    // >>> Bytes -> lines -> decoded messages. This is precisely our parseSSE:
    // >>>   bytes_stream()                  ~ resp.Body (io.Reader)
    // >>>   FramedRead(LinesCodec)          ~ bufio.Scanner splitting on \n
    // >>>   response_to_streaming_message   ~ our switch on event.Type, which turns
    // >>>                                      content_block_delta/stop/message_*
    // >>>                                      into StreamChunks.
    let stream = response.bytes_stream().map_err(io::Error::other);
    Ok(Box::pin(try_stream! {
        let stream_reader = StreamReader::new(stream);
        let framed = tokio_util::codec::FramedRead::new(
            stream_reader, tokio_util::codec::LinesCodec::new(),
        ).map_err(anyhow::Error::from);

        let message_stream = response_to_streaming_message(framed);
        pin!(message_stream);
        while let Some(message) = futures::StreamExt::next(&mut message_stream).await {
            let (message, usage) = message
                .map_err(|e| ProviderError::RequestFailed(format!("Stream decode error: {}", e)))?;
            log.write(&message, usage.as_ref().map(|f| f.usage).as_ref())?;
            yield (message, usage);                  // >>> our `ch <- StreamChunk{...}`
        }
    }))
}

// ============================================================================
// Reading map — follow these to see where the chapter (and its neighbors) live:
//
//   crates/goose/src/providers/base.rs
//     L864   trait Provider                          -> s03 Provider interface
//     L875   async fn stream (required)              -> s03 StreamChat
//     L889   async fn complete (DEFAULT body)        -> s03 Complete (delegates)
//     L1213  pub type MessageStream                  -> s03 StreamChunk (the asymmetry)
//     L1222  pub async fn collect_stream             -> s03 collectStream
//
//   crates/goose/src/providers/anthropic.rs
//     L302   fn get_name                             -> s03 AnthropicProvider.Name()
//     L336   async fn stream (SSE)                   -> s03 AnthropicProvider.StreamChat / parseSSE
//     L344   create_request_with_options             -> s03 anthropicRequest marshal
//     L375   try_stream! { ... FramedRead ... }      -> s03 bufio.Scanner SSE loop
//
//   crates/goose/src/providers/catalog.rs (~44KB)    -> s03 ProviderRegistry (name -> ctor)
//
// Start at the trait (base.rs L864), see that `complete` is free once `stream`
// exists, then read anthropic.rs L336 to watch one backend satisfy it. The line
// from there to s05 (tools) and s09 (compaction reuses `complete`) is short:
// everything downstream calls the loop, the loop calls a Provider, and a Provider
// is just "give me a stream of chunks".
// ============================================================================
