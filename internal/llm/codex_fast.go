package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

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
//
// The advertisement (openai/codex main, protocol/src/openai_models.rs,
// ModelPreset::supports_fast_mode): service_tiers lists {"id":"priority",
// "name":"Fast","description":"1.5x speed, increased usage"} - the speed
// multiplier is per model, in the description - or, the deprecated form,
// additional_speed_tiers contains "fast". The live /models response sent to
// SuperCli can omit both fields (seen with gpt-6.2-sol, which the official
// Codex app offers in fast mode), so a model whose entry says nothing about
// tiers is treated as "may support it": the switch is offered and a refusal
// by the backend turns it off for the process (codexFastRejected). Only an
// explicit list without the tier means "not available".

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
	// assumed: the catalog entry carried no tier fields at all, so the
	// tier in support is assumed, not advertised.
	assumed map[string]bool
	// rejected: the backend refused the priority tier for the slug; fast
	// mode is treated as unavailable until this time (fast_mode_retry_minutes
	// after the refusal), then the tier is tried again (codexFastRejected).
	rejected map[string]time.Time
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

// setCodexServiceTiers records a model's catalog tiers: service_tiers
// (nil = absent) and the deprecated additional_speed_tiers (nil = absent).
func setCodexServiceTiers(model string, tiers []CodexServiceTier, speedTiers []string) {
	k := codexFastKey(model)
	if k == "" {
		return
	}
	codexFast.Lock()
	defer codexFast.Unlock()
	if codexFast.support == nil {
		codexFast.support, codexFast.known = map[string]CodexServiceTier{}, map[string]bool{}
	}
	if codexFast.assumed == nil {
		codexFast.assumed = map[string]bool{}
	}
	codexFast.known[k] = true
	delete(codexFast.support, k)
	delete(codexFast.assumed, k)
	for _, t := range tiers {
		if strings.EqualFold(strings.TrimSpace(t.ID), CodexFastServiceTier) {
			codexFast.support[k] = t
			return
		}
	}
	fast := CodexServiceTier{ID: CodexFastServiceTier, Name: "Fast"}
	for _, t := range speedTiers {
		if strings.EqualFold(strings.TrimSpace(t), codexSpeedTierFast) {
			codexFast.support[k] = fast
			return
		}
	}
	if tiers == nil && speedTiers == nil {
		codexFast.support[k] = fast
		codexFast.assumed[k] = true
	}
}

// codexSpeedTierFast is additional_speed_tiers' name of the priority tier
// (codex-rs SPEED_TIER_FAST).
const codexSpeedTierFast = "fast"

// codexSpeedMultiplier reads the speed multiplier from a tier description
// ("1.5x speed, increased usage" -> 1.5); 0 when it names none.
var codexSpeedMultiplierRE = regexp.MustCompile(`(?i)(\d+(?:[.,]\d+)?)\s*[x×]`)

func codexSpeedMultiplier(description string) float64 {
	m := codexSpeedMultiplierRE.FindStringSubmatch(description)
	if m == nil {
		return 0
	}
	v, err := strconv.ParseFloat(strings.ReplaceAll(m[1], ",", "."), 64)
	if err != nil || v <= 1 || v > 100 {
		return 0
	}
	return v
}

// logCodexCatalogTierShape logs, once per catalog fetch, how many listed
// models carry no tier advertisement and which tier-like fields the raw
// entries have (names only, never values of other fields), so the next
// run shows the backend's real shape.
func logCodexCatalogTierShape(body []byte, models []CodexModel) {
	missing := 0
	for _, m := range models {
		if m.Visibility == "list" && m.ServiceTiers == nil && m.AdditionalSpeedTiers == nil {
			missing++
		}
	}
	if missing == 0 {
		return
	}
	var raw struct {
		Models []map[string]json.RawMessage `json:"models"`
	}
	fields := map[string]bool{}
	if json.Unmarshal(body, &raw) == nil {
		for _, m := range raw.Models {
			for key := range m {
				low := strings.ToLower(key)
				if strings.Contains(low, "tier") || strings.Contains(low, "speed") || strings.Contains(low, "fast") {
					fields[key] = true
				}
			}
		}
	}
	names := make([]string, 0, len(fields))
	for k := range fields {
		names = append(names, k)
	}
	sort.Strings(names)
	log.Printf("codex models: %d of %d models advertise no service tier; fast mode is offered as unconfirmed (tier fields seen: %v)", missing, len(models), names)
}

// CodexFastSupport reports whether model's catalog lists the priority tier,
// with the tier (its backend description says what it costs).
func CodexFastSupport(model string) (CodexServiceTier, bool) {
	codexFast.RLock()
	defer codexFast.RUnlock()
	k := codexFastKey(model)
	t, ok := codexFast.support[k]
	return t, ok && !codexFastRejectedLocked(k)
}

// CodexFastActive: fast mode is on for model and the model supports it.
func CodexFastActive(model string) bool {
	codexFast.RLock()
	defer codexFast.RUnlock()
	k := codexFastKey(model)
	_, supported := codexFast.support[k]
	return supported && codexFast.on[k] && !codexFastRejectedLocked(k)
}

// fastModeRetry is how long a refused priority tier stays off for a model
// before it is tried again (setting fast_mode_retry_minutes).
var fastModeRetry atomic.Int64

// DefaultFastModeRetry is the default of fast_mode_retry_minutes.
const DefaultFastModeRetry = time.Hour

// SetFastModeRetry installs fast_mode_retry_minutes (<= 0: default 1 h).
func SetFastModeRetry(d time.Duration) {
	if d <= 0 {
		d = DefaultFastModeRetry
	}
	fastModeRetry.Store(int64(d))
}

func fastModeRetryAfter() time.Duration {
	if d := time.Duration(fastModeRetry.Load()); d > 0 {
		return d
	}
	return DefaultFastModeRetry
}

// fastNow is the clock of the fast-mode refusal window (tests).
var fastNow = time.Now

// codexFastRejectedLocked: the tier was refused and the retry time has not
// come. Caller holds codexFast (read or write).
func codexFastRejectedLocked(k string) bool {
	until, ok := codexFast.rejected[k]
	return ok && fastNow().Before(until)
}

// CodexFastUnavailableUntil reports when a refused priority tier is tried
// again for model (zero when it is not refused now).
func CodexFastUnavailableUntil(model string) time.Time {
	codexFast.RLock()
	defer codexFast.RUnlock()
	k := codexFastKey(model)
	if !codexFastRejectedLocked(k) {
		return time.Time{}
	}
	return codexFast.rejected[k]
}

// FastUnavailableNotice is the UI line of a refused priority tier (the GUI
// and TUI translate it by pattern: "tryb szybki tymczasowo niedostępny dla
// X do HH:MM").
func FastUnavailableNotice(model string, until time.Time) string {
	return fmt.Sprintf("fast mode temporarily unavailable for %s until %s", model, until.Local().Format("15:04"))
}

// Fast-mode roles: every model role SuperCli runs besides the main chat has
// its own setting (config <role>_fast_mode): unset follows the main chat's
// per-model setting (codex_fast_models), true/false force it on/off for that
// role's requests to every model that offers the tier.
const (
	FastRoleTask    = "task"    // delegated workers (task_fast_mode)
	FastRoleAdvisor = "advisor" // advisor second opinions (advisor_fast_mode)
	FastRoleReview  = "review"  // post-work review and draft verdicts (review_fast_mode)
	FastRoleDarwin  = "darwin"  // Darwin candidates and judge (darwin_fast_mode)
	FastRoleConsult = "consult" // consult samples and judge (consult_fast_mode)
	FastRoleCompact = "compact" // context compaction / summaries (compact_fast_mode)
)

// FastRoles lists the roles in settings order.
var FastRoles = []string{FastRoleTask, FastRoleAdvisor, FastRoleReview, FastRoleDarwin, FastRoleConsult, FastRoleCompact}

var codexFastRoles struct {
	sync.RWMutex
	set map[string]bool // role -> forced on/off; absent = follow the main chat
}

// SetCodexFastRoles installs the per-role settings (nil = follow the main
// chat's per-model setting).
func SetCodexFastRoles(roles map[string]*bool) {
	set := map[string]bool{}
	for role, v := range roles {
		if v != nil {
			set[role] = *v
		}
	}
	codexFastRoles.Lock()
	codexFastRoles.set = set
	codexFastRoles.Unlock()
}

// codexFastRoleKey marks a request tree with a role whose calls carry no
// role purpose of their own (Darwin candidates run full agent loops).
type codexFastRoleKey struct{}

// WithCodexFastRole scopes a fast-mode role to a request tree. A more
// specific purpose set deeper (WithPurpose, e.g. compaction inside a worker)
// still decides the role of that call.
func WithCodexFastRole(ctx context.Context, role string) context.Context {
	if role == "" {
		return ctx
	}
	return context.WithValue(ctx, codexFastRoleKey{}, role)
}

// CodexFastRole is the fast-mode role of a call: from its purpose label
// when it names a role, else from WithCodexFastRole, "" = the main chat.
func CodexFastRole(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	switch PurposeFromContext(ctx) {
	case PurposeTask:
		return FastRoleTask
	case PurposeAdvisor:
		return FastRoleAdvisor
	case PurposeVerdict:
		return FastRoleReview
	case PurposeDarwin:
		return FastRoleDarwin
	case PurposeConsult, PurposeJudge:
		return FastRoleConsult
	case PurposeCompact:
		return FastRoleCompact
	}
	role, _ := ctx.Value(codexFastRoleKey{}).(string)
	return role
}

// codexFastWanted reports whether fast mode is wanted for model in ctx:
// the call's role setting when one is set, the per-model setting otherwise.
func codexFastWanted(ctx context.Context, model string) bool {
	if role := CodexFastRole(ctx); role != "" {
		codexFastRoles.RLock()
		on, ok := codexFastRoles.set[role]
		codexFastRoles.RUnlock()
		if ok {
			return on
		}
	}
	codexFast.RLock()
	defer codexFast.RUnlock()
	return codexFast.on[codexFastKey(model)]
}

// CodexFastActiveContext is CodexFastActive with the call's role setting
// (CodexFastRole) applied.
func CodexFastActiveContext(ctx context.Context, model string) bool {
	if !codexFastWanted(ctx, model) {
		return false
	}
	_, supported := CodexFastSupport(model)
	return supported
}

// FastModeState is the fast-mode control of the active model.
type FastModeState struct {
	Supported   bool   `json:"supported"`
	On          bool   `json:"on"`
	Description string `json:"description,omitempty"`
	// Multiplier is the catalog's speed multiplier (1.5, 2); 0 = unknown.
	Multiplier float64 `json:"multiplier,omitempty"`
	// Unconfirmed: the catalog did not advertise tiers for the model, so
	// the switch is offered without the backend's confirmation.
	Unconfirmed bool `json:"unconfirmed,omitempty"`
}

// ProviderFastModeState describes fast mode for the provider's model: only
// the ChatGPT Codex backend has it.
func ProviderFastModeState(provider Provider) FastModeState {
	return ProviderFastModeStateContext(context.Background(), provider)
}

// ProviderFastModeStateContext is ProviderFastModeState for a request tree
// whose role has its own setting (a worker's task_fast_mode, ...).
func ProviderFastModeStateContext(ctx context.Context, provider Provider) FastModeState {
	p, ok := Unwrap(provider).(*CodexProvider)
	if !ok || p.cfg.StandardResponsesAPI {
		return FastModeState{}
	}
	tier, supported := CodexFastSupport(p.cfg.Model)
	codexFast.RLock()
	unconfirmed := supported && codexFast.assumed[codexFastKey(p.cfg.Model)]
	codexFast.RUnlock()
	return FastModeState{Supported: supported, On: supported && CodexFastActiveContext(ctx, p.cfg.Model), Description: tier.Description,
		Multiplier: codexSpeedMultiplier(tier.Description), Unconfirmed: unconfirmed}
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
func codexFastUnavailableNote(ctx context.Context, model string) string {
	k := codexFastKey(model)
	wanted := codexFastWanted(ctx, model)
	codexFast.Lock()
	defer codexFast.Unlock()
	if k == "" || !wanted || !codexFast.known[k] {
		return ""
	}
	if _, supported := codexFast.support[k]; supported && !codexFastRejectedLocked(k) {
		return ""
	}
	return codexFastNoteLocked(k, model)
}

// codexFastRejected records that the backend refused the priority tier for
// model: requests omit it for fast_mode_retry_minutes, then try it again (a
// refusal can be temporary). It returns the line to show with the time.
func codexFastRejected(model string) string {
	k := codexFastKey(model)
	if k == "" {
		return ""
	}
	codexFast.Lock()
	defer codexFast.Unlock()
	if codexFast.rejected == nil {
		codexFast.rejected = map[string]time.Time{}
	}
	until := fastNow().Add(fastModeRetryAfter())
	codexFast.rejected[k] = until
	if codexFast.noted == nil {
		codexFast.noted = map[string]bool{}
	}
	codexFast.noted[k] = true // this line already told the user
	return FastUnavailableNotice(model, until)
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
// about the service tier - the backend does not offer the priority tier for
// this model (now). A structured error decides by its fields (param or code
// naming service_tier); only a body without them is read as text.
func isCodexServiceTierRejection(status int, body []byte) bool {
	if status < 400 || status >= 500 || status == http.StatusUnauthorized || status == http.StatusTooManyRequests {
		return false
	}
	var structured struct {
		Error *struct {
			Param string `json:"param"`
			Code  any    `json:"code"`
		} `json:"error"`
		Param string `json:"param"`
		Code  any    `json:"code"`
	}
	if json.Unmarshal(body, &structured) == nil {
		param, code := structured.Param, fmt.Sprint(structured.Code)
		if structured.Error != nil {
			param, code = structured.Error.Param, fmt.Sprint(structured.Error.Code)
		}
		if code == "<nil>" {
			code = ""
		}
		if param != "" || code != "" {
			return strings.EqualFold(param, "service_tier") || strings.Contains(strings.ToLower(code), "service_tier")
		}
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

// logCodexFastSent records (supercli*.log, no tokens or bodies) that a
// request went out with service_tier "priority", its role and the response
// headers that name a tier or priority, if the backend sends any - so the
// user can check fast mode on a real account.
func logCodexFastSent(ctx context.Context, model string, status int, header http.Header) {
	var tierHeaders []string
	for name, values := range header {
		low := strings.ToLower(name)
		if strings.Contains(low, "tier") || strings.Contains(low, "priority") || strings.Contains(low, "processing") {
			tierHeaders = append(tierHeaders, name+"="+strings.Join(values, ","))
		}
	}
	sort.Strings(tierHeaders)
	fastLogChanged(ctx, "sent", model, fmt.Sprintf("http %d; tier headers: %v", status, tierHeaders), func(fact, repeats string) {
		log.Printf("codex fast mode: sent service_tier=%s model=%s role=%s; %s%s",
			CodexFastServiceTier, model, codexFastRoleName(ctx), fact, repeats)
	})
}

// fastLog keeps the fast-mode log to one line per model, role and session,
// and a new line when what it says changes: the pairs were logged for every
// request (1896 pairs in a day, all identical). The count of identical
// requests since the last line goes with the next one, so nothing is lost.
var fastLog struct {
	sync.Mutex
	last map[string]*fastLogEntry
}

type fastLogEntry struct {
	fact    string
	repeats int
}

// fastLogChanged calls emit when kind's fact for (model, role, session)
// differs from the last one logged (emit gets the fact and a note of the
// identical requests in between), and only counts it otherwise.
func fastLogChanged(ctx context.Context, kind, model, fact string, emit func(fact, repeats string)) {
	key := kind + "|" + model + "|" + codexFastRoleName(ctx) + "|" + promptCacheSessionID(ctx, "")
	fastLog.Lock()
	if fastLog.last == nil || len(fastLog.last) > 1024 {
		fastLog.last = map[string]*fastLogEntry{}
	}
	e := fastLog.last[key]
	if e != nil && e.fact == fact {
		e.repeats++
		fastLog.Unlock()
		return
	}
	repeats := ""
	if e != nil && e.repeats > 0 {
		repeats = fmt.Sprintf(" (changed; the previous state held for %d more request(s))", e.repeats)
	}
	fastLog.last[key] = &fastLogEntry{fact: fact}
	fastLog.Unlock()
	emit(fact, repeats)
}

// logCodexFastServed records the tier the backend reports in the finished
// response (response.service_tier; "" = not reported) for a fast request.
func logCodexFastServed(ctx context.Context, model, served string) {
	if served == "" {
		served = "(not reported)"
	}
	fastLogChanged(ctx, "served", model, served, func(fact, repeats string) {
		log.Printf("codex fast mode: response service_tier=%s model=%s role=%s%s", fact, model, codexFastRoleName(ctx), repeats)
	})
}

func codexFastRoleName(ctx context.Context) string {
	if role := CodexFastRole(ctx); role != "" {
		return role
	}
	return "main"
}
