package llm

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync/atomic"
	"time"
)

const anthropicVersion = "2023-06-01"

// NormalizeAnthropicBaseURL canonicalizes a user-supplied Anthropic base URL to
// the API version root (e.g. ".../v1"), so callers can safely append
// "/messages" or "/models" without producing a doubled path.
//
// Anthropic's documented endpoint is https://api.anthropic.com/v1/messages, and
// many Anthropic-compatible proxies advertise the full ".../v1/messages" URL.
// Users naturally paste that whole URL as the provider base URL. Without this
// normalization the request path becomes ".../v1/messages/messages" (404) and
// model discovery hits ".../v1/messages/v1/models" (404) — i.e. "the Anthropic
// endpoint doesn't work". Stripping a trailing "/messages" (and any trailing
// slash) makes both the paste-the-endpoint and paste-the-root forms work.
func NormalizeAnthropicBaseURL(base string) string {
	if IsAnyRouterBaseURL(base) {
		return NormalizeAnyRouterBaseURL(base)
	}
	base = strings.TrimSpace(base)
	base = strings.TrimRight(base, "/")
	if strings.HasSuffix(base, "/messages") {
		base = strings.TrimSuffix(base, "/messages")
		base = strings.TrimRight(base, "/")
	}
	return base
}

// AnthropicConfig configures the native Anthropic Messages API provider.
type AnthropicConfig struct {
	BaseURL   string
	APIKey    string
	Tokens    AnthropicTokenSource // optional OAuth credentials, refreshed before requests
	Model     string
	MaxTokens int
	// Timeout bounds response-header wait and the maximum idle gap between
	// SSE bytes. It is not a whole-request cap. Defaults to 300s.
	Timeout time.Duration
	// ConnectTimeout is the TCP connect (dial) timeout. Defaults to 30s.
	ConnectTimeout time.Duration
	HTTPClient     *http.Client
	Capabilities   *CapabilityRegistry
	// Sampling overrides the process-global sampling settings for this
	// provider. Only temperature/top_p/top_k reach the Messages API —
	// Anthropic has no presence/frequency/repeat penalty, min_p or seed.
	Sampling Sampling
}

// AnthropicProvider implements Provider using Anthropic's /v1/messages SSE API.
type AnthropicProvider struct {
	cfg      AnthropicConfig
	http     *http.Client
	caps     *CapabilityRegistry
	sampling Sampling

	// imageRejected is endpoint-local evidence learned from an explicit
	// upstream rejection. It never mutates the shared model catalog.
	imageRejected atomic.Bool
}

func NewAnthropic(cfg AnthropicConfig) (*AnthropicProvider, error) {
	if cfg.Model == "" {
		return nil, fmt.Errorf("llm.NewAnthropic: Model is empty")
	}
	if cfg.BaseURL == "" {
		cfg.BaseURL = "https://api.anthropic.com/v1"
	}
	cfg.BaseURL = NormalizeAnthropicBaseURL(cfg.BaseURL)
	// This provider explicitly requires the 1M beta on its Messages API.
	// Opt in before the first request rather than paying a known 400 retry.
	if IsAnyRouterBaseURL(cfg.BaseURL) {
		rememberEndpointBeta(cfg.BaseURL, anthropicBetaContext1M)
	}
	cfg.APIKey = CleanAPIKey(cfg.APIKey)
	if cfg.MaxTokens <= 0 {
		cfg.MaxTokens = 4096
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = 300 * time.Second // idle/inactivity timeout
	}
	if cfg.ConnectTimeout <= 0 {
		cfg.ConnectTimeout = 30 * time.Second
	}
	if cfg.HTTPClient == nil {
		// Zen's edge fingerprints the TLS ClientHello AND the HTTP request
		// bytes: for opencode.ai we replay the bun handshake and write raw
		// bun-shaped HTTP; every other backend keeps the stock transport.
		if zenClient := newOpenCodeZenHTTPClient(cfg.BaseURL, cfg.ConnectTimeout); zenClient != nil {
			cfg.HTTPClient = zenClient
		} else {
			transport := http.DefaultTransport.(*http.Transport).Clone()
			transport.DialContext = (&net.Dialer{Timeout: cfg.ConnectTimeout, KeepAlive: 30 * time.Second}).DialContext
			transport.ResponseHeaderTimeout = 0 // bounded per request below so custom clients behave the same
			withConnectionHealthCheck(transport)
			cfg.HTTPClient = &http.Client{Transport: transport} // no Client.Timeout: streaming body must not be capped
		}
	}
	caps := cfg.Capabilities
	if caps == nil {
		caps = NewCapabilityRegistry()
	}
	sampling := resolveSampling(cfg.Sampling).anthropicOnly()
	logSampling("anthropic", cfg.Model, sampling)
	return &AnthropicProvider{cfg: cfg, http: cfg.HTTPClient, caps: caps, sampling: sampling}, nil
}

func (p *AnthropicProvider) Name() string { return p.cfg.Model }

func (p *AnthropicProvider) SupportsVision() bool {
	if p.imageRejected.Load() {
		return false
	}
	if _, ok := p.caps.Get(p.cfg.Model); ok {
		return p.caps.AllowsVisionAttempt(p.cfg.Model)
	}
	return strings.Contains(strings.ToLower(p.cfg.Model), "claude")
}

func (p *AnthropicProvider) Complete(ctx context.Context, msgs []Message, tools []ToolDef) (<-chan Delta, error) {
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
	msgs = filterNativeReasoning(msgs, ReasoningAnthropic, p.cfg.Model, p.cfg.BaseURL)
	// Only authoritative text-only metadata blocks image input. Missing or
	// incomplete capability metadata remains optimistic, so custom
	// Anthropic-compatible gateways can still prove they support vision.
	visionAttempt := p.caps.AllowsVisionAttempt(p.cfg.Model) && !p.imageRejected.Load()
	cacheConversation := anthropicConversationCaching(ctx, p.cfg.BaseURL)
	// OpenCode Zen retires models in place (410 ModelDeprecated); a successor
	// learned earlier goes straight onto the wire (see do).
	reqModel := zenEffectiveModel(p.cfg.BaseURL, p.cfg.Model)
	body, err := buildAnthropicRequestWithCaching(reqModel, msgs, tools, visionAttempt, p.cfg.MaxTokens, p.sampling, cacheConversation, ctx)
	if err != nil {
		return nil, fmt.Errorf("build request: %w", err)
	}
	var imageFallback []byte
	if visionAttempt && messagesContainImage(msgs) {
		imageFallback, err = buildAnthropicRequestWithCaching(reqModel, msgs, tools, false, p.cfg.MaxTokens, p.sampling, cacheConversation, ctx)
		if err != nil {
			return nil, fmt.Errorf("build image fallback request: %w", err)
		}
	}
	if p.cfg.Tokens != nil {
		body, err = claudeOAuthRequest(body, true)
		if err != nil {
			return nil, fmt.Errorf("Claude request: %w", err)
		}
		if len(imageFallback) > 0 {
			imageFallback, err = claudeOAuthRequest(imageFallback, true)
			if err != nil {
				return nil, fmt.Errorf("Claude image request: %w", err)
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
		notify := func(msg string) {
			select {
			case out <- Delta{Notice: msg}:
			case <-ctx.Done():
			}
		}
		resp, err := p.do(reqCtx, cancel, body, imageFallback, notify)
		if err != nil {
			cancel()
			select {
			case out <- Delta{Err: err}:
			case <-ctx.Done():
			}
			return
		}
		defer cancel()
		respBody := newIdleTimeoutReader(resp.Body, p.cfg.Timeout, cancel)
		defer respBody.Close()
		// Capture the actual request, including a negotiated image fallback.
		// The hash is local metadata, never an instruction or API field.
		actual := body
		if resp.Request != nil && resp.Request.GetBody != nil {
			if reader, e := resp.Request.GetBody(); e == nil {
				if raw, e := anthropicReplayRequestBytes(reader); e == nil {
					actual = raw
				}
				_ = reader.Close()
			}
		}
		// Signed-history prefixes use SuperCli's canonical names and instructions;
		// the deterministic OAuth wire wrapper must not invalidate them next turn.
		if p.cfg.Tokens != nil {
			if canonical, e := claudeOAuthRequest(actual, false); e == nil {
				actual = canonical
			}
		}
		streamCtx := context.WithValue(ctx, anthropicPrefixKey{}, anthropicRequestPrefix(actual))
		if err := p.streamSSE(streamCtx, respBody, out); err != nil {
			select {
			case out <- Delta{Err: err}:
			case <-ctx.Done():
			}
		}
	}()
	return out, nil
}

// do posts the request with the same 429/5xx retry policy as the OpenAI
// provider: up to max_retries retries (-1 = until success or cancel),
// Retry-After honoured as sent (absurd values surfaced), a notify callback per
// wait so the UI shows the pause. notify may be nil.
func (p *AnthropicProvider) do(ctx context.Context, cancel context.CancelFunc, body, imageFallback []byte, notify func(string)) (*http.Response, error) {
	retries := 0
	thinkingRetried := false
	betaRetried := false
	visionRetried := false
	zenRemapped := false
	authRetried := false
	for {
		if err := WaitRequestSlot(ctx, p.cfg.BaseURL, notify); err != nil {
			return nil, err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.cfg.BaseURL+"/messages", bytes.NewReader(body))
		if err != nil {
			return nil, err
		}
		if !isOpenCodeZenBaseURL(p.cfg.BaseURL) {
			req.GetBody = anthropicOwnedGetBody(body)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "text/event-stream")
		req.Header.Set("anthropic-version", anthropicVersion)
		// Beta features this endpoint has demanded on an earlier request
		// (see anthropic_beta.go). Empty for every endpoint that never asked.
		if beta := endpointBetaHeader(p.cfg.BaseURL); beta != "" {
			req.Header.Set("anthropic-beta", beta)
		}
		if p.cfg.Tokens != nil {
			if err := applyAnthropicOAuth(ctx, req, p.cfg.Tokens, false); err != nil {
				return nil, err
			}
		} else if p.cfg.APIKey != "" {
			req.Header.Set("x-api-key", p.cfg.APIKey)
		}
		if isOpenCodeZenBaseURL(p.cfg.BaseURL) && req.Header.Get("x-api-key") == "" {
			req.Header.Set("x-api-key", "public")
		}
		ApplyOpenCodeZenHeaders(req, p.cfg.BaseURL)
		resp, err := doWithResponseHeaderTimeout(p.http, req, p.cfg.Timeout, cancel)
		if err != nil {
			return nil, fmt.Errorf("http: %w", err)
		}
		if observer, ok := p.cfg.Tokens.(interface{ ObserveUsageHeaders(http.Header, string) }); ok {
			observer.ObserveUsageHeaders(resp.Header, strings.TrimPrefix(req.Header.Get("Authorization"), "Bearer "))
		}
		if resp.StatusCode/100 == 2 {
			return resp, nil
		}
		respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
		resp.Body.Close()
		if resp.StatusCode == http.StatusUnauthorized && p.cfg.Tokens != nil && !authRetried {
			if err := renewRejectedAnthropicToken(ctx, req, p.cfg.Tokens); err != nil {
				return nil, err
			}
			authRetried = true
			continue
		}
		// The endpoint refused until a beta feature is opted into. The body is
		// drained and closed above, the request bytes are unchanged and nothing
		// has been written anywhere, so replaying it is free of side effects —
		// including for the streaming path, where the stream is only handed to
		// the caller after do returns. Once per call, and never for a feature
		// already being sent: a gate that stays shut with the header on is a
		// real error and must surface as one.
		if header, ok := looksLikeBetaRequired(resp.StatusCode, respBody); ok &&
			!betaRetried && !endpointRequiresBeta(p.cfg.BaseURL, header) {
			rememberEndpointBeta(p.cfg.BaseURL, header)
			betaRetried = true
			continue
		}
		// The backend named the other thinking type (adaptive vs budget). That is
		// not evidence that reasoning is unsupported: switch the form and keep
		// the user's effort instead of silently dropping thinking.
		if resp.StatusCode == 400 && !thinkingRetried && rememberAnthropicThinkingMode(p.cfg.Model, respBody) {
			if effort := ReasoningEffortForModel(p.cfg.Model, ctx); effort != "" {
				if patched, patchedOK := patchAnthropicThinkingForModel(body, p.cfg.Model, effort); patchedOK {
					body = patched
					thinkingRetried = true
					continue
				}
			}
		}
		if effort, ok := LearnReasoningEffortFromError(p.cfg.Model, resp.StatusCode, respBody, ctx); ok && !thinkingRetried {
			if patched, patchedOK := patchAnthropicThinkingForModel(body, p.cfg.Model, effort); patchedOK {
				body = patched
				thinkingRetried = true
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
				notify(fmt.Sprintf("model %q rejected image input; retrying without images", p.cfg.Model))
			}
			continue
		}
		// OpenCode Zen retired the configured model (HTTP 410 ModelDeprecated)
		// and named its successor. Learn it, retarget this request and retry
		// once instead of failing the turn — same shape as the beta/effort/
		// vision learning above, and Zen-scoped for the same reason.
		if !zenRemapped && isOpenCodeZenBaseURL(p.cfg.BaseURL) {
			if repl := zenModelDeprecation(resp.StatusCode, respBody); repl != "" {
				if patched, old, patchedOK := retargetRequestModel(body, repl); patchedOK {
					body = patched
					if len(imageFallback) > 0 {
						if fb, _, fbOK := retargetRequestModel(imageFallback, repl); fbOK {
							imageFallback = fb
						}
					}
					rememberZenReplacement(p.cfg.BaseURL, p.cfg.Model, old, repl)
					zenRemapped = true
					if notify != nil {
						notify(fmt.Sprintf("model %q has been deprecated by the provider; now using %q", old, repl))
					}
					continue
				}
			}
		}
		// Typed (same text as before): the status and Retry-After let an
		// account pool put this account into cooldown.
		noteHTTPStatus(ctx, resp.StatusCode)
		terminal := newHTTPResponseError(resp.StatusCode, respBody, providerErrorHint(p.cfg.BaseURL, p.cfg.Model, resp.StatusCode, respBody), resp.Header)
		if !providerResponseRetryable(resp.StatusCode, respBody) || !RetryAllowed(retries) || poolFailsOverRateLimit(ctx, resp.StatusCode) {
			return nil, terminal
		}
		backoff, ok := providerRetryWait(resp.StatusCode, resp.Header, respBody, retries+1)
		if !ok {
			return nil, terminal
		}
		retries++
		if notify != nil {
			notify(rateLimitNotice(p.cfg.Model, resp.StatusCode, backoff, retries))
		}
		if err := retrySleep(ctx, backoff); err != nil {
			return nil, err
		}
	}
}
