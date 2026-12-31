package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"unicode/utf8"
)

const reverseTextLimit = 4 << 20

var (
	errReverseInterrupted = errors.New("反推响应中断或未收到完成事件，结果未替换。请先核对服务记录")
	errReverseRefused     = errors.New("模型未接受本次图片分析请求")
	errReverseIncomplete  = errors.New("反推未完成，服务没有返回完整结果。请先核对服务记录")
)

type reverseResponse struct {
	Status string
	Error  *json.RawMessage
	Output []struct {
		Status  string
		Content []struct{ Type, Text string }
	}
	Text string `json:"output_text"`
}

// A completed snapshot and its deltas describe the same text. Prefer the
// snapshot when present and never concatenate the two representations.
func (out reverseResponse) result(fallback string) (*reverseResult, error) {
	if out.Error != nil {
		return nil, reverseFailure(*out.Error, errReverseIncomplete)
	}
	if out.Status != "" && out.Status != "completed" {
		return nil, errReverseIncomplete
	}
	var text strings.Builder
	for _, item := range out.Output {
		if item.Status == "incomplete" || item.Status == "failed" {
			return nil, errReverseIncomplete
		}
		for _, part := range item.Content {
			switch part.Type {
			case "refusal":
				return nil, errReverseRefused
			case "output_text":
				text.WriteString(part.Text)
			}
		}
	}
	if text.Len() > 0 {
		fallback = text.String()
	} else if out.Text != "" {
		fallback = out.Text
	}
	var result reverseResult
	if json.Unmarshal([]byte(fallback), &result) != nil || strings.TrimSpace(result.Prompt) == "" || strings.TrimSpace(result.Analysis) == "" {
		return nil, errors.New("未收到完整提示词及分析，请核对服务的结构化输出支持")
	}
	return &result, nil
}

func readReverseReply(body io.Reader, progress func(int)) (*reverseResult, error) {
	// Some compatible services ignore stream or mislabel Content-Type. Read
	// the one response we received, never submit the image a second time.
	r := bufio.NewReader(body)
	for {
		ch, _, err := r.ReadRune()
		if err != nil {
			return nil, errReverseInterrupted
		}
		if strings.ContainsRune(" \t\r\n\ufeff", ch) {
			continue
		}
		r.UnreadRune()
		if ch == '{' {
			var out reverseResponse
			if json.NewDecoder(io.LimitReader(r, reverseTextLimit)).Decode(&out) != nil {
				return nil, errReverseIncomplete
			}
			return out.result("")
		}
		break
	}

	progress(0)
	// Bound the whole stream as well as individual events. SSE adds per-token
	// metadata and can include several copies of the final output.
	lines := bufio.NewScanner(io.LimitReader(r, 32<<20))
	lines.Buffer(make([]byte, 64<<10), reverseTextLimit)
	var frame bytes.Buffer
	var deltas, parts strings.Builder
	var name string
	for lines.Scan() {
		line := lines.Text()
		if line != "" {
			field, value, _ := strings.Cut(line, ":")
			value = strings.TrimPrefix(value, " ")
			switch field {
			case "event":
				name = value
			case "data":
				if frame.Len()+len(value) > reverseTextLimit {
					return nil, errReverseIncomplete
				}
				frame.WriteString(value)
				frame.WriteByte('\n')
			}
			continue
		}
		data := bytes.TrimSpace(frame.Bytes())
		frame.Reset()
		kind := name
		name = ""
		if len(data) == 0 || kind == "ping" {
			continue
		}
		if string(data) == "[DONE]" {
			break
		}
		var event struct {
			Type, Delta, Text string
			Response          reverseResponse
		}
		if json.Unmarshal(data, &event) != nil {
			return nil, errReverseInterrupted
		}
		if event.Type != "" {
			kind = event.Type
		}
		switch kind {
		case "response.output_text.delta":
			if deltas.Len()+len(event.Delta) > reverseTextLimit {
				return nil, errReverseIncomplete
			}
			deltas.WriteString(event.Delta)
			progress(utf8.RuneCountInString(event.Delta))
		case "response.output_text.done":
			if parts.Len()+len(event.Text) > reverseTextLimit {
				return nil, errReverseIncomplete
			}
			parts.WriteString(event.Text)
		case "response.refusal.delta", "response.refusal.done":
			return nil, errReverseRefused
		case "response.failed", "error":
			return nil, reverseFailure(data, errReverseIncomplete)
		case "response.incomplete", "response.cancelled":
			return nil, errReverseIncomplete
		case "response.completed":
			if parts.Len() > 0 {
				return event.Response.result(parts.String())
			}
			return event.Response.result(deltas.String())
		}
	}
	// A text part ending, [DONE] or EOF cannot confirm response success.
	return nil, errReverseInterrupted
}
