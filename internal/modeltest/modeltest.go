// Package modeltest is a fake OpenAI-compatible model server for tests.
package modeltest

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// Request is what the model was asked.
type Request struct {
	System string
	// Conversation is every other message, one per line, as "role: text".
	Conversation string
	Stream       bool
	HTTP         *http.Request
}

// Reply is a text answer, or a call of a tool when Tool is set.
type Reply struct {
	Text string
	Tool string
	Args map[string]any
}

// Server is a running fake model.
type Server struct {
	URL      string
	mu       sync.Mutex
	requests []Request
}

// Requests returns what the model was asked so far.
func (s *Server) Requests() []Request {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Request(nil), s.requests...)
}

// New starts a fake model that answers with answer, also when asked to stream.
func New(t *testing.T, answer func(Request) Reply) *Server {
	t.Helper()
	s := &Server{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Stream   bool `json:"stream"`
			Messages []struct {
				Role    string `json:"role"`
				Content any    `json:"content"`
			} `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		req := Request{Stream: body.Stream, HTTP: r}
		for _, m := range body.Messages {
			text := fmt.Sprint(m.Content)
			if m.Role == "system" || m.Role == "developer" {
				req.System += text + "\n"
				continue
			}
			req.Conversation += m.Role + ": " + text + "\n"
		}
		s.mu.Lock()
		s.requests = append(s.requests, req)
		s.mu.Unlock()

		reply := answer(req)
		if body.Stream {
			writeStream(w, reply)
			return
		}
		message := map[string]any{"role": "assistant", "content": reply.Text}
		finish := "stop"
		if reply.Tool != "" {
			message["tool_calls"] = []any{toolCall(reply)}
			finish = "tool_calls"
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": "1", "object": "chat.completion", "model": "fake",
			"choices": []any{map[string]any{"index": 0, "message": message, "finish_reason": finish}},
			"usage":   map[string]any{"prompt_tokens": 1, "completion_tokens": 1, "total_tokens": 2},
		})
	}))
	t.Cleanup(srv.Close)
	s.URL = srv.URL
	return s
}

func toolCall(reply Reply) map[string]any {
	args, _ := json.Marshal(reply.Args)
	return map[string]any{"index": 0, "id": "call_1", "type": "function",
		"function": map[string]any{"name": reply.Tool, "arguments": string(args)}}
}

func writeStream(w http.ResponseWriter, reply Reply) {
	w.Header().Set("Content-Type", "text/event-stream")
	send := func(delta map[string]any, finish any) {
		data, _ := json.Marshal(map[string]any{"id": "1", "object": "chat.completion.chunk", "model": "fake",
			"choices": []any{map[string]any{"index": 0, "delta": delta, "finish_reason": finish}}})
		fmt.Fprintf(w, "data: %s\n\n", data)
	}
	if reply.Tool != "" {
		send(map[string]any{"role": "assistant", "tool_calls": []any{toolCall(reply)}}, nil)
		send(map[string]any{}, "tool_calls")
	} else {
		for _, word := range strings.SplitAfter(reply.Text, " ") {
			send(map[string]any{"content": word}, nil)
		}
		send(map[string]any{}, "stop")
	}
	fmt.Fprint(w, "data: [DONE]\n\n")
}
