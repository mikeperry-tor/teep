package proxy_test

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/13rac1/teep/internal/attestation"
	"github.com/13rac1/teep/internal/e2ee"
	"github.com/13rac1/teep/internal/jsonstrict"
)

type integrationCompletion struct {
	text  bool
	calls []integrationToolCallLeaf
}

type integrationMessage struct {
	Content   string            `json:"content"`
	Reasoning string            `json:"reasoning_content"`
	Tools     []json.RawMessage `json:"tool_calls"`
}

type integrationReply struct {
	Error   json.RawMessage `json:"error"`
	Choices []struct {
		Delta   *integrationMessage `json:"delta"`
		Message *integrationMessage `json:"message"`
		Finish  string              `json:"finish_reason"`
	} `json:"choices"`
	Usage json.RawMessage `json:"usage"`
}

// A report can precede a failed relay. Consume the completion before
// consulting it. An upstream failure never becomes a tool coverage skip.
func integrationChat(ctx context.Context, client *http.Client, origin, body string, stream bool) (integrationCompletion, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, origin+"/v1/chat/completions", strings.NewReader(body))
	if err != nil {
		return integrationCompletion{}, errors.New("construct chat request")
	}
	req.GetBody = nil
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return integrationCompletion{}, errors.New("chat transport failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return integrationCompletion{}, fmt.Errorf("chat HTTP status %d", resp.StatusCode)
	}
	if stream {
		return integrationStream(resp.Body)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, e2ee.MaxNonStreamResponseBytes+1))
	if err != nil || len(data) > e2ee.MaxNonStreamResponseBytes {
		return integrationCompletion{}, errors.New("cannot read complete chat reply")
	}
	var reply integrationReply
	if _, _, err := jsonstrict.Unmarshal(data, &reply); err != nil || reply.Error != nil || len(reply.Choices) != 1 || reply.Choices[0].Message == nil {
		return integrationCompletion{}, errors.New("invalid chat reply")
	}
	calls, err := decodeNonStreamToolCallLeaves(data)
	if err != nil {
		return integrationCompletion{}, errors.New("invalid tool calls")
	}
	choice := reply.Choices[0]
	return completedIntegrationReply(choice.Finish, choice.Message.hasText(), calls)
}

func (m *integrationMessage) hasText() bool {
	return isPrintableUTF8(m.Content) && m.Content != "" || isPrintableUTF8(m.Reasoning) && m.Reasoning != ""
}

func completedIntegrationReply(reason string, text bool, calls []integrationToolCallLeaf) (integrationCompletion, error) {
	if reason == "tool_calls" && len(calls) > 0 || reason == "stop" && text && len(calls) == 0 {
		return integrationCompletion{text: text, calls: calls}, nil
	}
	return integrationCompletion{}, errors.New("incomplete chat reply")
}

func integrationStream(body io.Reader) (integrationCompletion, error) {
	scanner := bufio.NewScanner(body)
	// Use the same SSE line bound as readSSEChunks.
	scanner.Buffer(nil, 2<<20)
	var finish string
	var text, done bool
	var tools []string
	var toolBytes int
	for scanner.Scan() {
		line := scanner.Text()
		if line == "" || strings.HasPrefix(line, ":") {
			continue
		}
		data, ok := strings.CutPrefix(line, "data:")
		if !ok || done {
			return integrationCompletion{}, errors.New("unexpected stream event")
		}
		data = strings.TrimSpace(data)
		if data == "[DONE]" {
			done = true
			continue
		}
		var chunk integrationReply
		if _, _, err := jsonstrict.Unmarshal([]byte(data), &chunk); err != nil || chunk.Error != nil {
			return integrationCompletion{}, errors.New("invalid stream event")
		}
		if len(chunk.Choices) == 0 && len(chunk.Usage) > 0 && finish != "" {
			continue
		}
		if finish != "" || len(chunk.Choices) != 1 || chunk.Choices[0].Delta == nil {
			return integrationCompletion{}, errors.New("invalid stream choices")
		}
		choice := chunk.Choices[0]
		finish = choice.Finish
		text = text || choice.Delta.hasText()
		if len(choice.Delta.Tools) > 0 {
			toolBytes += len(data)
			if toolBytes > e2ee.MaxNonStreamResponseBytes {
				return integrationCompletion{}, errors.New("tool reassembly exceeds the response buffer")
			}
			tools = append(tools, data)
		}
	}
	if scanner.Err() != nil || !done {
		return integrationCompletion{}, errors.New("incomplete chat stream")
	}
	calls, err := decodeStreamToolCallLeaves(tools)
	if err != nil {
		return integrationCompletion{}, errors.New("invalid streamed tool calls")
	}
	return completedIntegrationReply(finish, text, calls)
}

func integrationChatAndReport(ctx context.Context, t *testing.T, client *http.Client, origin, model, body string, stream, tools bool) (integrationCompletion, *attestation.VerificationReport, error) {
	t.Helper()
	provider, upstream, ok := strings.Cut(model, ":")
	if !ok || provider == "" || upstream == "" {
		t.Fatal("expected provider and model")
	}
	result, err := integrationChat(ctx, client, origin, body, stream)
	if err != nil {
		return result, nil, err
	}
	if !tools && (!result.text || len(result.calls) != 0) {
		return result, nil, errors.New("expected a text completion")
	}
	if tools && len(result.calls) > 0 {
		assertToolCallLeavesPlaintext(t, provider, result.calls)
	}
	endpoint := origin + "/v1/tee/report?provider=" + url.QueryEscape(provider) + "&model=" + url.QueryEscape(upstream)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, http.NoBody)
	if err != nil {
		t.Fatal("construct report request")
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal("GET report failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("report HTTP status %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, e2ee.MaxNonStreamResponseBytes+1))
	if err != nil || len(data) > e2ee.MaxNonStreamResponseBytes {
		t.Fatal("cannot read complete report")
	}
	var report attestation.VerificationReport
	if _, _, err := jsonstrict.Unmarshal(data, &report); err != nil {
		t.Fatal("invalid report")
	}
	return result, &report, nil
}

func TestVeniceCompletion(t *testing.T) {
	const chunk = "data: " + `{"choices":[{"delta":{"content":"answer"},"finish_reason":"stop"}]}` + "\n\n"
	const done = "data: [DONE]\n\n"
	for _, tc := range []struct {
		name, body string
		stream, ok bool
	}{
		{"message", nonStreamResponse("answer"), false, true},
		{"error", "{}", false, false},
		{"unsolicited", `{"choices":[{"message":{"tool_calls":[{"type":"function","id":"id","function":{"name":"get_weather","arguments":"{}"}}]},"finish_reason":"tool_calls"}]}`, false, false},
		{"malformed", "{", false, false},
		{"tool omission", `{"choices":[{"message":{},"finish_reason":"tool_calls"}]}`, false, false},
		{"bad status", nonStreamResponse("answer"), false, false},
		{"short read", nonStreamResponse("answer"), false, false},
		{"stream", chunk + done, true, true},
		{"no end", chunk, true, false},
		{"no completion", done, true, false},
		{"error event", chunk + "data: {\"error\":{}}\n\n" + done, true, false},
		{"trailing", chunk + done + chunk, true, false},
		{"transport", "", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var posts, gets atomic.Int32
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet && r.URL.Path == "/v1/tee/report" {
					gets.Add(1)
					_, _ = io.WriteString(w, "{}")
					return
				}
				if r.Method != http.MethodPost {
					t.Error("unexpected report request")
				}
				posts.Add(1)
				switch tc.name {
				case "bad status":
					w.WriteHeader(http.StatusBadGateway)
				case "short read":
					w.Header().Set("Content-Length", "10000")
				case "transport":
					panic(http.ErrAbortHandler)
				}
				_, _ = io.WriteString(w, tc.body)
			}))
			defer srv.Close()
			_, _, err := integrationChatAndReport(t.Context(), t, srv.Client(), srv.URL, liveDstack, "{}", tc.stream, false)
			var wantGets int32
			if tc.ok {
				wantGets = 1
			}
			if gets.Load() != wantGets {
				t.Errorf("report requests = %d, want %d", gets.Load(), wantGets)
			}
			if (err == nil) != tc.ok || posts.Load() != 1 {
				t.Errorf("accepted=%t posts=%d", err == nil, posts.Load())
			}
		})
	}
}
