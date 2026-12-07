//go:build unit

package service

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/xai"
	coderws "github.com/coder/websocket"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestOpenAIWSHTTPBridgeContinuityPreservesAssistantHistoryWithinBudget(t *testing.T) {
	for _, overflow := range []bool{false, true} {
		t.Run(fmt.Sprintf("overflow=%v", overflow), func(t *testing.T) {
			connectionHistory := &ResponsesWSBridgeHistory{}
			reserved := 0
			if overflow {
				// The first user input fits, but retaining the assistant output
				// must exhaust the remaining budget without truncating history.
				reserved = ResponsesWSBridgeHistoryLimit - 512
				require.True(t, connectionHistory.TryReserve(reserved))
				t.Cleanup(func() { connectionHistory.Release(reserved) })
			}
			processBytes := sharedResponsesWSBridgeHistory.bytes.Load()
			assistantText := "Keep this decision for the next turn: " + strings.Repeat("a", 2048)
			firstResponse := fmt.Sprintf(
				"data: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_first\",\"output\":[{\"type\":\"message\",\"id\":\"assistant_first\",\"role\":\"assistant\",\"content\":[{\"type\":\"output_text\",\"text\":%q}]}]}}\n\n",
				assistantText,
			)
			upstream := &httpUpstreamRecorder{responses: []*http.Response{
				bridgeHistoryTestResponse(http.StatusOK, firstResponse),
				bridgeHistoryTestResponse(http.StatusOK, bridgeHistoryTestCompleted("resp_second")),
			}}
			svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}
			account := &Account{
				ID: 75, Platform: PlatformGrok, Type: AccountTypeOAuth,
				Credentials: map[string]any{"base_url": xai.DefaultCLIBaseURL},
			}

			done := make(chan error, 1)
			wsServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				conn, err := coderws.Accept(w, r, nil)
				if err != nil {
					done <- err
					return
				}
				defer func() { _ = conn.CloseNow() }()
				_, firstMessage, err := conn.Read(r.Context())
				if err != nil {
					done <- err
					return
				}
				ctx := context.WithValue(r.Context(), openAIContinuityKey{}, &openAIContinuityState{enabled: true})
				ginCtx, _ := gin.CreateTestContext(httptest.NewRecorder())
				ginCtx.Request = r.WithContext(ctx)
				err = svc.ProxyResponsesWebSocketFromClient(ctx, ginCtx, conn, account, "access-token", firstMessage,
					&OpenAIWSIngressHooks{BridgeHistory: connectionHistory})
				var closeErr *OpenAIWSClientCloseError
				if errors.As(err, &closeErr) {
					_ = conn.Close(closeErr.StatusCode(), closeErr.Reason())
				}
				done <- err
			}))
			defer wsServer.Close()

			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			client, _, err := coderws.Dial(ctx, "ws"+strings.TrimPrefix(wsServer.URL, "http"), nil)
			require.NoError(t, err)
			defer func() { _ = client.CloseNow() }()
			require.NoError(t, client.Write(ctx, coderws.MessageText,
				[]byte(`{"type":"response.create","model":"grok","input":[{"type":"message","role":"user","content":"first question"}]}`)))
			_, frame, err := client.Read(ctx)
			require.NoError(t, err)
			require.Equal(t, "resp_first", gjson.GetBytes(frame, "response.id").String())
			require.NoError(t, client.Write(ctx, coderws.MessageText,
				[]byte(`{"type":"response.create","model":"grok","previous_response_id":"resp_first","input":[{"type":"message","role":"user","content":"next question"}]}`)))

			_, frame, err = client.Read(ctx)
			if overflow {
				require.Equal(t, coderws.StatusTryAgainLater, coderws.CloseStatus(err))
			} else {
				require.NoError(t, err)
				require.Equal(t, "resp_second", gjson.GetBytes(frame, "response.id").String())
				require.NoError(t, client.Close(coderws.StatusNormalClosure, "done"))
			}

			var runErr error
			select {
			case runErr = <-done:
			case <-ctx.Done():
				t.Fatal("timed out waiting for continuity bridge to finish")
			}
			if overflow {
				require.ErrorIs(t, runErr, ErrResponsesWSBridgeHistoryLimit)
				require.Len(t, upstream.requests, 1, "do not send a continuation after losing assistant history")
			} else {
				require.NoError(t, runErr)
				require.Len(t, upstream.requests, 2)
				items := gjson.GetBytes(upstream.bodies[1], "input").Array()
				require.Len(t, items, 3, "replay must retain the original user input, assistant output and new input")
				require.Equal(t, "user", items[0].Get("role").String())
				require.Equal(t, "first question", items[0].Get("content").String())
				require.Equal(t, "assistant", items[1].Get("role").String())
				// Grok normalizes an assistant output without a status into a
				// text message before forwarding. Assert the exact full text in
				// that upstream representation, not the collected output shape.
				require.Equal(t, gjson.String, items[1].Get("content").Type)
				require.Equal(t, assistantText, items[1].Get("content").String())
				require.Equal(t, "user", items[2].Get("role").String())
				require.Equal(t, "next question", items[2].Get("content").String())
				require.False(t, gjson.GetBytes(upstream.bodies[1], "previous_response_id").Exists())
			}
			require.Equal(t, reserved, connectionHistory.bytes, "all bridge-owned history reservations must be released")
			require.Equal(t, processBytes, sharedResponsesWSBridgeHistory.bytes.Load())
		})
	}
}
