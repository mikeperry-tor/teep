package e2ee

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/13rac1/teep/internal/jsonstrict"
)

// Declare every protected path, including its containers. Keep values
// encrypted as a unit opaque so user-defined names inside a tool schema
// or content array cannot collide with protocol names.
type chatFunction struct {
	Name        json.RawMessage `json:"name,omitempty"`
	Arguments   json.RawMessage `json:"arguments,omitempty"`
	Description json.RawMessage `json:"description,omitempty"`
	Parameters  json.RawMessage `json:"parameters,omitempty"`
}

type chatTool struct {
	Function *chatFunction `json:"function,omitempty"`
}

type chatRequestMessage struct {
	Content          json.RawMessage `json:"content,omitempty"`
	Reasoning        json.RawMessage `json:"reasoning,omitempty"`
	ReasoningContent json.RawMessage `json:"reasoning_content,omitempty"`
	Refusal          json.RawMessage `json:"refusal,omitempty"`
	Name             json.RawMessage `json:"name,omitempty"`
	Audio            *struct {
		Data json.RawMessage `json:"data,omitempty"`
	} `json:"audio,omitempty"`
	ToolCalls    []chatTool      `json:"tool_calls,omitempty"`
	FunctionCall json.RawMessage `json:"function_call,omitempty"`
}

// Selectors can also be strings. Only objects have nested protocol keys.
func checkChatSelector(raw json.RawMessage, target any) error {
	if raw == nil || IsJSONNull(raw) || jsonRawStartsWithToken(raw, '"') {
		return nil
	}
	if _, _, err := jsonstrict.Unmarshal(raw, target); err != nil {
		return errors.New("invalid encrypted chat selector")
	}
	return nil
}

// CheckSingleChatRequest checks the original request before a model
// rewrite can collapse duplicate members or a case variant can pass
// through field encryption as an extension. An omitted n means one.
func CheckSingleChatRequest(body []byte) error {
	var request struct {
		N            json.RawMessage      `json:"n,omitempty"`
		Messages     []chatRequestMessage `json:"messages,omitempty"`
		Tools        []chatTool           `json:"tools,omitempty"`
		ToolChoice   json.RawMessage      `json:"tool_choice,omitempty"`
		FunctionCall json.RawMessage      `json:"function_call,omitempty"`
	}
	if _, _, err := jsonstrict.Unmarshal(body, &request); err != nil {
		return errors.New("invalid encrypted chat request")
	}
	if request.N != nil && string(request.N) != "1" {
		return errors.New("encrypted chat requires n=1")
	}
	if err := checkChatSelector(request.ToolChoice, &chatTool{}); err != nil {
		return err
	}
	for i := range request.Messages {
		if err := checkChatSelector(request.Messages[i].FunctionCall, &chatFunction{}); err != nil {
			return err
		}
	}
	return checkChatSelector(request.FunctionCall, &chatFunction{})
}

type chatEvent struct {
	full, choice, delta      map[string]json.RawMessage
	original                 map[string]string
	changed, logprobsChanged bool
	deltaFields              int
}

// Keep one failure per event. Only a decryption failure can supersede
// a schema error. A rejected event never contributes output.
type chatChecks struct {
	err     error
	changed bool
}

func (c *chatChecks) record(changed bool, err error) {
	c.changed = c.changed || changed
	if c.err == nil || !errors.Is(c.err, ErrDecryptionFailed) && errors.Is(err, ErrDecryptionFailed) {
		c.err = err
	}
}

// The strict envelope decoder has already checked uniqueness and UTF-8
// throughout the document. Check exact names on objects held as raw JSON
// so a case-insensitive reader cannot see an unchecked protected value.
func chatObject(raw json.RawMessage, names ...string) (map[string]json.RawMessage, error) {
	var obj map[string]json.RawMessage
	if json.Unmarshal(raw, &obj) != nil || obj == nil {
		return nil, errors.New("expected chat object")
	}
	for key := range obj {
		// All protocol names here are lowercase ASCII. ToLower also
		// maps the Kelvin sign to k. Long s is the other non-ASCII
		// character that folds to an ASCII letter.
		folded := strings.ReplaceAll(strings.ToLower(key), "ſ", "s")
		for _, name := range names {
			if key != name && folded == name {
				return nil, fmt.Errorf("%w: ambiguous chat field", ErrDecryptionFailed)
			}
		}
	}
	return obj, nil
}

// Decode entries separately. A malformed entry cannot hide a protected
// field in a later entry. Preserve the original bytes of unchanged entries.
func checkChatArray(obj map[string]json.RawMessage, key string, visit func(json.RawMessage, int) (map[string]json.RawMessage, bool, error)) (bool, error) {
	raw := obj[key]
	if raw == nil || IsJSONNull(raw) {
		return false, nil
	}
	var entries []json.RawMessage
	if json.Unmarshal(raw, &entries) != nil {
		return false, errors.New("expected chat array")
	}
	var checks chatChecks
	for i, entry := range entries {
		fields, changed, err := visit(entry, i)
		checks.record(changed, err)
		if errors.Is(err, ErrDecryptionFailed) {
			return false, err
		}
		if changed && checks.err == nil {
			entries[i], err = json.Marshal(fields)
			if err != nil {
				return false, errors.New("encode chat entry")
			}
		}
	}
	if checks.err != nil || !checks.changed {
		return false, checks.err
	}
	out, err := json.Marshal(entries)
	if err != nil {
		return false, errors.New("encode chat array")
	}
	obj[key] = out
	return true, nil
}

// Count raw elements before decoding a choice. A malformed sibling
// cannot hide a second choice. Only ACI v2.1 authenticates and tracks
// its own choice index across events.
func singleChatChoice(raw json.RawMessage, signedIndex bool) (choice map[string]json.RawMessage, present bool, err error) {
	if raw == nil {
		return nil, false, nil
	}
	var choices []json.RawMessage
	if json.Unmarshal(raw, &choices) != nil || choices == nil {
		return nil, false, errors.New("parse choices array")
	}
	if len(choices) == 0 {
		return nil, false, nil
	}
	if len(choices) != 1 {
		return nil, false, fmt.Errorf("%w: expected one chat choice", ErrDecryptionFailed)
	}
	choice, err = chatObject(choices[0], "index", "delta", "message", "text", "logprobs", "finish_reason")
	if err != nil {
		return nil, false, err
	}
	if index := choice["index"]; !signedIndex && index != nil && string(index) != "0" {
		return nil, false, fmt.Errorf("%w: expected chat choice zero", ErrDecryptionFailed)
	}
	return choice, true, nil
}

// Each encrypted chat request has one accumulator. Require choice zero
// on every event, including events that contain only finish metadata.
func readChatEvent(data string, session Decryptor, buffered bool) (*chatEvent, error) {
	raw := []byte(data)
	var envelope struct {
		Choices json.RawMessage `json:"choices,omitempty"`
		Error   json.RawMessage `json:"error,omitempty"`
	}
	if _, _, err := jsonstrict.Unmarshal(raw, &envelope); err != nil {
		if !json.Valid(raw) {
			return nil, errors.New("parse SSE chunk JSON")
		}
		if _, ok := errors.AsType[*json.UnmarshalTypeError](err); ok {
			return nil, errors.New("expected chat object")
		}
		return nil, fmt.Errorf("%w: ambiguous chat event", ErrDecryptionFailed)
	}
	var event chatEvent
	if json.Unmarshal(raw, &event.full) != nil || event.full == nil {
		return nil, errors.New("parse SSE chunk JSON")
	}
	var checks chatChecks
	if envelope.Error != nil {
		checks.record(false, errors.New("upstream SSE error event"))
	}
	choice, present, err := singleChatChoice(envelope.Choices, false)
	if err != nil {
		return nil, err
	}
	if !present {
		return &event, checks.err
	}
	if choice["message"] != nil || choice["text"] != nil {
		return nil, fmt.Errorf("%w: unexpected encrypted chat choice", ErrDecryptionFailed)
	}
	event.choice = choice
	if raw := choice["finish_reason"]; raw != nil && !IsJSONNull(raw) && !jsonRawStartsWithToken(raw, '"') {
		checks.record(false, errors.New("invalid finish reason"))
	}
	if value := choice["delta"]; value != nil && !IsJSONNull(value) {
		event.delta, err = chatObject(value, "role", "content", "reasoning", "reasoning_content", "refusal", "function_call", "tool_calls", "audio", "logprobs", "name")
		if err != nil {
			checks.record(false, fmt.Errorf("parse delta object: %w", err))
		} else {
			if buffered {
				event.original = collectOriginalStringFields(event.delta)
			}
			counter := deltaDecryptor{Decryptor: session}
			event.changed, err = decryptChatObject(event.delta, &counter, "delta", EndpointChat)
			event.deltaFields = counter.count
			checks.record(event.changed, err)
		}
	}
	if anyLogprobsLeafEncrypted(session, EndpointChat) {
		event.logprobsChanged, err = decryptChoiceLogprobs(choice, session, "choice[0]", EndpointChat)
		checks.record(event.logprobsChanged, err)
	}
	if checks.err != nil {
		return nil, checks.err
	}
	return &event, checks.err
}

// A probe counts only fields decrypted by a complete checked event.
type deltaDecryptor struct {
	Decryptor
	count int
}

func (p *deltaDecryptor) Decrypt(value string) ([]byte, error) {
	out, err := p.Decryptor.Decrypt(value)
	if err == nil {
		p.count++
	}
	return out, err
}

// CheckChatStreamEvent checks the same fields as both delivery modes.
// Report whether the protocol checks supplied log probabilities.
func CheckChatStreamEvent(data string, session Decryptor) (count int, checkedLogprobs bool, err error) {
	event, err := readChatEvent(data, session, false)
	if err != nil {
		return 0, false, err
	}
	return event.deltaFields, anyLogprobsLeafEncrypted(session, EndpointChat), nil
}
