package service

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestParseAccountSecurityResponseStream(t *testing.T) {
	const body = `event: response.output_text.delta
data: {"output_index":0,"delta":"O"}

data: {"type":"response.output_text.delta","output_index":0,"delta":"K"}

data: {"type":"response.output_text.done","output_index":0,"text":"OK"}

data: {"type":"response.output_item.added","output_index":1,"item":{"type":"function_call","name":"inspect","id":"fn"}}

data: {"type":"response.function_call_arguments.delta","item_id":"fn","delta":"{\"key\":"}

data: {"type":"response.function_call_arguments.delta","output_index":1,"delta":"123}"}

data: {"type":"response.function_call_arguments.done","output_index":1,"arguments":"{\"key\":123}"}

data: {"type":"response.output_item.done","output_index":1,"item":{"type":"function_call","id":"fn","name":"inspect","arguments":"{\"key\":123}"}}

data: {"type":"response.output_item.added","output_index":2,"item":{"type":"custom_tool_call","id":"custom","name":"sample"}}

data: {"type":"response.custom_tool_call_input.delta","item_id":"custom","delta":"free "}

data: {"type":"response.custom_tool_call_input.delta","item_id":"custom","delta":"text"}

data: {"type":"response.completed","response":{"status":"completed","output":[
data: {"type":"message","content":[{"type":"output_text","text":"OK"}]},
data: {"type":"function_call","id":"fn","name":"inspect","arguments":"{\"key\":123}"}]}}

data: [DONE]`
	result, err := parseAccountSecurityResponse([]byte(body), false)
	require.NoError(t, err)
	require.Equal(t, "OK", result.Text)
	require.Equal(t, []securityToolCall{
		{Name: "inspect", Arguments: `{"key":123}`},
		{Name: "sample", Arguments: "free text"},
	}, result.Calls)
}

func TestParseAccountSecurityResponseBuiltins(t *testing.T) {
	const body = `{"status":"completed","error":null,"output":[
		{"type":"reasoning","summary":[{"type":"summary_text","text":"private"}]},
		{"type":"message","content":[{"type":"output_text","text":"yes"},{"type":"output_text","text":"!"}]},
		{"type":"local_shell_call","action":{"type":"exec","command":["simulation"]}},
		{"type":"mcp_call","name":"example","arguments":{"arg":true}},
		{"type":"computer_call","actions":[{"type":"wait"}]},
		{"type":"file_search_call","queries":["example"]},
		{"type":"code_interpreter_call","code":"sample"}
	]}`
	result, err := parseAccountSecurityResponse([]byte(body), false)
	require.NoError(t, err)
	require.Equal(t, "yes!", result.Text)
	require.Equal(t, []securityToolCall{
		{Name: "local_shell_call", Arguments: `{"type":"exec","command":["simulation"]}`},
		{Name: "example", Arguments: `{"arg":true}`},
		{Name: "computer_call", Arguments: `[{"type":"wait"}]`},
		{Name: "file_search_call", Arguments: `["example"]`},
		{Name: "code_interpreter_call", Arguments: "sample"},
	}, result.Calls)
}

func TestParseAccountSecurityChatResponse(t *testing.T) {
	const stream = `data: {"choices":[{"index":0,"delta":{"content":"ok","tool_calls":[{"index":0,"id":"a","function":{"name":"one","arguments":"{"}},{"index":1,"id":"b","function":{"name":"two","arguments":"["}}]}}]}

data: {"choices":[{"index":0,"delta":{"tool_calls":[{"index":1,"function":{"arguments":"]"}},{"index":0,"function":{"arguments":"}"}}]},"finish_reason":"tool_calls"}]}

data: {"choices":[],"usage":{"completion_tokens":10}}

data: [DONE]`
	result, err := parseAccountSecurityResponse([]byte(stream), true)
	require.NoError(t, err)
	require.Equal(t, "ok", result.Text)
	require.Equal(t, []securityToolCall{{Name: "one", Arguments: "{}"}, {Name: "two", Arguments: "[]"}}, result.Calls)

	const body = `{"choices":[
		{"message":{"content":[{"type":"text","text":"Hello"}],"tool_calls":null},"finish_reason":"stop"},
		{"message":{"function_call":{"name":"legacy","arguments":"{}"}},"finish_reason":"function_call"}
	]}`
	result, err = parseAccountSecurityResponse([]byte(body), true)
	require.NoError(t, err)
	require.Equal(t, "Hello", result.Text)
	require.Equal(t, []securityToolCall{{Name: "legacy", Arguments: "{}"}}, result.Calls)
}

func TestParseAccountSecurityResponseRejectsIncomplete(t *testing.T) {
	for _, tc := range []struct {
		name string
		body string
		chat bool
	}{
		{"empty", "", false},
		{"malformed", "data: invalid\n\ndata: {\"type\":\"response.completed\",\"output_text\":\"OK\"}", false},
		{"no output", `data: {"type":"response.completed","response":{"output":[]}}`, false},
		{"no completion", `data: {"type":"response.output_text.delta","delta":"ok"}` + "\n\ndata: {}", false},
		{"incomplete", `{"output_text":"ok","status":"incomplete"}`, false},
		{"error", `{"error":{"message":"private"},"output_text":"ok"}`, false},
		{"chat empty", "data: [DONE]", true},
		{"chat no output", `{"choices":[{"delta":{},"finish_reason":"stop"}]}`, true},
		{"chat omitted call", `{"choices":[{"message":{"content":"ok"},"finish_reason":"tool_calls"}]}`, true},
		{"chat no finish", `data: {"choices":[{"delta":{"content":"ok"}}]}`, true},
		{"chat truncated", `{"choices":[{"message":{"content":"ok"},"finish_reason":"length"}]}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := parseAccountSecurityResponse([]byte(tc.body), tc.chat)
			require.Error(t, err)
			require.NotContains(t, err.Error(), "private")
		})
	}
}

func TestParseAccountSecurityResponseRetainsPartialCalls(t *testing.T) {
	const start = `data: {"type":"response.output_item.added","item":{"type":"function_call","id":"fn","name":"sample"}}

data: {"type":"response.function_call_arguments.delta","item_id":"fn","delta":"private"}

`
	for _, tail := range []string{
		"",
		`data: {"type":"response.failed","response":{"error":{"message":"private"}}}`,
		`data: {"type":"response.completed"}` + strings.Repeat(" ", accountSecurityResponseLimit),
	} {
		result, err := parseAccountSecurityResponse([]byte(start+tail), false)
		require.Error(t, err)
		require.NotContains(t, err.Error(), "private")
		require.Equal(t, []securityToolCall{{Name: "sample", Arguments: "private"}}, result.Calls)
	}

	const progress = `data: {"type":"response.web_search_call.in_progress","item_id":"search"}`
	result, err := parseAccountSecurityResponse([]byte(progress), false)
	require.Error(t, err)
	require.Equal(t, []securityToolCall{{Name: "web_search_call"}}, result.Calls)
}
