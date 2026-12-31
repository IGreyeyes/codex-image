package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"
)

const sampleReverseText = `{"analysis":"山与湖","prompt":"星空🌙"}`

func reverseEvent(kind, field, text string) string {
	data, _ := json.Marshal(map[string]string{"type": kind, field: text})
	return "data: " + string(data) + "\n\n"
}

func TestReverseProgressBeforeCompletion(t *testing.T) {
	// The mock waits for the client to consume a fragment. A buffered request
	// would stall here even if parsing the eventual JSON were correct.
	received := make(chan int, 2)
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		var body struct {
			Stream bool
			Text   struct {
				Format struct {
					Type   string
					Strict bool
				}
			}
		}
		if json.NewDecoder(r.Body).Decode(&body) != nil || !body.Stream || !body.Text.Format.Strict || body.Text.Format.Type != "json_schema" {
			t.Error("missing streaming or structured output")
		}
		w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
		io.WriteString(w, ": heartbeat\r\n\r\nevent: response.created\r\ndata: {}\r\n\r\n")
		io.WriteString(w, reverseEvent("response.reasoning_summary_text.delta", "delta", "ignore"))
		first, rest, _ := strings.Cut(sampleReverseText, "湖")
		io.WriteString(w, reverseEvent("response.output_text.delta", "delta", first))
		w.(http.Flusher).Flush()
		select {
		case chars := <-received:
			if chars != utf8.RuneCountInString(first) {
				t.Errorf("wrong first chunk size %d", chars)
			}
		case <-time.After(3 * time.Second):
			t.Error("no progress before completion")
			return
		}
		io.WriteString(w, reverseEvent("response.output_text.delta", "delta", "湖"+rest))
		io.WriteString(w, "event: response.completed\r\ndata: {\"response\":\r\ndata: {\"status\":\"completed\"}}\r\n\r\n")
	}))
	defer srv.Close()
	var chars int
	result, err := analyzeImage(context.Background(), settings{APIURL: srv.URL}, reverseOptions{}, nil, func(n int) {
		if n > 0 {
			chars += n
			received <- n
		}
	})
	if err != nil || result.Prompt != "星空🌙" || result.Analysis != "山与湖" || chars != utf8.RuneCountInString(sampleReverseText) || calls.Load() != 1 {
		t.Fatalf("result=%+v err=%v chars=%d calls=%d", result, err, chars, calls.Load())
	}
}

func TestReverseReplyFormats(t *testing.T) {
	const complete = "data: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\"}}\n\n"
	delta := reverseEvent("response.output_text.delta", "delta", sampleReverseText)
	done := reverseEvent("response.output_text.done", "text", sampleReverseText)
	snapshot := fmt.Sprintf(`{"status":"completed","error":null,"output":[{"type":"reasoning"},{"type":"message","content":[{"type":"output_text","text":%q}]}]}`, sampleReverseText)
	for _, tc := range []struct {
		name, reply string
		ok          bool
	}{
		{"snapshot wins", reverseEvent("response.output_text.delta", "delta", "partial") + "data: {\"type\":\"response.completed\",\"response\":" + snapshot + "}\n\n", true},
		{"done only", done + complete, true},
		{"multiple representations", delta + done + complete + "data: [DONE]\n\n", true},
		{"json fallback", "\ufeff \n" + snapshot, true},
		{"plain output_text", fmt.Sprintf(`{"output_text":%q}`, sampleReverseText), true},
		{"interrupted", delta, false},
		{"text done is not completion", done + "data: [DONE]\n\n", false},
		{"failed", delta + "data: {\"type\":\"response.failed\"}\n\n" + complete, false},
		{"error", delta + "data: {\"type\":\"error\",\"message\":\"private\"}\n\n" + complete, false},
		{"incomplete", delta + "data: {\"type\":\"response.incomplete\"}\n\n" + complete, false},
		{"bad final status", delta + "data: {\"type\":\"response.completed\",\"response\":{\"status\":\"incomplete\"}}\n\n", false},
		{"refusal", delta + reverseEvent("response.refusal.delta", "delta", "private") + complete, false},
		{"json refusal", `{"output":[{"content":[{"type":"refusal"}]}]}`, false},
		{"invalid event", "data: {private\n\n" + delta + complete, false},
		{"missing analysis", reverseEvent("response.output_text.delta", "delta", `{"prompt":"x"}`) + complete, false},
		{"large text", reverseEvent("response.output_text.delta", "delta", strings.Repeat(" ", 70000)+sampleReverseText) + complete, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result, err := readReverseReply(strings.NewReader(tc.reply), func(int) {})
			if tc.ok {
				if err != nil || result.Prompt != "星空🌙" || result.Analysis != "山与湖" {
					t.Fatalf("result=%+v err=%v", result, err)
				}
			} else if result != nil || err == nil || strings.Contains(err.Error(), "private") {
				t.Fatalf("accepted or exposed failed response: %+v %v", result, err)
			}
		})
	}
}

func TestReverseGatewayTimeoutAndManualCompatibility(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		json.NewDecoder(r.Body).Decode(&body)
		if calls.Add(1) == 1 {
			http.Error(w, "private", 504)
			return
		}
		if _, ok := body["stream"]; ok || r.Header.Get("Accept") == "text/event-stream" {
			t.Error("compatibility mode changed the legacy request")
		}
		fmt.Fprintf(w, `{"output_text":%q}`, sampleReverseText)
	}))
	defer srv.Close()
	run := func(legacy bool) (*reverseResult, error) {
		return analyzeImage(context.Background(), settings{APIURL: srv.URL}, reverseOptions{NonStreaming: legacy}, nil, func(int) { t.Error("unexpected stream") })
	}
	if r, err := run(false); r != nil || err == nil || !strings.Contains(err.Error(), "504") || strings.Contains(err.Error(), "private") || calls.Load() != 1 {
		t.Fatalf("unexpected result or retry: %+v %v", r, err)
	}
	if r, err := run(true); err != nil || r.Prompt != "星空🌙" || calls.Load() != 2 {
		t.Fatalf("manual mode failed: %+v %v", r, err)
	}
}
