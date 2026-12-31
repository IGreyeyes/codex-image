package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
)

const patchWord = `(?:\bpatch(?:es)?\b|图块|分块)`
const patchLimit = `(?:\b(?:max(?:imum)?|limit|allowed|at most|exceed\w*|more than|greater than)\b|上限|最多|超出|超过|>)`

var (
	// Services report either "35560 patches" or "number of patches (35560)".
	patchCounts         = regexp.MustCompile(`(?:(\d+)\s*(?:个\s*)?(?:image\s+)?` + patchWord + `|` + patchWord + `\D{0,32}(\d+))\D{0,80}?` + patchLimit + `\D{0,48}(\d+)`)
	patchOverflow       = regexp.MustCompile(patchWord + `.{0,80}(?:exceed|too many|too large|limit|maximum|超出|超过|过多|上限)|(?:too many|exceed\w*|超出|超过).{0,64}` + patchWord)
	resolutionOverflow  = regexp.MustCompile(`(?:resolution|image dimensions?|pixel count)\s+(?:is |are )?(?:too (?:high|large)|exceed\w*)|too many pixels|(?:分辨率|图片尺寸|像素数?)(?:过高|过大|太高|太大|超限|超出|超过)`)
	normalizeImageError = strings.NewReplacer("_", " ", ",", "", "，", " ")
)

// A gateway can put the actual rejection under a generic error message.
// Skip echoed requests and model output.
func reverseErrorMessages(value any) []string {
	var messages []string
	switch v := value.(type) {
	case string:
		return []string{v}
	case map[string]any:
		for _, key := range []string{"error", "response", "message", "code", "type", "detail", "details", "reason", "cause", "root_cause", "upstream_error", "additionalDetails"} {
			if field, ok := v[key]; ok {
				messages = append(messages, reverseErrorMessages(field)...)
			}
		}
	case []any:
		for _, field := range v {
			messages = append(messages, reverseErrorMessages(field)...)
		}
	}
	return messages
}

// Only return local text and validated counts. Never display upstream messages.
func reverseFailure(raw []byte, fallback error) error {
	var body any
	if json.Unmarshal(raw, &body) != nil {
		body = string(raw)
	}
	for _, msg := range reverseErrorMessages(body) {
		msg = normalizeImageError.Replace(strings.ToLower(msg))
		if match := patchCounts.FindStringSubmatch(msg); match != nil {
			used, err1 := strconv.Atoi(match[1] + match[2])
			limit, err2 := strconv.Atoi(match[3])
			if err1 == nil && err2 == nil && used > limit && limit > 0 {
				// Patch count roughly follows area. Leave room for grid rounding.
				scale := int(98 * math.Sqrt(float64(limit)/float64(used)))
				if scale > 0 {
					return fmt.Errorf("图片分辨率过高，无法反推。这张图需要 %d 个图块，模型最多支持 %d 个。建议将宽和高都缩到原来的 %d%% 以内，或裁剪后重新上传", used, limit, scale)
				}
			}
		}
		if patchOverflow.MatchString(msg) || resolutionOverflow.MatchString(msg) {
			fallback = errors.New("图片分辨率过高，超出模型处理上限。请缩小图片的像素尺寸或裁剪后重新上传")
		}
	}
	return fallback
}
