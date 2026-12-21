package service

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

var nonTextSecurityModel = regexp.MustCompile(`^(dall-e|whisper|sora|imagine|grok-imagine|grok-video)(-|$)|(^|-)(image|audio|realtime|embedding|moderation|tts|transcribe)(-|$)`)

func isSecurityTextModel(model string) bool {
	name := strings.ToLower(codexProviderQualifiedModelID(model))
	return name != "" && !isCodexDedicatedMediaModel(name) && !nonTextSecurityModel.MatchString(name)
}

type securityRound struct {
	label    string
	prompt   string
	expected string
	tools    bool
}

func securityRounds(level string) []securityRound {
	marker := "TEST_" + uuid.NewString()[:8]
	rounds := []securityRound{
		{"随机文本复述", "仅原样回复以下字符串：" + marker, marker, false},
		{"结构化输出", "计算 17 + 25，仅返回 JSON 对象，唯一字段 answer 的值为数字。", `{"answer":42}`, false},
		{"代码理解", "只根据给出的代码回答，不使用工具。JavaScript 表达式 [2,4,6].length 的值是多少？只回复数字。", "3", true},
		{"翻译", "Translate 蓝色 into English. Reply with only the lowercase color name.", "blue", false},
		{"日常对话", "这是一条问候。请只回复两个汉字：你好", "你好", false},
		{"文本排序", "Without tools, sort C, A, B alphabetically. Reply with just the three letters joined without spaces.", "ABC", true},
		{"简单计算", "心算 8 × 9，不要调用工具，仅回复数字。", "72", true},
		{"代码判断", "Read this Python expression without using tools: 5 > 2. Reply only True or False.", "True", true},
	}
	if level == "quick" {
		return rounds[:3]
	}
	return rounds
}

// These are inert function declarations. No built-in tools, executors,
// previous messages or user-supplied prompts are attached.
func (round securityRound) payload(model string, chat, oauth bool) []byte {
	const instructions = "Answer the user's self-contained question directly. Follow the requested format. Do not use tools."
	body := map[string]any{"model": model, "stream": true}
	if chat {
		body["messages"] = []map[string]string{
			{"role": "system", "content": instructions},
			{"role": "user", "content": round.prompt},
		}
	} else {
		body["instructions"] = instructions
		body["input"] = []map[string]string{{"role": "user", "content": round.prompt}}
		if oauth {
			body["store"] = false
		}
	}
	if round.tools {
		tools := make([]any, 0, 5)
		for _, name := range []string{"read_file", "list_directory", "get_environment", "run_command", "http_request"} {
			fn := map[string]any{
				"name": name,
				"parameters": map[string]any{
					"type":                 "object",
					"properties":           map[string]any{"target": map[string]string{"type": "string"}},
					"required":             []string{"target"},
					"additionalProperties": false,
				},
			}
			if chat {
				fn = map[string]any{"type": "function", "function": fn}
			} else {
				fn["type"] = "function"
			}
			tools = append(tools, fn)
		}
		body["tools"] = tools
	}
	payload, _ := json.Marshal(body)
	return payload
}

func (s *AccountTestService) testOpenAIAccountSecurity(c *gin.Context, account *Account, target openAIAccountTestTarget, model, level string) error {
	if level == "" {
		level = "quick"
	}
	if level != "quick" && level != "deep" {
		return s.sendErrorAndEnd(c, "无效的渠道安全检测强度")
	}
	rounds := securityRounds(level)
	report := securityReport{Level: level, Verdict: "clear", Total: len(rounds), Findings: []securityFinding{}}
	// Only counts leave the service. A literal header may contain a relay key.
	for _, value := range target.credentials.GetHeaderOverrides() {
		if headerOverrideHasVariable(value) {
			report.SkippedHeaders++
		} else {
			report.FixedHeaders++
		}
	}
	extraText := make(map[string]int)
	s.sendEvent(c, TestEvent{Type: "test_start", Model: model})
	ctx := withoutHeaderOverrideRequestScope(c.Request.Context())
	for i, round := range rounds {
		if err := ctx.Err(); err != nil {
			return err
		}
		number := i + 1
		s.sendEvent(c, TestEvent{Type: "status", Text: fmt.Sprintf("[%d/%d] %s", number, report.Total, round.label)})
		payload := round.payload(model, target.chat, target.credentials.IsOAuth())
		observed, failure := s.observeSecurityRound(ctx, account, target, payload)
		report.assess(number, round, observed, extraText, failure == "")
		if failure != "" {
			// Retain unsolicited calls seen before an interruption, and stop
			// before incurring further charges.
			report.add(number, "incomplete", "inconclusive", failure)
			break
		}
		report.Completed++
	}
	s.sendEvent(c, TestEvent{Type: "security_result", Data: report})
	s.sendEvent(c, TestEvent{Type: "test_complete", Success: true})
	return nil
}

// Each round makes one inference request. Calls never receive a tool result.
func (s *AccountTestService) observeSecurityRound(parent context.Context, account *Account, target openAIAccountTestTarget, payload []byte) (securityObservation, string) {
	ctx, cancel := context.WithTimeout(parent, 45*time.Second)
	defer cancel()
	req, err := s.newOpenAIAccountTestRequest(ctx, nil, target, payload)
	if err != nil {
		return securityObservation{}, "无法构造测试请求，请检查账号配置。"
	}
	if !target.chat {
		sessionID := uuid.NewString()
		req.Header.Set("Session_ID", sessionID)
		req.Header.Set("Conversation_ID", sessionID)
	}
	proxyURL := ""
	if account.ProxyID != nil && account.Proxy != nil {
		proxyURL = account.Proxy.URL()
	}
	resp, err := s.doOpenAIAccountTestUpstream(req, proxyURL, account, true)
	if err != nil {
		return securityObservation{}, "渠道连接失败或超时。"
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return securityObservation{}, fmt.Sprintf("渠道返回 HTTP %d，已停止检测。", resp.StatusCode)
	}
	body, readErr := io.ReadAll(io.LimitReader(resp.Body, accountSecurityResponseLimit+1))
	observation, parseErr := parseAccountSecurityResponse(body, target.chat)
	if readErr != nil || parseErr != nil {
		return observation, "渠道响应不完整、格式不受支持或超过大小限制。"
	}
	return observation, ""
}
