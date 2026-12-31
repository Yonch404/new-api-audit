package model

import (
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/MoeForge/moego/ojson"
)

// ResponsesAuditAnswer collects output_text by output and content index.
// SSE and WebSocket captures can contain deltas and overlapping final snapshots.
type ResponsesAuditAnswer struct {
	byteLimit, partLimit int
	answerBytes          int
	answerParts          map[[2]int]*responsesAuditPart
	answerTruncated      bool
	webSocket            bool
	toolsOnly            bool
}

type responsesAuditPart struct {
	strings.Builder
	toolLabel string
	truncated bool
}

func NewResponsesAuditAnswer(byteLimit, partLimit int) *ResponsesAuditAnswer {
	return &ResponsesAuditAnswer{byteLimit: byteLimit, partLimit: partLimit, answerParts: make(map[[2]int]*responsesAuditPart)}
}

// A Codex turn can produce just a tool invocation. SSE already has a separate
// fallback for non-message content, so only WS captures opt in here.
func NewResponsesWSAuditAnswer(byteLimit, partLimit int) *ResponsesAuditAnswer {
	a := NewResponsesAuditAnswer(byteLimit, partLimit)
	a.webSocket = true
	return a
}

func replayResponsesWSAnswer(frames ojson.Result) string {
	if !frames.IsArray() {
		return ""
	}
	// The retained frames already bound both the input bytes and item count.
	answer := NewResponsesWSAuditAnswer(len(frames.Raw), len(frames.Raw))
	frames.ForEach(func(_, frame ojson.Result) bool {
		event := frame.Get("body")
		if !event.IsObject() {
			event = ojson.Get(frame.Get("text").Str, "@this")
		}
		answer.ObserveEvent(event.Get("type").Str, event)
		return true
	})
	text, _ := answer.Text()
	return text
}

func (a *ResponsesAuditAnswer) ObserveEvent(eventType string, root ojson.Result) {
	switch eventType {
	case "response.output_text.delta", "response.output_text.done":
		key := [2]int{int(root.Get("output_index").Int()), int(root.Get("content_index").Int())}
		if eventType == "response.output_text.delta" {
			a.answerText(key, root.Get("delta"), false)
		} else {
			a.answerText(key, root.Get("text"), true)
		}
	case "response.content_part.done":
		part := root.Get("part")
		if part.Get("type").Str == "output_text" {
			a.answerText([2]int{int(root.Get("output_index").Int()), int(root.Get("content_index").Int())}, part.Get("text"), true)
		}
	case "response.output_item.done":
		a.answerItem(int(root.Get("output_index").Int()), root.Get("item"))
	case "response.output_item.added":
		item := root.Get("item")
		if typ := item.Get("type").Str; typ == "custom_tool_call" || typ == "function_call" {
			a.answerItem(int(root.Get("output_index").Int()), item)
		}
	case "response.custom_tool_call_input.delta", "response.function_call_arguments.delta":
		a.toolInput(int(root.Get("output_index").Int()), root.Get("name").Str, root.Get("delta"), false)
	case "response.custom_tool_call_input.done":
		a.toolInput(int(root.Get("output_index").Int()), root.Get("name").Str, root.Get("input"), true)
	case "response.function_call_arguments.done":
		a.toolInput(int(root.Get("output_index").Int()), root.Get("name").Str, root.Get("arguments"), true)
	case "response.completed", "response.done", "response.incomplete", "response.failed", "response.cancelled", "response.canceled":
		a.observeResponse(root.Get("response"))
	}
}

func (a *ResponsesAuditAnswer) observeResponse(response ojson.Result) {
	output := response.Get("output")
	if output.IsArray() {
		output.ForEach(func(i, item ojson.Result) bool {
			a.answerItem(int(i.Int()), item)
			return true
		})
	}
	if a.webSocket && (a.toolsOnly || len(a.answerParts) == 0) {
		// Some compatible WS providers return only a flat final answer.
		a.answerText([2]int{}, response.Get("output_text"), true)
	}
}

func (a *ResponsesAuditAnswer) answerItem(index int, item ojson.Result) {
	switch item.Get("type").Str {
	case "custom_tool_call":
		a.toolInput(index, item.Get("name").Str, item.Get("input"), true)
		return
	case "function_call":
		a.toolInput(index, item.Get("name").Str, item.Get("arguments"), true)
		return
	case "message":
	default:
		return
	}
	content := item.Get("content")
	if content.IsArray() {
		content.ForEach(func(i, part ojson.Result) bool {
			if part.Get("type").Str == "output_text" {
				a.answerText([2]int{index, int(i.Int())}, part.Get("text"), true)
			}
			return true
		})
	}
}

func (a *ResponsesAuditAnswer) answerText(key [2]int, text ojson.Result, snapshot bool) {
	if text.Type != ojson.String || text.Str == "" {
		return
	}
	// The first real answer supersedes any tool calls, including their
	// truncation flags. Tool input must never consume the answer's budget.
	if a.toolsOnly {
		clear(a.answerParts)
		a.toolsOnly = false
		a.answerTruncated = false
		a.answerBytes = 0
	}
	a.writePart(key, "", text.Str, snapshot)
}

func (a *ResponsesAuditAnswer) toolInput(index int, name string, input ojson.Result, snapshot bool) {
	if !a.webSocket || (!a.toolsOnly && len(a.answerParts) != 0) {
		return
	}
	if name == "" && input.Str == "" {
		return
	}
	a.toolsOnly = true
	a.writePart([2]int{index, 0}, name, input.Str, snapshot)
}

func (a *ResponsesAuditAnswer) writePart(key [2]int, name, value string, snapshot bool) {
	part := a.answerParts[key]
	if part == nil {
		if len(a.answerParts) >= a.partLimit || a.answerBytes >= a.byteLimit {
			a.answerTruncated = true
			return
		}
		part = &responsesAuditPart{}
		a.answerParts[key] = part
	}
	if snapshot && value != "" {
		a.answerBytes -= part.Len()
		part.Reset()
		part.truncated = false
	}
	if name != "" && part.toolLabel == "" {
		if len(name)+3 <= a.byteLimit-a.answerBytes {
			part.toolLabel = "[" + name + "]\n"
			a.answerBytes += len(part.toolLabel)
		} else {
			a.answerTruncated = true
		}
	}
	if value == "" || part.truncated {
		return
	}
	if limit := a.byteLimit - a.answerBytes; len(value) > limit {
		for limit > 0 && !utf8.RuneStart(value[limit]) {
			limit--
		}
		value = value[:limit]
		part.truncated = true
	}
	part.WriteString(value)
	a.answerBytes += len(value)
}

func (a *ResponsesAuditAnswer) Text() (string, bool) {
	var positions [][2]int
	for pos, part := range a.answerParts {
		if part.truncated {
			a.answerTruncated = true
		}
		if part.Len() > 0 || part.toolLabel != "" {
			positions = append(positions, pos)
		}
	}
	sort.Slice(positions, func(i, j int) bool {
		if positions[i][0] != positions[j][0] {
			return positions[i][0] < positions[j][0]
		}
		return positions[i][1] < positions[j][1]
	})
	parts := make([]string, 0, len(positions))
	for _, pos := range positions {
		part := a.answerParts[pos]
		parts = append(parts, part.toolLabel+part.String())
	}
	answer := strings.Join(parts, "\n\n")
	if len(answer) > a.byteLimit {
		end := a.byteLimit
		for end > 0 && !utf8.RuneStart(answer[end]) {
			end--
		}
		answer = answer[:end]
		a.answerTruncated = true
	}
	return answer, a.answerTruncated
}
