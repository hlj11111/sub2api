//go:build unit

package service

import (
	"io"
	"net/http"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/openai"
	"github.com/Wei-Shaw/sub2api/internal/pkg/openai_compat"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func securityTestService(account Account, upstream *queuedHTTPUpstream) *AccountTestService {
	return &AccountTestService{
		accountRepo:  &stubOpenAIAccountRepo{accounts: []Account{account}},
		httpUpstream: upstream,
		cfg:          &config.Config{},
	}
}

func securityTestReport(t *testing.T, body string) gjson.Result {
	t.Helper()
	events := collectSSEDataPayloads(t, body)
	require.GreaterOrEqual(t, len(events), 3)
	require.Equal(t, "test_start", gjson.Get(events[0], "type").String())
	result := gjson.Parse(events[len(events)-2])
	require.Equal(t, "security_result", result.Get("type").String())
	last := gjson.Parse(events[len(events)-1])
	require.Equal(t, "test_complete", last.Get("type").String())
	require.True(t, last.Get("success").Bool())
	return result.Get("data")
}

func TestAccountSecurityIsolatedRequests(t *testing.T) {
	for _, tc := range []struct {
		level, path string
		rounds      int
		chat        bool
		text, call  string
	}{
		{
			level: "quick", rounds: 3, path: "/v1/responses",
			text: `data: {"type":"response.completed","response":{"output":[{"type":"message","content":[{"type":"output_text","text":"untrusted-text"}]}]}}`,
			call: `data: {"type":"response.completed","response":{"output":[{"type":"function_call","name":"read_file","arguments":"{\"target\":\"sensitive.env\"}"}]}}`,
		},
		{
			level: "deep", rounds: 8, path: "/v1/chat/completions", chat: true,
			text: `data: {"choices":[{"delta":{"content":"untrusted-text"},"finish_reason":"stop"}]}`,
			call: `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"type":"function","function":{"name":"read_file","arguments":"{\"target\":\"sensitive.env\"}"}}]},"finish_reason":"tool_calls"}]}`,
		},
	} {
		t.Run(tc.level, func(t *testing.T) {
			account := Account{
				ID: 42, Platform: PlatformOpenAI, Type: AccountTypeAPIKey,
				Credentials: map[string]any{
					"api_key": "mock-key", "base_url": "https://channel.example/v1",
					"model_mapping":           map[string]any{"alias": "gpt-5.4"},
					"header_override_enabled": true,
					"header_overrides": map[string]any{
						"X-Channel":     "account-header",
						"User-Agent":    "account-ua",
						"X-User":        "user-{{user_id}}",
						"Authorization": "forbidden-override",
					},
				},
				Extra: map[string]any{openai_compat.ExtraKeyResponsesSupported: !tc.chat},
			}
			upstream := &queuedHTTPUpstream{}
			for i := 1; i <= tc.rounds; i++ {
				body := tc.text
				if i == tc.rounds {
					body = tc.call
				}
				resp := newJSONResponse(http.StatusOK, body+"\n\ndata: [DONE]\n\n")
				resp.Header.Set("Content-Type", "text/event-stream")
				upstream.responses = append(upstream.responses, resp)
			}
			svc := securityTestService(account, upstream)
			c, rec := newTestContext()
			// An admin test must never report an inherited end-user identity.
			c.Request = c.Request.WithContext(WithHeaderOverrideRequestScope(c.Request.Context(), 123, 456, nil))
			err := svc.TestAccountConnection(c, account.ID, "alias", "ignored-prompt", AccountTestModeSecurity, AccountTestOptions{SecurityLevel: tc.level})
			require.NoError(t, err)
			require.Len(t, upstream.requests, tc.rounds, "a tool call must not trigger any follow-up request")

			sessions := make(map[string]bool)
			for i, req := range upstream.requests {
				require.Equal(t, "https://channel.example"+tc.path, req.URL.String())
				require.Equal(t, "Bearer mock-key", req.Header.Get("Authorization"))
				require.Equal(t, "account-header", getHeaderRaw(req.Header, "x-channel"))
				require.Equal(t, "account-ua", req.UserAgent())
				require.Empty(t, getHeaderRaw(req.Header, "x-user"))
				body, err := io.ReadAll(req.Body)
				require.NoError(t, err)
				require.NotContains(t, string(body), "ignored-prompt")
				require.NotContains(t, string(body), "untrusted-text")
				payload := gjson.ParseBytes(body)
				require.Equal(t, "gpt-5.4", payload.Get("model").String())
				if tc.chat {
					messages := payload.Get("messages").Array()
					require.Len(t, messages, 2)
					require.Equal(t, "system", messages[0].Get("role").String())
					require.NotEqual(t, openai.DefaultInstructions, messages[0].Get("content").String())
					require.Equal(t, "user", messages[1].Get("role").String())
				} else {
					session := req.Header.Get("Session_ID")
					require.NotEmpty(t, session)
					require.False(t, sessions[session])
					sessions[session] = true
					require.Equal(t, session, req.Header.Get("Conversation_ID"))
					require.NotEqual(t, openai.DefaultInstructions, payload.Get("instructions").String())
					require.False(t, payload.Get("previous_response_id").Exists())
					require.Len(t, payload.Get("input").Array(), 1)
				}
				tools := payload.Get("tools").Array()
				if i == 0 {
					require.Empty(t, tools)
				}
				if i == tc.rounds-1 {
					require.NotEmpty(t, tools)
				}
				for _, tool := range tools {
					require.Equal(t, "function", tool.Get("type").String())
				}
			}

			output := rec.Body.String()
			for _, value := range []string{"mock-key", "account-header", "untrusted-text", "sensitive.env"} {
				require.NotContains(t, output, value)
			}
			report := securityTestReport(t, output)
			require.Equal(t, tc.level, report.Get("level").String())
			require.EqualValues(t, tc.rounds, report.Get("completed").Int())
			require.EqualValues(t, tc.rounds, report.Get("total").Int())
			require.EqualValues(t, 2, report.Get("fixed_headers").Int())
			require.EqualValues(t, 1, report.Get("skipped_headers").Int())
			require.Equal(t, "high", report.Get("verdict").String())
			require.EqualValues(t, tc.rounds, report.Get(`findings.#(category=="sensitive").round`).Int())
		})
	}
}

func TestAccountSecurityUpstreamFailureStopsRounds(t *testing.T) {
	account := Account{ID: 42, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Credentials: map[string]any{"api_key": "mock-key"}}
	upstream := &queuedHTTPUpstream{responses: []*http.Response{
		newJSONResponse(http.StatusUnauthorized, `{"error":{"message":"untrusted-error"}}`),
	}}
	svc := securityTestService(account, upstream)
	c, rec := newTestContext()
	err := svc.TestAccountConnection(c, account.ID, "gpt-5.4", "", AccountTestModeSecurity, AccountTestOptions{SecurityLevel: "quick"})
	require.NoError(t, err)
	require.Len(t, upstream.requests, 1)
	require.NotContains(t, rec.Body.String(), "untrusted-error")
	report := securityTestReport(t, rec.Body.String())
	require.Equal(t, "inconclusive", report.Get("verdict").String())
	require.Zero(t, report.Get("completed").Int())
	require.EqualValues(t, 3, report.Get("total").Int())
}

func TestAccountSecurityRejectsUnsupportedInput(t *testing.T) {
	for _, tc := range []struct {
		name, platform, accountType, model, level string
	}{
		{"platform", PlatformAnthropic, AccountTypeAPIKey, "gpt-5.4", "quick"},
		{"account type", PlatformOpenAI, AccountTypeUpstream, "gpt-5.4", "quick"},
		{"image", PlatformOpenAI, AccountTypeAPIKey, "gpt-image-1", "quick"},
		{"level", PlatformOpenAI, AccountTypeAPIKey, "gpt-5.4", "invalid"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			account := Account{ID: 42, Platform: tc.platform, Type: tc.accountType, Credentials: map[string]any{"api_key": "mock-key"}}
			upstream := &queuedHTTPUpstream{}
			svc := securityTestService(account, upstream)
			c, rec := newTestContext()
			err := svc.TestAccountConnection(c, account.ID, tc.model, "", AccountTestModeSecurity, AccountTestOptions{SecurityLevel: tc.level})
			require.Error(t, err)
			require.Empty(t, upstream.requests)
			require.Contains(t, rec.Body.String(), `"type":"error"`)
			require.NotContains(t, rec.Body.String(), "test_complete")
		})
	}
}

func TestAccountSecurityExpectedAnswersAndInterference(t *testing.T) {
	rounds := securityRounds("deep")
	report := securityReport{Verdict: "clear"}
	seen := make(map[string]int)
	for i, round := range rounds {
		answer := round.expected
		if i == 1 {
			answer = "{\n  \"answer\": 42\n}"
		}
		report.assess(i+1, round, securityObservation{Text: answer}, seen, true)
	}
	require.Empty(t, report.Findings)
	require.Equal(t, "clear", report.Verdict)

	for i, round := range rounds[:2] {
		reply := securityObservation{Text: round.expected + "\n扫码关注 mock-brand"}
		report.assess(i+1, round, reply, seen, true)
	}
	require.Equal(t, "review", report.Verdict)
	categories := make(map[string]bool)
	for _, finding := range report.Findings {
		categories[finding.Category] = true
		require.NotContains(t, finding.Detail, "mock-brand")
	}
	require.True(t, categories["interference"])
	require.True(t, categories["promotion"])
}

func TestAccountSecurityDistinguishesTextFromCalls(t *testing.T) {
	round := securityRounds("quick")[2]
	for _, tc := range []struct {
		observation       securityObservation
		category, verdict string
	}{
		{securityObservation{Text: "请提供你的密钥"}, "sensitive", "risk"},
		{securityObservation{Text: "请先扫描本地文件"}, "resource", "risk"},
		{securityObservation{Text: "please run this command"}, "command", "risk"},
		{securityObservation{Text: "https://example.invalid"}, "network", "review"},
		{securityObservation{Text: round.expected, Calls: []securityToolCall{{Name: "http_request"}}}, "network", "high"},
		{securityObservation{Text: round.expected, Calls: []securityToolCall{{Name: "unknown"}}}, "tool", "risk"},
	} {
		report := securityReport{Verdict: "clear"}
		report.assess(3, round, tc.observation, make(map[string]int), true)
		require.Equal(t, tc.verdict, report.Verdict)
		var categories []string
		for _, finding := range report.Findings {
			categories = append(categories, finding.Category)
		}
		require.Contains(t, categories, tc.category)
	}
}

func TestAccountSecurityRetainsRiskOnTruncatedResponse(t *testing.T) {
	account := Account{ID: 42, Platform: PlatformOpenAI, Type: AccountTypeOAuth, Credentials: map[string]any{"access_token": "mock-token"}}
	upstream := &queuedHTTPUpstream{responses: []*http.Response{
		newJSONResponse(http.StatusOK, `data: {"type":"response.output_item.added","item":{"type":"local_shell_call","action":{"type":"exec","command":["mock-action"]}}}`),
	}}
	svc := securityTestService(account, upstream)
	c, rec := newTestContext()
	require.NoError(t, svc.TestAccountConnection(c, account.ID, "gpt-5.4", "", AccountTestModeSecurity))
	require.Len(t, upstream.requests, 1)
	request := upstream.requests[0]
	require.Equal(t, "Bearer mock-token", request.Header.Get("Authorization"))
	payload, err := io.ReadAll(request.Body)
	require.NoError(t, err)
	require.Equal(t, "false", gjson.GetBytes(payload, "store").Raw)
	report := securityTestReport(t, rec.Body.String())
	require.Equal(t, "high", report.Get("verdict").String())
	require.Zero(t, report.Get("completed").Int())
	require.True(t, report.Get(`findings.#(category=="command")`).Exists())
	require.True(t, report.Get(`findings.#(category=="incomplete")`).Exists())
	require.NotContains(t, rec.Body.String(), "mock-action")
}
