package ai

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strings"
)

var (
	errInvalidAIResponse  = errors.New("AI 服务返回了无法解析的响应。")
	errIncompleteAIStream = errors.New("AI 响应未完整接收，请重试。")
	errLargeAIResponse    = errors.New("AI 服务响应超出大小限制。")
)

type modelChunk struct {
	Choices []struct {
		Finish  string      `json:"finish_reason"`
		Delta   *modelDelta `json:"delta"`
		Message *modelDelta `json:"message"`
	} `json:"choices"`
	Error json.RawMessage `json:"error"`
}

type modelDelta struct {
	Content   string `json:"content"`
	Reasoning string `json:"reasoning_content"`
	Fallback  string `json:"reasoning"`
	Tools     []struct {
		Index *int `json:"index"`
		openaiToolCall
	} `json:"tool_calls"`
}

type toolFragments struct {
	id              string
	name, arguments strings.Builder
}

type modelAccumulator struct {
	content, reasoning strings.Builder
	finish             string
	tools              map[int]*toolFragments
	order              []int
}

func (a *modelAccumulator) add(delta *modelDelta, complete bool, onDelta func(string, string)) error {
	if delta == nil {
		return nil
	}
	for i, call := range delta.Tools {
		if !complete {
			if call.Index == nil || *call.Index < 0 || *call.Index >= 128 {
				return errInvalidAIResponse
			}
			i = *call.Index
		} else if i >= 128 {
			return errInvalidAIResponse
		}
		slot := a.tools[i]
		if slot == nil {
			slot = &toolFragments{}
			a.tools[i] = slot
			a.order = append(a.order, i)
		}
		if call.ID != "" {
			slot.id = call.ID
		}
		slot.name.WriteString(call.Function.Name)
		slot.arguments.WriteString(call.Function.Arguments)
	}
	reason := delta.Reasoning
	if reason == "" {
		reason = delta.Fallback
	}
	a.content.WriteString(delta.Content)
	a.reasoning.WriteString(reason)
	if onDelta != nil && (delta.Content != "" || reason != "") {
		onDelta(delta.Content, reason)
	}
	return nil
}

func (a *modelAccumulator) result() (modelResult, error) {
	out := modelResult{Content: a.content.String(), Reasoning: a.reasoning.String(), Finish: a.finish}
	ids := make(map[string]bool, len(a.order))
	for _, i := range a.order {
		slot := a.tools[i]
		name, arguments := slot.name.String(), slot.arguments.String()
		var object map[string]json.RawMessage
		if slot.id == "" || ids[slot.id] || strings.TrimSpace(name) == "" || json.Unmarshal([]byte(arguments), &object) != nil || object == nil {
			return modelResult{}, errInvalidAIResponse
		}
		ids[slot.id] = true
		call := openaiToolCall{ID: slot.id, Type: "function"}
		call.Function.Name = internalToolName(name)
		call.Function.Arguments = arguments
		out.ToolCalls = append(out.ToolCalls, call)
	}
	return out, nil
}

func decodeModelChunk(raw []byte) (modelChunk, error) {
	var chunk modelChunk
	if len(raw) == 0 || raw[0] != '{' || json.Unmarshal(raw, &chunk) != nil {
		return chunk, errInvalidAIResponse
	}
	if len(chunk.Error) != 0 && string(chunk.Error) != "null" {
		code := aiErrorCodeFromBody(raw)
		logServerDetail("provider response error", 200, code, raw)
		return chunk, errors.New(aiUserMessageKeyForAPICode(code))
	}
	return chunk, nil
}

// scanSSELine accepts each SSE line ending, including a CRLF split across reads.
func scanSSELine(data []byte, atEOF bool) (int, []byte, error) {
	i := bytes.IndexAny(data, "\r\n")
	if i < 0 {
		if atEOF && len(data) > 0 {
			return len(data), data, nil
		}
		return 0, nil, nil
	}
	if data[i] == '\r' && i+1 == len(data) && !atEOF {
		return 0, nil, nil
	}
	end := i + 1
	if data[i] == '\r' && end < len(data) && data[end] == '\n' {
		end++
	}
	return end, data[:i], nil
}

func readSSE(br *bufio.Reader, a *modelAccumulator, onDelta func(string, string)) error {
	scanner := bufio.NewScanner(br)
	scanner.Buffer(make([]byte, 64*1024), httpResponseCapBytes+1)
	scanner.Split(scanSSELine)
	var data strings.Builder
	dataSeen := false
	for scanner.Scan() {
		line := scanner.Text()
		if line != "" {
			field, value, _ := strings.Cut(line, ":")
			if field == "data" {
				if dataSeen {
					data.WriteByte('\n')
				}
				data.WriteString(strings.TrimPrefix(value, " "))
				dataSeen = true
			}
			continue
		}
		if !dataSeen {
			continue
		}
		payload := strings.TrimSpace(data.String())
		data.Reset()
		dataSeen = false
		if payload == "[DONE]" {
			return nil
		}
		if payload == "" {
			continue
		}
		chunk, err := decodeModelChunk([]byte(payload))
		if err != nil {
			return err
		}
		if len(chunk.Choices) == 0 {
			continue
		}
		choice := chunk.Choices[0]
		if choice.Finish != "" {
			a.finish = choice.Finish
		}
		if err := a.add(choice.Delta, false, onDelta); err != nil {
			return err
		}
	}
	if err := scanner.Err(); err != nil {
		return responseReadError(err)
	}
	if dataSeen || a.finish == "" {
		return errIncompleteAIStream
	}
	return nil
}

// readModelResponse accepts JSON completions and SSE from the same provider endpoint.
// Tool calls are returned only after the response and every argument object are complete.
func readModelResponse(body io.Reader, onDelta func(string, string)) (modelResult, error) {
	limited := &io.LimitedReader{R: body, N: httpResponseCapBytes + 1}
	br := bufio.NewReader(limited)
	if prefix, _ := br.Peek(3); bytes.Equal(prefix, []byte("\xef\xbb\xbf")) {
		_, _ = br.Discard(3)
	}
	var first byte
	for {
		b, err := br.ReadByte()
		if limited.N == 0 {
			return modelResult{}, errLargeAIResponse
		}
		if err != nil {
			if err == io.EOF {
				return modelResult{}, errIncompleteAIStream
			}
			return modelResult{}, responseReadError(err)
		}
		if b == ' ' || b == '\r' || b == '\n' || b == '\t' {
			continue
		}
		first = b
		_ = br.UnreadByte()
		break
	}
	a := modelAccumulator{tools: make(map[int]*toolFragments)}
	var err error
	if first == '{' {
		var raw []byte
		raw, err = io.ReadAll(br)
		if err != nil {
			err = responseReadError(err)
		}
		if err == nil && limited.N > 0 {
			var chunk modelChunk
			chunk, err = decodeModelChunk(raw)
			if err == nil {
				if len(chunk.Choices) == 0 || chunk.Choices[0].Message == nil {
					return modelResult{}, errInvalidAIResponse
				}
				choice := chunk.Choices[0]
				a.finish = choice.Finish
				err = a.add(choice.Message, true, onDelta)
			}
		}
	} else {
		err = readSSE(br, &a, onDelta)
	}
	if limited.N == 0 {
		return modelResult{}, errLargeAIResponse
	}
	if err != nil {
		return modelResult{}, err
	}
	return a.result()
}
