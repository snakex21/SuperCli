package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
)

func (p *CodexProvider) Complete(ctx context.Context, msgs []Message, tools []ToolDef) (<-chan Delta, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(msgs) == 0 {
		return nil, fmt.Errorf("Complete: no messages")
	}
	for i, m := range msgs {
		if err := m.Validate(); err != nil {
			return nil, fmt.Errorf("Complete: message %d: %w", i, err)
		}
	}
	// Known text-only metadata blocks image input before the request is sent;
	// unknown capability metadata remains optimistic.
	visionAttempt := p.caps.AllowsVisionAttempt(p.cfg.Model) && !p.imageRejected.Load()
	msgs = filterNativeReasoning(msgs, ReasoningResponses, p.cfg.Model, p.cfg.BackendURL)
	effort := p.reasoningEffort(ctx)
	// OpenCode Zen retires models in place (410 ModelDeprecated); a successor
	// learned earlier goes straight onto the wire (see doWithAuth).
	reqModel := zenEffectiveModel(p.cfg.BackendURL, p.cfg.Model)
	standardResponses := p.cfg.StandardResponsesAPI && !isOpenCodeZenBaseURL(p.cfg.BackendURL)
	var reqBody, imageFallback []byte
	outputCap, defaultCap := 0, false
	var standardPrimary, standardFallback codexRequest
	var err error
	hasImageFallback := false
	fastNote := "" // fast mode on, but the catalog no longer lists the tier
	if standardResponses {
		standardPrimary, err = assembleCodexRequestWithEffort(reqModel, msgs, tools, visionAttempt, effort)
		if err != nil {
			return nil, fmt.Errorf("build request: %w", err)
		}
		hasImageFallback = visionAttempt && messagesContainImage(msgs)
		if hasImageFallback {
			standardFallback, err = assembleCodexRequestWithEffort(reqModel, msgs, tools, false, effort)
			if err != nil {
				return nil, fmt.Errorf("build image fallback request: %w", err)
			}
		}
	} else {
		reqBody, err = buildCodexRequestWithEffort(reqModel, msgs, tools, visionAttempt, effort)
		if err != nil {
			return nil, fmt.Errorf("build request: %w", err)
		}
		if visionAttempt && messagesContainImage(msgs) {
			imageFallback, err = buildCodexRequestWithEffort(reqModel, msgs, tools, false, effort)
			if err != nil {
				return nil, fmt.Errorf("build image fallback request: %w", err)
			}
		}
		if !p.cfg.StandardResponsesAPI {
			// The ChatGPT backend only reuses a cached prefix when calls
			// carry the same prompt_cache_key (codex-rs sends the
			// conversation id). Without it every step re-prefilled the
			// whole prompt: measured cached=0 on gpt-6.1-sol.
			key := codexPromptCacheKey(ctx)
			reqBody = withCodexPromptCacheKey(reqBody, key)
			if len(imageFallback) > 0 {
				imageFallback = withCodexPromptCacheKey(imageFallback, key)
			}
			// Fast mode (codex_fast.go): the priority tier, only for a
			// model whose catalog advertises it; omitted when off.
			if CodexFastActiveContext(ctx, reqModel) {
				reqBody = withCodexServiceTier(reqBody, CodexFastServiceTier)
				if len(imageFallback) > 0 {
					imageFallback = withCodexServiceTier(imageFallback, CodexFastServiceTier)
				}
			}
			fastNote = codexFastUnavailableNote(ctx, reqModel)
		}
	}
	if p.cfg.StandardResponsesAPI {
		if isOpenCodeZenBaseURL(p.cfg.BackendURL) {
			// Zen free-tier dialect: byte-shape the body the way the real
			// CLI does (no instructions/parallel/reasoning, session-scoped
			// prompt_cache_key, max_output_tokens=32000).
			zenSession := promptCacheSessionID(ctx, openCodeProcessSessionID)
			// Zen free-tier edge accepts only ses_+26 wire IDs (12 hex +
			// 14 base62, counter ≤ 63); normalizeZenSessionID
			// inside prepare keeps header (ApplyOpenCodeZenHeaders) and body
			// prompt_cache_key identical.
			reqBody, err = prepareOpenCodeZenResponsesRequest(reqBody, zenSession, ctx)
			if err != nil {
				return nil, fmt.Errorf("build zen responses request: %w", err)
			}
			if len(imageFallback) > 0 {
				imageFallback, err = prepareOpenCodeZenResponsesRequest(imageFallback, zenSession, ctx)
				if err != nil {
					return nil, fmt.Errorf("build zen image fallback request: %w", err)
				}
			}
		} else {
			reasoningModel := p.supportsReasoningControl()
			// Standard Responses keys follow the shared prompt prefix, not the
			// conversation (see responsesPromptCacheKey); worker scopes and
			// helper purposes still get their own keys.
			cacheKey := standardResponsesCacheKey(ctx, p.cfg.PromptCacheKey)
			reqBody, err = prepareAssembledStandardResponsesRequest(standardPrimary, cacheKey, reasoningModel, p.sampling)
			if err != nil {
				return nil, fmt.Errorf("build standard responses request: %w", err)
			}
			if hasImageFallback {
				imageFallback, err = prepareAssembledStandardResponsesRequest(standardFallback, cacheKey, reasoningModel, p.sampling)
				if err != nil {
					return nil, fmt.Errorf("build standard image fallback request: %w", err)
				}
			}
			// Output cap: configured MaxOutputTokens, else the default for
			// cloud endpoints (output_cap.go); a rejected default is learned
			// in doWithAuth.
			outputCap = p.cfg.MaxOutputTokens
			if outputCap == 0 && defaultOutputCapApplies(p.cfg.BackendURL, "") {
				outputCap = defaultOutputCap(p.cfg.BackendURL, reqModel, reasoningModel)
				defaultCap = outputCap > 0
			}
			if outputCap > 0 {
				reqBody, _ = withMaxOutputTokens(reqBody, outputCap)
				if len(imageFallback) > 0 {
					imageFallback, _ = withMaxOutputTokens(imageFallback, outputCap)
				}
			}
		}
	}

	out := make(chan Delta, 16)
	go func() {
		defer close(out)
		defer func() {
			if r := recover(); r != nil {
				select {
				case out <- Delta{Err: fmt.Errorf("provider panic: %v", r)}:
				default:
				}
			}
		}()
		// Derive a cancellable child context so the idle watchdog can
		// abort a stalled stream. cancel runs after the read completes.
		reqCtx, cancel := context.WithCancel(ctx)
		// notify surfaces non-terminal rate-limit/5xx retry notices to
		// the UI (same Delta.Notice channel openai.go/anthropic.go use);
		// it respects ctx so a cancelled run doesn't block on the send.
		notify := func(d Delta) {
			select {
			case out <- d:
			case <-ctx.Done():
			}
		}
		if fastNote != "" {
			notify(Delta{Notice: fastNote})
		}
		var capState *responsesOutputCap
		if defaultCap {
			capState = &responsesOutputCap{model: reqModel, sent: outputCap}
		}
		resp, err := p.doWithAuthCap(reqCtx, cancel, reqBody, imageFallback, notify, capState)
		if err != nil {
			cancel()
			select {
			case out <- Delta{Err: err}:
			case <-ctx.Done():
			}
			return
		}
		defer cancel()
		body := newIdleTimeoutReader(resp.Body, p.cfg.Timeout, cancel)
		defer body.Close()
		p.streamCodexSSEWithInput(ctx, body, out, func() int { return estimateRequestInputTokens(msgs, tools) })
	}()
	return out, nil
}

// doWithAuth performs the POST with bearer + ChatGPT headers.
// Four orthogonal retry paths interleave in one loop:
//   - 401: transparent token refresh (once);
//   - 400 effort-learn: patch reasoning effort from the error (once);
//   - explicit image-input rejection: retry without images and remember it (once);
//   - 429/5xx: up to max_retries, Retry-After honoured as sent (absurd values surfaced),
//     mirroring openai.go/anthropic.go. Each rate-limit retry emits a
//     non-terminal Delta.Notice via notify (may be nil), and after the
//     retries are exhausted the terminal error carries the same
//     "switch model" hint as the other providers.
func (p *CodexProvider) doWithAuth(ctx context.Context, cancel context.CancelFunc, body, imageFallback []byte, notify func(Delta)) (*http.Response, error) {
	return p.doWithAuthCap(ctx, cancel, body, imageFallback, notify, nil)
}

// responsesOutputCap is the default max_output_tokens a request carries; a
// rejection of it is learned and retried once (see learnOutputCapRejection).
type responsesOutputCap struct {
	model   string
	sent    int
	retried bool
}

func (p *CodexProvider) doWithAuthCap(ctx context.Context, cancel context.CancelFunc, body, imageFallback []byte, notify func(Delta), outputCap *responsesOutputCap) (*http.Response, error) {
	access, accountID, err := p.cfg.Tokens.Token(ctx)
	if err != nil {
		return nil, err
	}
	effortRetried := false
	tierRetried := false
	refreshed := false
	visionRetried := false
	zenRemapped := false
	retries := 0
	for {
		if err := WaitRequestSlot(ctx, p.cfg.BackendURL, func(text string) {
			if notify != nil {
				notify(Delta{Notice: text})
			}
		}); err != nil {
			return nil, err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost,
			p.cfg.BackendURL+"/responses", bytes.NewReader(body))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "text/event-stream")
		if access != "" {
			req.Header.Set("Authorization", "Bearer "+access)
		}
		ApplyOpenCodeZenHeaders(req, p.cfg.BackendURL)
		if !p.cfg.StandardResponsesAPI {
			req.Header.Set("OpenAI-Beta", "responses=experimental")
			req.Header.Set("originator", "codex_cli_go")
			if accountID != "" {
				req.Header.Set("chatgpt-account-id", accountID)
			}
			// codex-rs routes a conversation to one cache shard via the
			// session_id header (same value as body prompt_cache_key).
			req.Header.Set("session_id", codexPromptCacheKey(ctx))
			if hasCodexServiceTier(body) {
				req.Header.Set("x-codex-routing-hint", codexRoutingHint(zenEffectiveModel(p.cfg.BackendURL, p.cfg.Model), CodexFastServiceTier))
			}
		}
		resp, err := doWithResponseHeaderTimeout(p.http, req, p.cfg.Timeout, cancel)
		if err != nil {
			return nil, wrapStreamError("http", err)
		}
		if resp.StatusCode/100 == 2 && hasCodexServiceTier(body) {
			logCodexFastSent(ctx, p.cfg.Model, resp.StatusCode, resp.Header)
		}
		if resp.StatusCode/100 == 2 {
			// The ChatGPT backend stamps usage limits on the headers
			// of every 200 — refresh the HUD snapshot here (no extra
			// request). A non-Codex/empty header set yields OK=false
			// and is ignored by setRateLimits.
			p.setRateLimits(accountID, parseCodexRateLimits(resp.Header))
			return resp, nil
		}
		respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
		resp.Body.Close()
		if outputCap != nil && !outputCap.retried {
			if next, ok := learnOutputCapRejection(p.cfg.BackendURL, outputCap.model, outputCap.sent, resp.StatusCode, respBody); ok {
				if patched, patchedOK := withMaxOutputTokens(body, next); patchedOK {
					body = patched
					if len(imageFallback) > 0 {
						imageFallback, _ = withMaxOutputTokens(imageFallback, next)
					}
					outputCap.retried, outputCap.sent = true, next
					continue
				}
			}
		}
		if resp.StatusCode == http.StatusUnauthorized && !refreshed && !p.cfg.StandardResponsesAPI {
			// Transparent refresh + single retry.
			refreshed = true
			access, err = p.cfg.Tokens.Refresh(ctx)
			if err != nil {
				return nil, fmt.Errorf("codex auth expired and refresh failed: %w", err)
			}
			continue
		}
		// Fast mode refused (the priority tier is not available for the
		// model): retry once without service_tier and the routing hint,
		// remember it for this process and tell the user once.
		if !tierRetried && hasCodexServiceTier(body) && isCodexServiceTierRejection(resp.StatusCode, respBody) {
			tierRetried = true
			body = withoutCodexServiceTier(body)
			if len(imageFallback) > 0 {
				imageFallback = withoutCodexServiceTier(imageFallback)
			}
			if note := codexFastRejected(zenEffectiveModel(p.cfg.BackendURL, p.cfg.Model)); note != "" && notify != nil {
				notify(Delta{Notice: note})
			}
			continue
		}
		if effort, ok := LearnReasoningEffortFromError(p.reasoningKey(), resp.StatusCode, respBody, ctx); ok && !effortRetried {
			patch := patchCodexReasoningEffort
			if p.cfg.StandardResponsesAPI && !isOpenCodeZenBaseURL(p.cfg.BackendURL) {
				patch = patchResponsesReasoningEffort
			}
			if patched, patchedOK := patch(body, effort); patchedOK {
				body = patched
				if len(imageFallback) > 0 {
					imageFallback, _ = patch(imageFallback, effort)
				}
				effortRetried = true
				continue
			}
		}
		if !visionRetried && len(imageFallback) > 0 && isImageRejection(resp.StatusCode, respBody) {
			if noteImageRejection(p.caps, p.cfg.Model, resp.StatusCode, respBody) {
				p.imageRejected.Store(true)
			}
			body = imageFallback
			imageFallback = nil
			visionRetried = true
			if notify != nil {
				notify(Delta{Notice: fmt.Sprintf("model %q rejected image input; retrying without images", p.cfg.Model)})
			}
			continue
		}
		// OpenCode Zen retired the configured model (HTTP 410 ModelDeprecated)
		// and named its successor. Learn it, retarget this request and retry
		// once instead of failing the turn — same shape as the effort and
		// vision learning above. Zen-scoped: another provider's 410 is not
		// ours to interpret.
		if !zenRemapped && isOpenCodeZenBaseURL(p.cfg.BackendURL) {
			if repl := zenModelDeprecation(resp.StatusCode, respBody); repl != "" {
				if patched, old, patchedOK := retargetRequestModel(body, repl); patchedOK {
					body = patched
					if len(imageFallback) > 0 {
						if fb, _, fbOK := retargetRequestModel(imageFallback, repl); fbOK {
							imageFallback = fb
						}
					}
					rememberZenReplacement(p.cfg.BackendURL, p.cfg.Model, old, repl)
					zenRemapped = true
					if notify != nil {
						notify(Delta{Notice: fmt.Sprintf("model %q has been deprecated by the provider; now using %q", old, repl)})
					}
					continue
				}
			}
		}
		noteHTTPStatus(ctx, resp.StatusCode)
		if providerResponseRetryable(resp.StatusCode, respBody) && RetryAllowed(retries) && !poolFailsOverRateLimit(ctx, resp.StatusCode) {
			if wait, ok := providerRetryWait(resp.StatusCode, resp.Header, respBody, retries+1); ok {
				retries++
				if notify != nil {
					notify(Delta{Notice: rateLimitNotice(p.cfg.Model, resp.StatusCode, wait, retries)})
				}
				if err := retrySleep(ctx, wait); err != nil {
					return nil, err
				}
				continue
			}
		}
		// Same typed error as Chat Completions: the status and Retry-After
		// survive for FailoverProvider cooldowns; Error() keeps the text.
		return nil, newHTTPResponseError(resp.StatusCode, respBody, providerErrorHint(p.cfg.BackendURL, p.cfg.Model, resp.StatusCode, respBody), resp.Header)
	}
}

// streamCodexSSE parses Responses API SSE events into Deltas.
func (p *CodexProvider) streamCodexSSE(ctx context.Context, r io.Reader, out chan<- Delta) {
	p.streamCodexSSEWithInput(ctx, r, out, nil)
}

// streamCodexSSEWithInput is streamCodexSSE with the request's input-token
// estimate (lazy) for the Estimated usage of an aborted stream.
func (p *CodexProvider) streamCodexSSEWithInput(ctx context.Context, r io.Reader, out chan<- Delta, inputTokens func() int) {
	emit := func(d Delta) bool {
		select {
		case out <- d:
			return true
		case <-ctx.Done():
			return false
		}
	}
	var usage *Usage
	// streamedNonWS counts generated bytes (text, reasoning, tool
	// arguments) for the Estimated usage of an aborted stream.
	streamedNonWS := 0
	var toolWatch toolStreamWatch
	var argsProgress toolArgsProgress
	fail := func(err error) {
		if usage == nil && streamedNonWS > 0 {
			in := 0
			if inputTokens != nil {
				in = inputTokens()
			}
			est := estimatedAbortUsage(in, streamedNonWS)
			if !emit(Delta{Usage: est}) {
				select {
				case out <- Delta{Usage: est}:
				default:
				}
				return
			}
		}
		emit(Delta{Err: err})
	}
	sentRole := false
	toolOutputStarted := false
	var toolCalls responsesToolStream
	lines := newSSELineReader(r)
	for {
		raw, readErr := lines.next()
		if readErr != nil {
			if !errors.Is(readErr, io.EOF) {
				fail(wrapStreamError("sse", readErr))
				return
			}
			break
		}
		line := strings.TrimSpace(raw)
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if data == "" || isDone(data) {
			continue
		}
		if isSSEHeartbeatData(data) {
			continue
		}
		var ev codexEvent
		if err := json.Unmarshal([]byte(data), &ev); err != nil {
			fail(fmt.Errorf("%s: malformed SSE payload: %w", p.responsesAPIName(), err))
			return
		}
		switch ev.Type {
		case "response.output_item.added", "response.function_call_arguments.delta":
			if ev.Type == "response.function_call_arguments.delta" || (ev.Item != nil && ev.Item.Type == "function_call") {
				if err := toolCalls.add(ev); err != nil {
					fail(err)
					return
				}
			}
			if ev.Type == "response.function_call_arguments.delta" && ev.Delta != "" {
				streamedNonWS += nonWhitespaceLen(ev.Delta)
				name, size := toolCalls.progress(ev)
				notice, err := toolWatch.observe(name, size)
				if err != nil {
					fail(err)
					return
				}
				if notice != "" && !emit(Delta{Notice: notice}) {
					return
				}
				if progress := argsProgress.next(name, size); progress != nil && !emit(Delta{ToolArgs: progress}) {
					return
				}
			}
			if ev.Type == "response.output_item.added" && ev.Item != nil && ev.Item.Type == "reasoning" &&
				!isOpenCodeZenBaseURL(p.cfg.BackendURL) {
				if !emit(Delta{OutputStarted: true, ReasoningStarted: true}) {
					return
				}
			}
			started := ev.Type == "response.function_call_arguments.delta" && ev.Delta != ""
			if ev.Item != nil && ev.Item.Type == "function_call" && ev.Item.Name != "" {
				started = true
			}
			if started && !toolOutputStarted {
				if !emit(Delta{OutputStarted: true}) {
					return
				}
				toolOutputStarted = true
			}
		case "response.output_text.delta":
			if !sentRole {
				if !emit(Delta{Role: RoleAssistant}) {
					return
				}
				sentRole = true
			}
			streamedNonWS += nonWhitespaceLen(ev.Delta)
			if !emit(Delta{Content: ev.Delta}) {
				return
			}
		case "response.reasoning_summary_text.delta", "response.reasoning_text.delta":
			streamedNonWS += nonWhitespaceLen(ev.Delta)
			if !emit(Delta{Reasoning: ev.Delta}) {
				return
			}
		case "response.output_item.done":
			if ev.Item != nil && ev.Item.Type == "reasoning" {
				var raw struct {
					Item json.RawMessage `json:"item"`
				}
				if json.Unmarshal([]byte(data), &raw) == nil {
					if !emit(Delta{NativeReasoning: nativeReasoning(ReasoningResponses, p.cfg.Model, p.cfg.BackendURL, raw.Item)}) {
						return
					}
				}
			}
			if ev.Item != nil && ev.Item.Type == "function_call" {
				if err := toolCalls.add(ev); err != nil {
					fail(err)
					return
				}
			}
		case "response.function_call_arguments.done":
			if err := toolCalls.add(ev); err != nil {
				fail(err)
				return
			}
		case "response.completed", "response.incomplete":
			if ev.Response != nil && !p.cfg.StandardResponsesAPI && CodexFastActiveContext(ctx, p.cfg.Model) {
				logCodexFastServed(ctx, p.cfg.Model, ev.Response.ServiceTier)
			}
			// response.incomplete is a normal terminal event when the output
			// budget or a content filter cut the answer short. Keep its text,
			// tool calls and usage and report the truncation, instead of
			// "stream ended before response.completed".
			if ev.Response != nil {
				for index, item := range ev.Response.Output {
					if item.Type == "function_call" {
						if err := toolCalls.add(codexEvent{Type: "response.output_item.done", Item: &item, OutputIndex: &index}); err != nil {
							fail(err)
							return
						}
					}
				}
			}
			for _, call := range toolCalls.calls() {
				if !emit(Delta{ToolCall: &call}) {
					return
				}
			}
			if ev.Response != nil && ev.Response.Usage != nil {
				usage = &Usage{
					Input:  ev.Response.Usage.InputTokens,
					Output: ev.Response.Usage.OutputTokens,
					Total:  ev.Response.Usage.TotalTokens,
				}
				if d := ev.Response.Usage.InputTokensDetails; d != nil && d.CachedTokens != nil {
					usage.CachedInput = *d.CachedTokens
					usage.HasCachedInput = true
				}
				if d := ev.Response.Usage.OutputTokensDetails; d != nil {
					usage.Reasoning = d.ReasoningTokens
				}
			}
			d := Delta{FinishReason: "stop"}
			if ev.Type == "response.incomplete" {
				d.FinishReason = "length"
				if ev.Response != nil && ev.Response.IncompleteDetails != nil && ev.Response.IncompleteDetails.Reason == "content_filter" {
					d.FinishReason = "content_filter"
				}
			}
			if usage != nil {
				d.Usage = usage
			}
			emit(d)
			return
		case "response.failed":
			msg, code := "response failed", ""
			if ev.Response != nil && ev.Response.Error != nil {
				code = ev.Response.Error.Code
				if ev.Response.Error.Message != "" {
					msg = ev.Response.Error.Message
				}
			}
			fail(responsesStreamError(p.responsesAPIName(), code, msg))
			return
		case "error":
			msg, code := ev.Message, ev.Code
			if ev.Error != nil {
				if msg == "" {
					msg = ev.Error.Message
				}
				if code == "" {
					code = ev.Error.Code
				}
			}
			if msg == "" {
				msg = "stream error"
			}
			fail(responsesStreamError(p.responsesAPIName(), code, msg))
			return
		}
	}
	fail(fmt.Errorf("%s: stream ended before response.completed", p.responsesAPIName()))
}
