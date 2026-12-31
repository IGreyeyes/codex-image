package main

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
)

// Error bodies can contain an echoed request, credentials or embedded image.
// Only show selected JSON fields. Never fall back to the raw response.
var imageErrorPrivate = regexp.MustCompile(`(?i)https?://[^\s"']+|data:[^\s,]*;base64,[^\s"']*|` +
	`(?:authorization|bearer|(?:x[-_ ])?api[-_ ]?key|(?:access|refresh)[-_ ]?token|cookie|password)\b.*|` +
	`\b(?:sk|rk|sess)-[\w.-]+|[a-z0-9+/_=-]{64,}|<[^>]*>|\p{Cc}`)

func imageHTTPError(status int, body []byte, key, prompt string) string {
	summary := fmt.Sprintf("图片服务返回 HTTP %d", status)
	var fields map[string]any
	if json.Unmarshal(body, &fields) != nil {
		return summary
	}
	message, _ := fields["message"].(string)
	switch value := fields["error"].(type) {
	case map[string]any:
		fields = value
		if msg, _ := fields["message"].(string); msg != "" {
			message = msg
		}
	case string:
		message = value
	}
	if message == "" {
		message, _ = fields["detail"].(string)
	}
	param, _ := fields["param"].(string)
	code, _ := fields["code"].(string)
	if code == "" && message == "" {
		code, _ = fields["type"].(string)
	}
	var details []string
	for _, part := range []string{param, code, message} {
		if strings.TrimSpace(part) != "" {
			details = append(details, part)
		}
	}
	if len(details) == 0 {
		return summary
	}
	text := strings.Join(details, " · ")
	for _, private := range []string{key, prompt} {
		if private != "" {
			text = strings.ReplaceAll(text, private, "[已隐藏]")
		}
	}
	text = strings.Join(strings.Fields(text), " ")
	text = imageErrorPrivate.ReplaceAllString(text, "[已隐藏]")
	if chars := []rune(text); len(chars) > 320 {
		text = string(chars[:320]) + "…"
	}
	return summary + "，" + text
}
