package main

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestReverseImageLimits(t *testing.T) {
	fallback := errors.New("original error")
	for _, tc := range []struct {
		body, want string
	}{
		{`The number of image patches (35,560) exceeds the maximum allowed (30,000).`, "90%"},
		{`{"error":{"message":"Too many image patches: 48000 > 12000"}}`, "49%"},
		{`{"detail":"你提供的图片经处理后需要 35560 个 patch，超过了上限 30000。"}`, "90%"},
		{`{"error":{"code":"image_patch_limit_exceeded"}}`, "分辨率过高"},
		{`{"error":"Image resolution is too high"}`, "分辨率过高"},
		{`{"error":{"message":"图片分辨率超过限制"}}`, "分辨率过高"},
		{`{"error":{"message":"Upstream service temporarily unavailable"},"request":{"message":"35560 patches exceeds limit of 30000"}}`, fallback.Error()},
		{`{"message":"Maximum context length exceeded, got 35560 tokens, limit 30000."}`, fallback.Error()},
		{`{"message":"Image file exceeds the maximum size of 20 MB."}`, fallback.Error()},
		{`{"message":"Image patch encoding failed"}`, fallback.Error()},
	} {
		got := reverseFailure([]byte(tc.body), fallback).Error()
		if !strings.Contains(got, tc.want) || strings.Contains(got, "%") != strings.Contains(tc.want, "%") {
			t.Errorf("%s: got %q, want %q", tc.body, got, tc.want)
		}
	}
}

func TestReverseFailureFormats(t *testing.T) {
	const cause = `{"message":"private: 35560 image patches exceed the limit of 30000"}`
	for _, reply := range []string{
		`{"status":"failed","error":` + cause + `}`,
		"event: error\ndata: " + cause + "\n\n",
		`data: {"type":"response.failed","response":{"status":"failed","error":` + cause + `}}` + "\n\n",
	} {
		result, err := readReverseReply(strings.NewReader(reply), func(int) {})
		if result != nil || err == nil || !strings.Contains(err.Error(), "90%") || strings.Contains(err.Error(), "private") {
			t.Fatalf("unexpected response: %+v %v", result, err)
		}
	}
}

func TestReverseGeneric502(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
		io.WriteString(w, `{"error":{"message":"Upstream service temporarily unavailable: private"}}`)
	}))
	defer srv.Close()
	result, err := analyzeImage(context.Background(), settings{APIURL: srv.URL}, reverseOptions{NonStreaming: true}, nil, func(int) {})
	if result != nil || err == nil || !strings.Contains(err.Error(), "502") || strings.Contains(err.Error(), "分辨率过高") || strings.Contains(err.Error(), "private") {
		t.Fatalf("unexpected gateway error: %+v %v", result, err)
	}
}

func TestCodexReverseImageLimit(t *testing.T) {
	const prefix = `{"id":1,"result":{"modelProvider":"openai","thread":{"id":"t"}}}
{"id":2,"result":{"turn":{"id":"r"}}}
`
	for _, event := range []string{
		`{"method":"error","params":{"threadId":"t","turnId":"r","error":{"message":"Too many image patches"}}}`,
		`{"method":"turn/completed","params":{"threadId":"t","turn":{"id":"r","status":"failed","error":{"message":"Too many image patches"}}}}`,
	} {
		for _, reverse := range []bool{true, false} {
			client, _ := fakeCodex(prefix + event)
			_, err := client.turn(t.TempDir(), "test", "fixture", []string{"ref.png"}, reverse)
			if err == nil || strings.Contains(err.Error(), "分辨率过高") != reverse {
				t.Fatal(reverse, err)
			}
		}
	}
}
