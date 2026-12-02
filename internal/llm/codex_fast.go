package llm

import (
	"bytes"
	"encoding/json"
	"net/http"
	"sort"
	"strings"
	"sync"
	"sync/atomic"

	"supercli/internal/system/uilang"
)

// Codex "fast mode" (Tryb szybki). OpenAI's Codex CLI (codex-rs) sends
// `"service_tier": "priority"` in the Responses request body - omitted when
// off - plus the header `x-codex-routing-hint: model=<slug>;tier=priority` to
// the ChatGPT backend, for models whose /models catalog entry lists a
// service tier with id "priority" (named "Fast", described by the backend as
// "2x speed, increased usage"): faster responses that use the plan's usage
// limits faster. Sources (openai/codex @ 76d282ae2e):
// protocol/src/config_types.rs (ServiceTier::Fast -> "priority"),
// codex-api/src/common.rs (service_tier, skip_serializing_if is_none),
// core/src/client.rs (routing hint header), protocol/src/openai_models.rs and
// models-manager/models.json (per-model service_tiers).
//
// SuperCli keeps it per model (config codex_fast_models), off by default,
// and sends it only to the ChatGPT Codex backend for a model whose catalog
// advertises the priority tier.

// CodexFastServiceTier is the wire value of fast mode.
const CodexFastServiceTier = "priority"

// CodexServiceTier is one entry of a model's catalog service_tiers.
type CodexServiceTier struct {
	ID          string `json:"id"`
	Name        string `json:"name,omitempty"`
	Description string `json:"description,omitempty"`
}

var codexFast struct {
	sync.RWMutex
	on      map[string]bool             // model slug -> fast mode wanted
	support map[string]CodexServiceTier // model slug -> its priority tier
	known   map[string]bool             // catalog seen for the slug
	// rejected: the backend refused the priority tier for the slug in this
	// process; fast mode is treated as unavailable until the user switches
	// it on again (codexFastRejected).
	rejected map[string]bool
	// noted: the "fast mode unavailable" note was already shown for the
	// slug, so a model that lost the tier says so once, not every step.
	noted map[string]bool
}

func codexFastKey(model string) string { return strings.ToLower(strings.TrimSpace(model)) }

// SetCodexFastModels replaces the models with fast mode on (config).
func SetCodexFastModels(models []string) {
	codexFast.Lock()
	defer codexFast.Unlock()
	codexFast.on = map[string]bool{}
	for _, m := range models {
		if k := codexFastKey(m); k != "" {
			codexFast.on[k] = true
		}
	}
}

// CodexFastModels lists the models with fast mode on, sorted.
func CodexFastModels() []string {
	codexFast.RLock()
	defer codexFast.RUnlock()
	out := make([]string, 0, len(codexFast.on))
	for k := range codexFast.on {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// SetCodexFastMode switches fast mode for one model and returns the new list.
func SetCodexFastMode(model string, on bool) []string {
	k := codexFastKey(model)
	codexFast.Lock()
	if codexFast.on == nil {
		codexFast.on = map[string]bool{}
	}
	if k != "" {
		if on {
			codexFast.on[k] = true
			// An explicit switch-on tries the tier again.
			delete(codexFast.rejected, k)
			delete(codexFast.noted, k)
		} else {
			delete(codexFast.on, k)
		}
	}
	codexFast.Unlock()
	return CodexFastModels()
}

// setCodexServiceTiers records a model's catalog tiers.
func setCodexServiceTiers(model string, tiers []CodexServiceTier) {
	k := codexFastKey(model)
	if k == "" {
		return
	}
	codexFast.Lock()
	defer codexFast.Unlock()
	if codexFast.support == nil {
		codexFast.support, codexFast.known = map[string]CodexServiceTier{}, map[string]bool{}
	}
	codexFast.known[k] = true
	delete(codexFast.support, k)
	for _, t := range tiers {
		if strings.EqualFold(strings.TrimSpace(t.ID), CodexFastServiceTier) {
			codexFast.support[k] = t
		}
	}
}

// CodexFastSupport reports whether model's catalog lists the priority tier,
// with the tier (its backend description says what it costs).
func CodexFastSupport(model string) (CodexServiceTier, bool) {
	codexFast.RLock()
	defer codexFast.RUnlock()
	k := codexFastKey(model)
	t, ok := codexFast.support[k]
	return t, ok && !codexFast.rejected[k]
}

// CodexFastActive: fast mode is on for model and the model supports it.
func CodexFastActive(model string) bool {
	codexFast.RLock()
	defer codexFast.RUnlock()
	k := codexFastKey(model)
	_, supported := codexFast.support[k]
	return supported && codexFast.on[k] && !codexFast.rejected[k]
}

// FastModeState is the fast-mode control of the active model.
type FastModeState struct {
	Supported   bool   `json:"supported"`
	On          bool   `json:"on"`
	Description string `json:"description,omitempty"`
}

// ProviderFastModeState describes fast mode for the provider's model: only
// the ChatGPT Codex backend has it.
func ProviderFastModeState(provider Provider) FastModeState {
	p, ok := Unwrap(provider).(*CodexProvider)
	if !ok || p.cfg.StandardResponsesAPI {
		return FastModeState{}
	}
	tier, supported := CodexFastSupport(p.cfg.Model)
	return FastModeState{Supported: supported, On: supported && CodexFastActive(p.cfg.Model), Description: tier.Description}
}

// withCodexServiceTier appends service_tier as the last field of a
// marshalled codexRequest object (like prompt_cache_key).
func withCodexServiceTier(body []byte, tier string) []byte {
	if tier == "" || len(body) < 2 || body[len(body)-1] != '}' {
		return body
	}
	enc, err := json.Marshal(tier)
	if err != nil {
		return body
	}
	out := make([]byte, 0, len(body)+len(enc)+18)
	out = append(out, body[:len(body)-1]...)
	out = append(out, `,"service_tier":`...)
	out = append(out, enc...)
	return append(out, '}')
}

// codexRoutingHint is codex-rs's x-codex-routing-hint value for a tier.
func codexRoutingHint(model, tier string) string {
	return "model=" + model + ";tier=" + tier
}

// codexFastUnavailableNote returns the one-time note for a model that has
// fast mode on but whose catalog no longer lists the priority tier (the
// request goes out without it); "" otherwise or once already shown.
func codexFastUnavailableNote(model string) string {
	k := codexFastKey(model)
	codexFast.Lock()
	defer codexFast.Unlock()
	if k == "" || !codexFast.on[k] || !codexFast.known[k] {
		return ""
	}
	if _, supported := codexFast.support[k]; supported && !codexFast.rejected[k] {
		return ""
	}
	return codexFastNoteLocked(k, model)
}

// codexFastRejected records that the backend refused the priority tier for
// model, so later requests omit it, and returns the note to show (once).
func codexFastRejected(model string) string {
	k := codexFastKey(model)
	if k == "" {
		return ""
	}
	codexFast.Lock()
	defer codexFast.Unlock()
	if codexFast.rejected == nil {
		codexFast.rejected = map[string]bool{}
	}
	codexFast.rejected[k] = true
	return codexFastNoteLocked(k, model)
}

func codexFastNoteLocked(k, model string) string {
	if codexFast.noted[k] {
		return ""
	}
	if codexFast.noted == nil {
		codexFast.noted = map[string]bool{}
	}
	codexFast.noted[k] = true
	return uilang.Format(NoticeLanguage(), "app.fast.unavailable", model)
}

// isCodexServiceTierRejection: a client error (not auth, not rate limit)
// whose body names the service tier - the backend does not offer the
// priority tier for this model (any more).
func isCodexServiceTierRejection(status int, body []byte) bool {
	if status < 400 || status >= 500 || status == http.StatusUnauthorized || status == http.StatusTooManyRequests {
		return false
	}
	low := bytes.ToLower(body)
	return bytes.Contains(low, []byte("service_tier")) || bytes.Contains(low, []byte("service tier")) ||
		(bytes.Contains(low, []byte(CodexFastServiceTier)) && bytes.Contains(low, []byte("tier")))
}

// hasCodexServiceTier reports whether a request body carries fast mode.
func hasCodexServiceTier(body []byte) bool {
	return bytes.Contains(body, []byte(`"service_tier":"`+CodexFastServiceTier+`"`))
}

// withoutCodexServiceTier removes service_tier from a request body.
func withoutCodexServiceTier(body []byte) []byte {
	if !hasCodexServiceTier(body) {
		return body
	}
	if out := bytes.Replace(body, []byte(`,"service_tier":"`+CodexFastServiceTier+`"`), nil, 1); !hasCodexServiceTier(out) {
		return out
	}
	var req map[string]json.RawMessage
	if err := json.Unmarshal(body, &req); err != nil {
		return body
	}
	delete(req, "service_tier")
	out, err := json.Marshal(req)
	if err != nil {
		return body
	}
	return out
}

// noticeLanguage is the UI language of provider notices meant for the user
// (config language; config.SetLanguage keeps it current).
var noticeLanguage atomic.Value

// SetNoticeLanguage sets the UI language of user-facing provider notices.
func SetNoticeLanguage(language string) {
	if language = uilang.Normalize(language); language != "" {
		noticeLanguage.Store(language)
	}
}

// NoticeLanguage returns the UI language of provider notices (English when
// never set).
func NoticeLanguage() string {
	if v, ok := noticeLanguage.Load().(string); ok && v != "" {
		return v
	}
	return uilang.English
}
