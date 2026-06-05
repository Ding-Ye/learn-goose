// Source: crates/goose/src/agents/tool_execution.rs
//         crates/goose/src/permission/permission_confirmation.rs
// Upstream: block/goose @ 6251e563479d525398dd59ce5b729d7f8e14c5c9
// License: Apache-2.0 (Copyright 2024 Block, Inc.). Excerpted and annotated for
//          teaching; comments prefixed with `// >>>` are ours, not upstream.
// Permalink:
//   https://github.com/block/goose/blob/6251e563479d525398dd59ce5b729d7f8e14c5c9/crates/goose/src/agents/tool_execution.rs#L63-L161
//   https://github.com/block/goose/blob/6251e563479d525398dd59ce5b729d7f8e14c5c9/crates/goose/src/permission/permission_confirmation.rs#L4-L24
//   https://github.com/block/goose/blob/6251e563479d525398dd59ce5b729d7f8e14c5c9/crates/goose/src/permission/permission_judge.rs#L122-L162
//
// This is goose's tool-approval gate: the code that sits between "the model asked
// to run a tool" and "the tool actually runs". Three ideas live here, and s07
// re-implements all three:
//   1. an async confirmation channel (register -> yield -> await) so the human
//      decision never blocks the agent loop;
//   2. a four-way Permission enum whose two "always" variants get persisted;
//   3. a DECLINED_RESPONSE that tells the model not to retry a refused tool.
// (Read-only auto-approval lives in permission_judge.rs, excerpted at the bottom.)

// ============================================================================
// permission_confirmation.rs L4-24 — the decision type.
// Our Go PermissionDecision is this enum, with the same snake_case wire values.
// ============================================================================

#[derive(Debug, Serialize, Deserialize, Clone, PartialEq, Eq, ToSchema)]
#[serde(rename_all = "snake_case")] // >>> "allow_once", "always_allow", ...
pub enum Permission {
    AlwaysAllow, // >>> approve + cache (persist for every future call)
    AllowOnce,   // >>> approve THIS call only; never cached
    Cancel,      // >>> abort the whole turn; we fold this into a one-off decline
    DenyOnce,    // >>> refuse THIS call only; never cached
    AlwaysDeny,  // >>> refuse + cache
}

#[derive(Debug, Serialize, Deserialize, Clone, PartialEq, Eq)]
pub struct PermissionConfirmation {
    pub principal_type: PrincipalType, // >>> Extension vs Tool — we don't model this
    pub permission: Permission,        // >>> the verdict the loop below switches on
}

// ============================================================================
// tool_execution.rs L63-65 — the declined message, ported verbatim into s07.
// ============================================================================

pub const DECLINED_RESPONSE: &str = "The user has declined to run this tool. \
    DO NOT attempt to call this tool again. \
    If there are no alternative methods to proceed, clearly explain the situation and STOP.";

// ============================================================================
// tool_execution.rs L77-161 — handle_approval_tool_requests (trimmed).
// This is the async approval loop. Our ApprovalGate.approveAndDispatch is the
// per-request core of it; our ConfirmationRouter is `self.tool_confirmation_router`.
// ============================================================================

impl Agent {
    pub(crate) fn handle_approval_tool_requests<'a>(
        &'a self,
        tool_requests: &'a [ToolRequest],
        tool_futures: &'a mut Vec<(String, ToolStream)>,
        request_to_response_map: &'a mut HashMap<String, Message>, // >>> id -> reply being built
        cancellation_token: Option<CancellationToken>,
        session: &'a Session,
        inspection_results: &'a [InspectionResult],               // >>> security findings; s07 skips
    ) -> BoxStream<'a, anyhow::Result<Message>> {
        try_stream! {                                              // >>> a stream of messages to emit
        for request in tool_requests.iter() {
            if let Ok(tool_call) = request.tool_call.clone() {
                // >>> (security_message lookup omitted — s07 has no inspector)

                // >>> THE ASYNC SEAM. register() returns a oneshot receiver keyed by
                // >>> the request id. == our ConfirmationRouter.Register(req.ID).
                let confirmation_rx =
                    self.tool_confirmation_router.register(request.id.clone()).await;

                // >>> Emit an "action required" message for the UI; .user_only() means
                // >>> the agent itself won't see it. We model this implicitly: the demo
                // >>> prints "(asked)" and a host would surface the prompt here.
                let action_required_msg = Message::assistant()
                    .with_action_required(
                        request.id.clone(),
                        tool_call.name.to_string().clone(),
                        tool_call.arguments.clone().unwrap_or_default(),
                        security_message,
                    )
                    .user_only();
                yield action_required_msg;

                // >>> AWAIT the human WITHOUT blocking the runtime — it's one awaited
                // >>> future, not a thread parked. A closed channel => aborted request.
                // >>> == our ConfirmationRouter.Await(ctx, id), which maps ctx-cancel
                // >>> to Permission::Cancel + error.
                let confirmation = confirmation_rx.await
                    .map_err(|_| anyhow::anyhow!(
                        "Confirmation channel closed for request {}", request.id))?;

                // >>> (prompt-injection telemetry omitted)

                // >>> APPROVE branch: allow_once OR always_allow both run the tool.
                if confirmation.permission == Permission::AllowOnce
                    || confirmation.permission == Permission::AlwaysAllow
                {
                    // >>> dispatch_tool_call is s06's mechanism — unchanged here.
                    let (req_id, tool_result) = self
                        .dispatch_tool_call(tool_call.clone(), request.id.clone(),
                                             cancellation_token.clone(), session)
                        .await;
                    tool_futures.push((req_id, /* result -> ToolStream, elided */ ));

                    // >>> CACHE only on always_allow. == PermissionStore.Remember,
                    // >>> which no-ops unless the verdict is an "always".
                    if confirmation.permission == Permission::AlwaysAllow {
                        self.tool_inspection_manager
                            .update_permission_manager(&tool_call.name,
                                                       PermissionLevel::AlwaysAllow)
                            .await;
                    }
                } else {
                    // >>> DECLINE branch: write DECLINED_RESPONSE as an ERROR tool
                    // >>> response into the in-progress reply, correlated by id. ==
                    // >>> our declinedResult(req.ID) with IsError=true.
                    if let Some(response) = request_to_response_map.get_mut(&request.id) {
                        response.add_tool_response_with_metadata(
                            request.id.clone(),
                            Ok(CallToolResult::error(vec![Content::text(DECLINED_RESPONSE)])),
                            request.metadata.as_ref(),
                        );
                    }
                    // >>> CACHE only on always_deny.
                    if confirmation.permission == Permission::AlwaysDeny {
                        self.tool_inspection_manager
                            .update_permission_manager(&tool_call.name,
                                                       PermissionLevel::NeverAllow)
                            .await;
                    }
                }
            }
        }
    }.boxed()
    }
}

// ============================================================================
// permission_judge.rs L122-162 — read-only detection (heavily trimmed).
// goose decides "is this read-only?" by asking the LLM. s07 replaces this whole
// function with isReadOnly(): a static name allow-list. Same role, no API call.
// ============================================================================

pub async fn detect_read_only_tools(
    provider: Arc<dyn Provider>,
    session_id: &str,
    tool_requests: Vec<&ToolRequest>,
) -> Vec<String> {
    if tool_requests.is_empty() {
        return vec![];
    }
    // >>> Build a one-tool "classifier" call: a tool whose only job is to return
    // >>> the names that are read-only, plus a system prompt that defines what
    // >>> read-only means (SELECT vs INSERT, read file vs write file, ...).
    let tool = create_read_only_tool();              // L19-65: the classifier tool
    let check_messages = create_check_messages(tool_requests); // L68-94
    let system_prompt = render_template("permission_judge.md", &PermissionJudgeContext {})
        .unwrap_or_else(|_| "You are a good analyst ...".to_string());

    // >>> A WHOLE extra LLM round-trip just to categorize the requests. Accurate
    // >>> (it reads arguments, not just names) but slow + costs tokens. s07's
    // >>> isReadOnly() is the deliberate "correct but imperfect" simplification.
    let res = provider
        .complete(&provider.get_model_config(), session_id, &system_prompt,
                  check_messages.messages(), std::slice::from_ref(&tool))
        .await;

    if let Ok((message, _usage)) = res {
        extract_read_only_tools(&message).unwrap_or_default() // L97-119: parse the names back
    } else {
        vec![] // >>> on failure, treat nothing as read-only (fail safe -> ask)
    }
}

// ============================================================================
// Reading map — follow these to see the rest of the permission system:
//
//   crates/goose/src/permission/permission_confirmation.rs
//     L4-12    enum Permission                 -> s07 PermissionDecision
//     L20-24   PermissionConfirmation          -> s07 (verdict only; we drop principal_type)
//
//   crates/goose/src/agents/tool_execution.rs
//     L63-65   DECLINED_RESPONSE               -> s07 DeclinedResponse (verbatim)
//     L99      tool_confirmation_router.register-> s07 ConfirmationRouter.Register
//     L111-112 confirmation_rx.await           -> s07 ConfirmationRouter.Await
//     L124-142 approve branch (+ always cache) -> s07 approveAndDispatch + Store.Remember
//     L143-157 decline branch (+ always cache) -> s07 declinedResult + Store.Remember
//
//   crates/goose/src/permission/permission_judge.rs
//     L122-154 detect_read_only_tools          -> s07 isReadOnly (LLM judge -> name list)
//
//   crates/goose/src/permission/permission_judge.rs (also)
//     L156-162 PermissionCheckResult           -> the approved/needs_approval/denied split
//                                                 the agent computes BEFORE this loop runs
//
// Start at the Permission enum (permission_confirmation.rs L4), then read the
// approval loop (tool_execution.rs L77) top-to-bottom — register, yield, await,
// branch — and finally detect_read_only_tools (permission_judge.rs L122) to see
// the LLM-judge fast path we collapsed into a static list. That trace is the
// real-source map for s06 (dispatch) -> s07 (approval) -> s08 (persistence).
// ============================================================================
