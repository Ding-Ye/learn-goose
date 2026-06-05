// Source: crates/goose/src/agents/agent.rs
// Upstream: block/goose @ 6251e563479d525398dd59ce5b729d7f8e14c5c9
// License: Apache-2.0 (Copyright 2024 Block, Inc.). Excerpted and annotated for
//          teaching; comments prefixed with `// >>>` are ours, not upstream.
// Permalink:
//   https://github.com/block/goose/blob/6251e563479d525398dd59ce5b729d7f8e14c5c9/crates/goose/src/agents/agent.rs#L80-L88
//   https://github.com/block/goose/blob/6251e563479d525398dd59ce5b729d7f8e14c5c9/crates/goose/src/agents/agent.rs#L711-L758
//   https://github.com/block/goose/blob/6251e563479d525398dd59ce5b729d7f8e14c5c9/crates/goose/src/agents/agent.rs#L916-L1058
//
// This is goose's tool-dispatch path: the model emits tool requests, goose
// CATEGORIZES each one (so the permission layer in s07 can tell reads from
// writes), DISPATCHES it to the right backend (frontend tool / MCP extension),
// and CORRELATES every result back to its request by id. Our Go Router
// (agents/s06-tool-dispatch-router/router.go) is the same three moves with the
// tokio/rmcp/async machinery replaced by a synchronous handler table.
//
// ============================================================================
// agent.rs L80-88 — categorize_tool. Ported verbatim into Go's categorizeTool.
// The category depends only on the LOCAL name after the final "__"; the model
// sees "developer__shell" but the policy only cares about "shell".
// ============================================================================

fn categorize_tool(tool_name: &str) -> ToolCategory {
    // >>> rsplit("__").next() == "the part after the last __". Go has no rsplit,
    // >>> so we use strings.LastIndex("__") and slice past it (same result).
    let local = tool_name.rsplit("__").next().unwrap_or(tool_name);
    match local {
        "shell" | "bash" | "exec" | "run" => ToolCategory::Shell,
        "read" | "view" | "cat" | "read_file" => ToolCategory::Read,
        "write" | "edit" | "patch" | "write_file" | "edit_file" => ToolCategory::Write,
        _ => ToolCategory::Other, // >>> the default for every MCP-provided tool
    }
}

// ============================================================================
// agent.rs L711-758 — the request->response correlation seam.
// Approved tools get dispatched and their futures keyed by request id; DENIED
// tools get a canned DECLINED_RESPONSE written into a per-id response map. The
// invariant we copy: EVERY request id ends up with exactly one response.
// ============================================================================

// >>> approved branch (L711-738): run the tool, push (req_id, result-stream).
for request in &permission_check_result.approved {
    if let Ok(tool_call) = request.tool_call.clone() {
        let (req_id, tool_result) = self
            .dispatch_tool_call(tool_call, request.id.clone(), cancel_token.clone(), session)
            .await;
        tool_futures.push((req_id, /* >>> success or Err both become a stream */ ..));
    }
}

// >>> denied branch (L744-758): no dispatch — just write an error result keyed
// >>> by id. Our errorResult() plays the same role for unknown tools.
fn handle_denied_tools(result: &PermissionCheckResult, map: &mut HashMap<String, Message>) {
    for request in &result.denied {
        if let Some(response) = map.get_mut(&request.id) {
            response.add_tool_response_with_metadata(
                request.id.clone(),
                Ok(CallToolResult::error(vec![Content::text(DECLINED_RESPONSE)])),
                request.metadata.as_ref(),
            );
        }
    }
}

// ============================================================================
// agent.rs L916-1058 — dispatch_tool_call (trimmed to the routing core).
// Returns (request_id, result) so the caller can correlate. The real function
// also fires hooks and special-cases the schedule/final_output platform tools;
// we strip those and keep the load-bearing branch: frontend vs. extension.
// ============================================================================

pub async fn dispatch_tool_call(
    &self,
    tool_call: CallToolRequestParams,
    request_id: String, // >>> threaded through so the result carries its id
    cancellation_token: Option<CancellationToken>,
    session: &Session,
) -> (String, Result<ToolCallResult, ErrorData>) {
    // ... hooks + schedule/final_output special cases elided ...

    let result: ToolCallResult = if self.is_frontend_tool(&tool_call.name).await {
        // >>> a tool the UI runs; the backend just signals "you do it".
        ToolCallResult::from(Err(ErrorData::new(
            ErrorCode::INTERNAL_ERROR,
            "Frontend tool execution required".to_string(),
            None,
        )))
    } else {
        // >>> the common path: hand the call to the MCP extension manager. Any
        // >>> error is converted into an error RESULT (not propagated), so the
        // >>> turn always has something to send back — exactly our dispatchOne.
        self.extension_manager
            .dispatch_tool_call(&ctx, tool_call.clone(), cancellation_token.unwrap_or_default())
            .await
            .unwrap_or_else(|e| ToolCallResult::from(Err(error_data_from(e))))
    };

    (request_id, Ok(self.with_post_tool_hook(result, &tool_call, session)))
}

// ----------------------------------------------------------------------------
// Reading map
// ----------------------------------------------------------------------------
// 1. Start at categorize_tool (L80) — the "what kind of tool is this" question.
// 2. Follow into categorize_tools (L684) -> categorize_tool_requests, which
//    splits frontend requests from the rest before dispatch.
// 3. dispatch_tool_call (L916) is the per-call engine; trace its
//    `extension_manager.dispatch_tool_call` into extension_manager.rs to see
//    the call cross into the MCP client (the s05 boundary).
// 4. handle_denied_tools (L744) shows the response-map invariant that s07's
//    permission layer builds on: deny == an error result, never a dropped id.
