package plugin

import (
	"net/http"
	"strings"
	"testing"

	"cpa-key-billing/internal/billing"
)

func contextLimitApp(t *testing.T, limit int64) *App {
	t.Helper()
	app := newConfiguredApp(t)
	if _, errSync := app.store.SyncKeys([]string{testAPIKey}, false); errSync != nil {
		t.Fatalf("SyncKeys error = %v", errSync)
	}
	if errSet := app.store.SetContextLimit(flowScope(), limit); errSet != nil {
		t.Fatalf("SetContextLimit error = %v", errSet)
	}
	return app
}

func publishOpenAIUsage(t *testing.T, app *App, inputTokens int64) {
	t.Helper()
	publishUsageRecord(t, app, UsageRecord{
		Provider:     "openai",
		ExecutorType: "OpenAICompatExecutor",
		Model:        flowModel,
		Alias:        flowModel,
		APIKey:       testAPIKey,
		Generate:     true,
		RequestedAt:  app.store.Now(),
		Detail: UsageDetail{
			InputTokens:  inputTokens,
			OutputTokens: 10,
			TotalTokens:  inputTokens + 10,
		},
	})
}

func TestUsageOverContextLimitBlocksFollowingRequests(t *testing.T) {
	app := contextLimitApp(t, 1000)

	admit(t, app, "openai", "/v1/chat/completions")
	// Exactly at the limit is allowed.
	publishOpenAIUsage(t, app, 1000)
	if state := app.store.ContextBlockState(flowScope()); state.Blocked {
		t.Fatalf("request at the limit blocked the key: %+v", state)
	}

	publishOpenAIUsage(t, app, 1500)
	state := app.store.ContextBlockState(flowScope())
	if !state.Blocked || state.Limit != 1000 || state.Used != 1500 {
		t.Fatalf("context block state = %+v, want the first over-limit report", state)
	}
	views := app.store.KeyViews()
	if len(views) != 1 || views[0].ContextBlockedAt.IsZero() || views[0].ContextBlockedTokens != 1500 {
		t.Fatalf("key views = %+v", views)
	}

	raw, errHandle := app.HandleMethod(MethodRequestInterceptBefore, mustMarshal(t, RequestInterceptRequest{
		RequestID: "blocked-request", TraceID: "blocked-request", SourceFormat: "openai",
		Model: flowModel, RequestedModel: flowModel,
		Metadata: map[string]any{MetadataCallerScope: flowScope(), MetadataRequestPath: "/v1/chat/completions"},
	}))
	if errHandle != nil {
		t.Fatalf("request.intercept_before error = %v", errHandle)
	}
	var blocked RequestInterceptResponse
	decodeResult(t, raw, &blocked)
	if !blocked.Terminate || blocked.StatusCode != http.StatusForbidden {
		t.Fatalf("blocked response = %+v", blocked)
	}
	if blocked.ResponseHeaders.Get("Retry-After") != "" {
		t.Fatalf("blocked response suggests a retry: %+v", blocked.ResponseHeaders)
	}
	if body := string(blocked.ResponseBody); !strings.Contains(body, "context_limit_exceeded") || !strings.Contains(body, "1500") {
		t.Fatalf("blocked body = %s", body)
	}

	if errReset := app.store.ResetContextBlock(flowScope()); errReset != nil {
		t.Fatalf("ResetContextBlock error = %v", errReset)
	}
	admit(t, app, "openai", "/v1/chat/completions")
}

func TestContextLimitSkipsPluginHelperCalls(t *testing.T) {
	app := contextLimitApp(t, 1000)
	publishOpenAIUsage(t, app, 2000)

	raw, errHandle := app.HandleMethod(MethodRequestInterceptBefore, mustMarshal(t, RequestInterceptRequest{
		RequestID: "helper-request", TraceID: "helper-request", SourceFormat: "openai",
		Model: flowModel, RequestedModel: flowModel,
		Metadata: map[string]any{
			MetadataCallerScope: flowScope(),
			MetadataSource:      SourcePluginHostModelCallback,
		},
	}))
	if errHandle != nil {
		t.Fatalf("request.intercept_before error = %v", errHandle)
	}
	var response RequestInterceptResponse
	decodeResult(t, raw, &response)
	if response.Terminate {
		t.Fatalf("nested plugin helper was refused: %s", response.ResponseBody)
	}
}

func TestContextLimitUnsetNeverBlocks(t *testing.T) {
	app := newConfiguredApp(t)
	if _, errSync := app.store.SyncKeys([]string{testAPIKey}, false); errSync != nil {
		t.Fatalf("SyncKeys error = %v", errSync)
	}
	publishOpenAIUsage(t, app, billing.MaxContextLimit)
	if state := app.store.ContextBlockState(flowScope()); state.Blocked {
		t.Fatalf("key without a limit was blocked: %+v", state)
	}
	admit(t, app, "openai", "/v1/chat/completions")
}

func TestUsageContextInputTokensCountsCachedPrompt(t *testing.T) {
	detail := UsageDetail{InputTokens: 900, CacheReadTokens: 100, CacheCreationTokens: 50, OutputTokens: 10, TotalTokens: 1060}
	breakdown := semanticBreakdown(detail, tokenSemanticsIndependent)
	if got := usageContextInputTokens(UsageRecord{Detail: detail}, breakdown); got != 1050 {
		t.Fatalf("input tokens = %d, want 1050 (uncached + cache read + cache write)", got)
	}
	// Accounting the plugin cannot classify falls back to the raw input count.
	if got := usageContextInputTokens(UsageRecord{Detail: detail}, unclassifiedBreakdown(detail.TotalTokens)); got != 900 {
		t.Fatalf("fallback input tokens = %d, want 900", got)
	}
	if got := usageContextInputTokens(UsageRecord{}, billing.TokenBreakdown{}); got != 0 {
		t.Fatalf("empty record input tokens = %d, want 0", got)
	}
}

func TestContextLimitBlockedResponseMatchesClientFormat(t *testing.T) {
	block := billing.ContextBlock{Blocked: true, Limit: 1000, Used: 1500}
	response := contextLimitBlockedResponse("openai", block)
	if !response.Terminate || response.StatusCode != http.StatusForbidden {
		t.Fatalf("response = %+v", response)
	}
	if response.ResponseHeaders.Get("Retry-After") != "" {
		t.Fatalf("response suggests a retry: %+v", response.ResponseHeaders)
	}
	if body := string(response.ResponseBody); !strings.Contains(body, "context_limit_exceeded") || !strings.Contains(body, "1500") {
		t.Fatalf("openai body = %s", body)
	}
	anthropic := contextLimitBlockedResponse("claude", block)
	if body := string(anthropic.ResponseBody); !strings.Contains(body, `"type":"error"`) {
		t.Fatalf("anthropic body = %s", body)
	}
}
