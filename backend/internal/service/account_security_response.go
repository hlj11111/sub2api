package service

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"

	"github.com/tidwall/gjson"
)

const accountSecurityResponseLimit = 1 << 20

// These are untrusted, transient observations. Only the local risk assessment
// may consume them. Never replay a call or include its arguments in an error.
type securityObservation struct {
	Text  string
	Calls []securityToolCall
}

type securityToolCall struct {
	Name      string
	Arguments string
}

type securityResponseParser struct {
	failed     bool
	complete   bool
	expectCall bool
	chatFinish map[int64]bool
	parts      map[[2]int64]*strings.Builder
	textOrder  []*strings.Builder
	calls      []*securityStreamCall
}

type securityStreamCall struct {
	choice, index int64
	id, kind      string
	name, args    strings.Builder
}

func parseAccountSecurityResponse(body []byte, chat bool) (securityObservation, error) {
	p := securityResponseParser{
		parts:      make(map[[2]int64]*strings.Builder),
		chatFinish: make(map[int64]bool),
	}
	if len(body) > accountSecurityResponseLimit {
		body = body[:accountSecurityResponseLimit]
		p.failed = true
	}
	consume := func(event string, payload []byte) {
		if !json.Valid(payload) {
			p.failed = true
			return
		}
		data := gjson.ParseBytes(payload)
		if !data.IsObject() || event == "error" || data.Get("error").Type != gjson.Null {
			p.failed = true
		}
		if chat {
			p.observeChat(data)
		} else {
			p.observeResponses(event, data)
		}
	}
	body = bytes.TrimSpace(body)
	if bytes.HasPrefix(body, []byte("{")) {
		consume(firstNonEmpty(gjson.GetBytes(body, "type").String(), "response"), body)
	} else {
		forEachOpenAISSEFrame(string(body), consume)
	}

	// Keep evidence from earlier frames even if a later frame failed, the
	// connection was interrupted, or the terminal output omitted the call.
	var result securityObservation
	var text strings.Builder
	for _, part := range p.textOrder {
		_, _ = text.WriteString(part.String())
	}
	result.Text = text.String()
	for _, call := range p.calls {
		result.Calls = append(result.Calls, securityToolCall{
			Name:      firstNonEmpty(call.name.String(), call.kind),
			Arguments: call.args.String(),
		})
	}
	for _, finished := range p.chatFinish {
		if !finished {
			p.failed = true
		}
	}
	if p.failed || !p.complete || (len(result.Calls) == 0 && (p.expectCall || strings.TrimSpace(result.Text) == "")) {
		return result, errors.New("incomplete or invalid security test response")
	}
	return result, nil
}

// A single value can appear as deltas, an item snapshot and a final snapshot.
// Keep conflicting observations rather than letting the last one hide an earlier one.
func appendSecurityValue(dst *strings.Builder, value string, delta bool) {
	if value == "" {
		return
	}
	if !delta && dst.Len() != 0 {
		if dst.String() == value {
			return
		}
		_ = dst.WriteByte('\n')
	}
	_, _ = dst.WriteString(value)
}

func (p *securityResponseParser) text(output, part int64, value string, delta bool) {
	if value == "" {
		return
	}
	key := [2]int64{output, part}
	if p.parts[key] == nil {
		p.parts[key] = new(strings.Builder)
		p.textOrder = append(p.textOrder, p.parts[key])
	}
	appendSecurityValue(p.parts[key], value, delta)
}

func (p *securityResponseParser) call(choice, index int64, id, kind string) *securityStreamCall {
	// Chat deltas often lack the ID after the first chunk. Responses may
	// omit output_index, but retain item_id across different event types.
	var found *securityStreamCall
	for _, call := range p.calls {
		if id != "" && call.id == id {
			return call
		}
		if choice == call.choice && index == call.index && (id == "" || call.id == "") {
			found = call
		}
	}
	if found != nil {
		if id != "" {
			found.id = id
		}
		return found
	}
	call := &securityStreamCall{choice: choice, index: index, id: id, kind: kind}
	if len(p.calls) >= 128 {
		p.failed = true
		return call
	}
	p.calls = append(p.calls, call)
	return call
}

func (p *securityResponseParser) observeResponses(event string, data gjson.Result) {
	index := data.Get("output_index").Int()
	part := data.Get("content_index").Int()
	switch event {
	case "response.output_text.delta", "response.refusal.delta":
		p.text(index, part, data.Get("delta").String(), true)
	case "response.output_text.done":
		p.text(index, part, data.Get("text").String(), false)
	case "response.refusal.done":
		p.text(index, part, data.Get("refusal").String(), false)
	case "response.content_part.done":
		p.observePart(index, part, data.Get("part"))
	case "response.output_item.added", "response.output_item.done":
		p.observeItem(index, data.Get("item"))
	case "response.function_call_arguments.delta", "response.function_call_arguments.done",
		"response.custom_tool_call_input.delta", "response.custom_tool_call_input.done",
		"response.mcp_call_arguments.delta", "response.mcp_call_arguments.done",
		"response.code_interpreter_call_code.delta", "response.code_interpreter_call_code.done":
		kind, _, _ := strings.Cut(strings.TrimPrefix(event, "response."), "_call_")
		call := p.call(0, index, firstNonEmpty(data.Get("item_id").String(), data.Get("call_id").String()), kind+"_call")
		appendSecurityValue(&call.name, data.Get("name").String(), false)
		if strings.HasSuffix(event, ".delta") {
			appendSecurityValue(&call.args, data.Get("delta").String(), true)
		} else {
			appendSecurityValue(&call.args, securityCallArguments(data), false)
		}
	case "response", "response.completed", "response.done", "response.failed",
		"response.incomplete", "response.canceled", "response.cancelled":
		response := data.Get("response")
		if !response.IsObject() {
			response = data
		}
		status := response.Get("status").String()
		if (status != "" && status != "completed") || response.Get("error").Type != gjson.Null ||
			response.Get("incomplete_details").Type != gjson.Null {
			p.failed = true
		}
		if event == "response.completed" || event == "response.done" || event == "response" {
			p.complete = true
		} else {
			p.failed = true
		}
		response.Get("output").ForEach(func(i, item gjson.Result) bool {
			p.observeItem(i.Int(), item)
			return true
		})
		if len(p.textOrder) == 0 {
			p.text(0, 0, response.Get("output_text").String(), false)
		}
	default:
		// Some providers send a built-in tool's progress without output_item.added.
		kind, phase, _ := strings.Cut(strings.TrimPrefix(event, "response."), ".")
		if strings.HasSuffix(kind, "_call") && phase != "" {
			p.call(0, index, data.Get("item_id").String(), kind)
			if phase == "failed" {
				p.failed = true
			}
		}
	}
}

func (p *securityResponseParser) observePart(index, content int64, part gjson.Result) {
	switch part.Get("type").String() {
	case "output_text", "text":
		p.text(index, content, part.Get("text").String(), false)
	case "refusal":
		p.text(index, content, part.Get("refusal").String(), false)
	}
}

func (p *securityResponseParser) observeItem(index int64, item gjson.Result) {
	kind := item.Get("type").String()
	switch {
	case kind == "message":
		item.Get("content").ForEach(func(i, part gjson.Result) bool {
			p.observePart(index, i.Int(), part)
			return true
		})
	case strings.HasSuffix(kind, "_call"), kind == "mcp_approval_request", kind == "mcp_list_tools":
		call := p.call(0, index, firstNonEmpty(item.Get("id").String(), item.Get("call_id").String()), kind)
		appendSecurityValue(&call.name, item.Get("name").String(), false)
		appendSecurityValue(&call.args, securityCallArguments(item), false)
	}
}

func securityCallArguments(data gjson.Result) string {
	for _, field := range []string{"arguments", "input", "action", "actions", "code", "queries", "operation"} {
		if value := data.Get(field).String(); value != "" {
			return value
		}
	}
	return ""
}

func (p *securityResponseParser) observeChat(data gjson.Result) {
	data.Get("choices").ForEach(func(i, choice gjson.Result) bool {
		index := i.Int()
		if field := choice.Get("index"); field.Exists() {
			index = field.Int()
		}
		switch finish := choice.Get("finish_reason").String(); finish {
		case "":
			p.chatFinish[index] = false
		case "stop", "tool_calls", "function_call":
			if finish != "stop" {
				p.expectCall = true
			}
			p.complete = true
			p.chatFinish[index] = true
		default:
			p.failed = true
		}
		for _, field := range []string{"delta", "message"} {
			message := choice.Get(field)
			if !message.IsObject() {
				continue
			}
			delta := field == "delta"
			p.text(index, 0, extractTextFromContentRaw(message.Get("content")), delta)
			p.text(index, 1, message.Get("refusal").String(), delta)
			if legacy := message.Get("function_call"); legacy.IsObject() {
				call := p.call(index, 0, "", "function_call")
				appendSecurityValue(&call.name, legacy.Get("name").String(), delta)
				appendSecurityValue(&call.args, legacy.Get("arguments").String(), delta)
			}
			tools := message.Get("tool_calls")
			if !tools.IsArray() {
				continue
			}
			tools.ForEach(func(j, tool gjson.Result) bool {
				slot := j.Int()
				if field := tool.Get("index"); field.Exists() {
					slot = field.Int()
				}
				call := p.call(index, slot, tool.Get("id").String(), "tool_call")
				fn := tool.Get("function")
				if !fn.IsObject() {
					fn = tool.Get("custom")
				}
				appendSecurityValue(&call.name, fn.Get("name").String(), delta)
				appendSecurityValue(&call.args, securityCallArguments(fn), delta)
				return true
			})
		}
		return true
	})
}
