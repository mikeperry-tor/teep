package e2ee

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/13rac1/teep/internal/jsonstrict"
)

// ErrDecryptionFailed is a sentinel error returned by relay functions when
// E2EE decryption fails on the upstream response. Callers use this to
// distinguish cryptographic failures (indicating possible MITM or server-side
// E2EE breakage) from other relay errors.
var ErrDecryptionFailed = errors.New("e2ee decryption failed")

// ErrRelayFailed is a sentinel error returned by relay functions for
// response processing failures. It can also wrap ErrDecryptionFailed.
// Callers should treat any non-nil relay error as terminal
// but use errors.Is to distinguish decryption failures from other relay
// failures.
var ErrRelayFailed = errors.New("relay failed")

// StreamStats holds token throughput metrics collected during SSE relay.
type StreamStats struct {
	hasTokenCount bool
	Chunks        int           // number of SSE data chunks with delta/content
	Tokens        int           // completion_tokens from usage (0 if unavailable)
	Duration      time.Duration // time from first to last chunk
	LastChunkAt   time.Time     // last processed data chunk, not confirmed client delivery
	EndMarkerSeen bool          // received [DONE], even if completion validation fails
	Forwarded     int           // upstream lines other than blank separators written downstream
}

// EffectiveTokens returns Tokens if available (from usage), else Chunks.
func (s *StreamStats) EffectiveTokens() int {
	if s.hasTokenCount || s.Tokens > 0 {
		return s.Tokens
	}
	return s.Chunks
}

// recordChunk updates chunk timing and extracts usage from an SSE data payload.
func (s *StreamStats) recordChunk(data string, firstChunk *time.Time) {
	s.recordTime(firstChunk)
	var u usageInfo
	if json.Unmarshal([]byte(data), &u) == nil && u.Usage != nil {
		s.Tokens = u.Usage.CompletionTokens
	}
}

func (s *StreamStats) recordTime(firstChunk *time.Time) {
	now := time.Now()
	if firstChunk.IsZero() {
		*firstChunk = now
	}
	s.Chunks++
	s.LastChunkAt = now
	s.Duration = now.Sub(*firstChunk)
}

// ACI clients consume the same metadata that passed response validation.
// Other protocols have their own rules for reading usage.
func (s *StreamStats) recordEvent(data string, meta *aciMetadata, firstChunk *time.Time) {
	if meta == nil {
		s.recordChunk(data, firstChunk)
		return
	}
	s.recordTime(firstChunk)
	if meta.tokens != nil {
		s.Tokens = *meta.tokens
		s.hasTokenCount = true
	}
}

// usageInfo is used for partial unmarshal of the usage field in SSE chunks.
type usageInfo struct {
	Usage *struct {
		CompletionTokens int `json:"completion_tokens"`
	} `json:"usage"`
}

type chunkCallbackKey struct{}

// WithChunkCallback returns a context that carries a chunk notification
// callback. RelayStream and RelayStreamChutes call fn(n) for each SSE data
// chunk relayed, where n is the byte length of the chunk payload. This
// enables callers to track both chunk count and byte throughput.
func WithChunkCallback(ctx context.Context, fn func(n int)) context.Context {
	return context.WithValue(ctx, chunkCallbackKey{}, fn)
}

// notifyChunk invokes the chunk callback stored in ctx, if any.
func notifyChunk(ctx context.Context, n int) {
	if fn, ok := ctx.Value(chunkCallbackKey{}).(func(int)); ok {
		fn(n)
	}
}

// IsNonEncryptedField reports whether key is known plaintext metadata in
// OpenAI chat delta/message objects.
//
// Note: "refusal", "name", and "function_call" are intentionally absent —
// they are encrypted by NearCloud/NearDirect when X-Encrypt-All-Fields is
// active. Only structural metadata that the inference-proxy never encrypts
// belongs here.
func IsNonEncryptedField(key string) bool {
	switch key {
	case "role", "tool_call_id", "type", "finish_reason", "id":
		return true
	default:
		return false
	}
}

func setChanged(changed *bool, c bool, err error) error {
	if err != nil {
		return err
	}
	if c {
		*changed = true
	}
	return nil
}

func decryptContentField(fields map[string]json.RawMessage, session Decryptor, ctx string, endpoint EndpointType) (bool, error) {
	raw, ok := fields["content"]
	if !ok || IsJSONNull(raw) {
		return false, nil
	}
	// Chat completions endpoint path documented here: /v1/chat/completions or /api/v1/chat/completions
	requiresEncrypted := session.IsResponseFieldEncrypted(EncFieldContent, endpoint)

	if jsonRawStartsWithToken(raw, '"') {
		plaintext, err := DecryptFieldOrSkip(raw, session, requiresEncrypted, ctx+".content")
		if err != nil {
			return false, err
		}
		if plaintext == nil {
			return false, nil
		}
		plaintextJSON, _ := json.Marshal(string(plaintext)) //nolint:errchkjson // strings always marshal
		fields["content"] = plaintextJSON
		return true, nil
	}

	if !jsonRawStartsWithToken(raw, '[') {
		if requiresEncrypted {
			return false, fmt.Errorf("%w: %s.content: expected encrypted string or content-part array, got %s", ErrDecryptionFailed, ctx, rawTypeDescription(raw))
		}
		return false, nil
	}

	// Multimodal content array encryption: /v1/chat/completions
	if !session.IsResponseFieldEncrypted(EncFieldContentText, endpoint) {
		if requiresEncrypted {
			return false, fmt.Errorf("%w: %s.content: expected encrypted string but got array", ErrDecryptionFailed, ctx)
		}
		return false, nil
	}

	return checkChatArray(fields, "content", func(raw json.RawMessage, i int) (map[string]json.RawMessage, bool, error) {
		if !jsonRawStartsWithToken(raw, '{') {
			return nil, false, fmt.Errorf("%s.content[%d]: expected object, got %s", ctx, i, rawTypeDescription(raw))
		}
		part, err := chatObject(raw, "text")
		if err != nil {
			return nil, false, err
		}
		changed, err := decryptMaybeEncryptedStringField(part, "text", session, fmt.Sprintf("%s.content[%d]", ctx, i), EncFieldContentText, endpoint)
		if err != nil {
			return nil, false, err
		}
		extra, err := decryptChatExtensions(part, session, "content[]", endpoint, "text", "type")
		return part, changed || extra, err
	})
}

func decryptAudioDataField(fields map[string]json.RawMessage, session Decryptor, ctx string, endpoint EndpointType) (bool, error) {
	audioRaw, ok := fields["audio"]
	if !ok || IsJSONNull(audioRaw) {
		return false, nil
	}
	audio, err := chatObject(audioRaw, "data")
	if err != nil {
		return false, err
	}
	c, err := decryptMaybeEncryptedStringField(audio, "data", session, ctx+".audio", EncFieldAudioData, endpoint)
	if err != nil {
		return false, err
	}
	extra, err := decryptChatExtensions(audio, session, "audio", endpoint, "data")
	if err != nil || (!c && !extra) {
		return false, err
	}
	audioOut, _ := json.Marshal(audio) //nolint:errchkjson // re-marshaling previously-unmarshaled JSON
	fields["audio"] = audioOut
	return true, nil
}

// Apply the session policy to extension fields too. Never include a
// provider-supplied extension name in a diagnostic.
func decryptChatExtensions(obj map[string]json.RawMessage, session Decryptor, base string, endpoint EndpointType, known ...string) (bool, error) {
	var checks chatChecks
	for key, raw := range obj {
		if slices.Contains(known, key) || IsJSONNull(raw) || !session.IsResponseFieldEncrypted(base+"."+key, endpoint) {
			continue
		}
		plaintext, err := DecryptFieldOrSkip(raw, session, true, "chat extension")
		if err != nil {
			return false, err
		}
		if plaintext != nil {
			obj[key], err = json.Marshal(string(plaintext))
			checks.record(true, err)
		}
	}
	return checks.changed, checks.err
}

func decryptFunctionObject(obj map[string]json.RawMessage, session Decryptor, ctx, policyBase string, endpoint EndpointType) (bool, error) {
	var checks chatChecks
	checks.record(decryptChatExtensions(obj, session, policyBase, endpoint, functionObjectFields...))
	for _, key := range functionObjectFields {
		checks.record(decryptMaybeEncryptedStringField(obj, key, session, ctx, policyBase+"."+key, endpoint))
	}
	return checks.changed, checks.err
}

func decryptToolCallsField(fields map[string]json.RawMessage, session Decryptor, ctx string, endpoint EndpointType) (bool, error) {
	raw, ok := fields["tool_calls"]
	if !ok || IsJSONNull(raw) {
		return false, nil
	}
	return checkChatArray(fields, "tool_calls", func(raw json.RawMessage, _ int) (map[string]json.RawMessage, bool, error) {
		call, err := chatObject(raw, "function", "id", "index", "type")
		if err != nil {
			return nil, false, err
		}
		extra, err := decryptChatExtensions(call, session, "tool_calls[]", endpoint, "function", "id", "type", "index")
		if err != nil {
			return nil, false, err
		}
		if call["function"] == nil || IsJSONNull(call["function"]) {
			return call, extra, nil
		}
		fn, err := chatObject(call["function"], functionObjectFields...)
		if err != nil {
			return nil, false, err
		}
		changed, err := decryptFunctionObject(fn, session, ctx+".tool_calls[].function", "tool_calls[].function", endpoint)
		if err == nil && changed {
			call["function"], err = json.Marshal(fn)
		}
		return call, changed || extra, err
	})
}

func decryptFunctionCallField(fields map[string]json.RawMessage, session Decryptor, ctx string, endpoint EndpointType) (bool, error) {
	raw, ok := fields["function_call"]
	if !ok || IsJSONNull(raw) {
		return false, nil
	}
	if !jsonRawStartsWithToken(raw, '{') {
		// Deprecated function_call can be a string; keep unchanged.
		return false, nil
	}
	fc, err := chatObject(raw, functionObjectFields...)
	if err != nil {
		return false, err
	}
	changed, err := decryptFunctionObject(fc, session, ctx+".function_call", "function_call", endpoint)
	if err != nil {
		return false, err
	}
	if !changed {
		return false, nil
	}
	fcOut, _ := json.Marshal(fc) //nolint:errchkjson // re-marshaling previously-unmarshaled JSON
	fields["function_call"] = fcOut
	return true, nil
}

func decryptChoiceLogprobs(choice map[string]json.RawMessage, session Decryptor, ctx string, endpoint EndpointType) (bool, error) {
	raw, ok := choice["logprobs"]
	if !ok || IsJSONNull(raw) {
		return false, nil
	}
	if !jsonRawStartsWithToken(raw, '{') && !anyLogprobsLeafEncrypted(session, endpoint) {
		return false, nil
	}
	logprobs, err := chatObject(raw, "content", "refusal")
	if err != nil {
		return false, err
	}
	var checks chatChecks
	checks.record(decryptChatExtensions(logprobs, session, "logprobs", endpoint, "content", "refusal"))
	for _, key := range []string{"content", "refusal"} {
		checks.record(decryptLogprobEntries(logprobs, key, session, ctx+".logprobs."+key, "logprobs."+key+"[]", endpoint))
	}
	if checks.err != nil || !checks.changed {
		return false, checks.err
	}
	choice["logprobs"], err = json.Marshal(logprobs)
	return true, err
}

func decryptLogprobEntries(fields map[string]json.RawMessage, key string, session Decryptor, ctx, policy string, endpoint EndpointType) (bool, error) {
	return checkChatArray(fields, key, func(raw json.RawMessage, i int) (map[string]json.RawMessage, bool, error) {
		entry, err := chatObject(raw, "token", "bytes", "top_logprobs")
		if err != nil {
			return nil, false, err
		}
		path := fmt.Sprintf("%s[%d]", ctx, i)
		if strings.HasPrefix(ctx, "delta.") {
			path = policy
		}
		var checks chatChecks
		checks.record(decryptChatExtensions(entry, session, policy, endpoint, "token", "bytes", "top_logprobs", "logprob"))
		checks.record(decryptMaybeEncryptedStringField(entry, "token", session, path, policy+".token", endpoint))
		checks.record(decryptJSONValueField(entry, "bytes", session, path+".bytes", policy+".bytes", endpoint))
		if top := entry["top_logprobs"]; top != nil && !IsJSONNull(top) {
			checks.record(decryptLogprobEntries(entry, "top_logprobs", session, path+".top_logprobs", policy+".top_logprobs[]", endpoint))
		}
		return entry, checks.changed, checks.err
	})
}

func decryptMaybeEncryptedStringField(obj map[string]json.RawMessage, key string, session Decryptor, ctx, policyPath string, endpoint EndpointType) (bool, error) {
	raw, ok := obj[key]
	if !ok || IsJSONNull(raw) {
		return false, nil
	}
	requiresEncrypted := session.IsResponseFieldEncrypted(policyPath, endpoint)
	plaintext, err := DecryptFieldOrSkip(raw, session, requiresEncrypted, ctx+"."+key)
	if err != nil {
		return false, err
	}
	if plaintext == nil {
		return false, nil
	}
	plaintextJSON, _ := json.Marshal(string(plaintext)) //nolint:errchkjson // strings always marshal
	obj[key] = plaintextJSON
	return true, nil
}

// decryptJSONValueField decrypts an encrypted-JSON field in obj[key] and
// stores the result back as a raw JSON value (number, array, or object).
// Unlike decryptMaybeEncryptedStringField the plaintext is not re-wrapped as a
// JSON string. fieldCtx is the full dot-path used in error messages.
func decryptJSONValueField(obj map[string]json.RawMessage, key string, session Decryptor, fieldCtx, policyPath string, endpoint EndpointType) (bool, error) {
	raw, ok := obj[key]
	if !ok || IsJSONNull(raw) {
		return false, nil
	}
	requiresEncrypted := session.IsResponseFieldEncrypted(policyPath, endpoint)
	if err := refuseEmptyEncryptedValue(raw, requiresEncrypted, fieldCtx); err != nil {
		return false, err
	}
	plaintext, err := DecryptFieldOrSkip(raw, session, requiresEncrypted, fieldCtx)
	if err != nil {
		return false, err
	}
	if plaintext == nil {
		return false, nil
	}
	obj[key] = applyDecryptedJSON(plaintext)
	return true, nil
}

// refuseEmptyEncryptedValue refuses an empty string in a field that NEAR
// encrypts as a serialized JSON value (a number or an array). The provider
// serializes the value before it encrypts it, so the ciphertext is never
// empty; DecryptFieldOrSkip passes an empty string through as a string
// field that was empty before encryption.
func refuseEmptyEncryptedValue(raw json.RawMessage, requiresEncrypted bool, ctx string) error {
	if v := bytes.TrimSpace(raw); requiresEncrypted && len(v) == 2 && v[0] == '"' && v[1] == '"' {
		return fmt.Errorf("%w: %s: empty string in place of an encrypted value", ErrDecryptionFailed, ctx)
	}
	return nil
}

func decryptChatObject(fields map[string]json.RawMessage, session Decryptor, ctx string, endpoint EndpointType) (bool, error) {
	var checks chatChecks
	for key, raw := range fields {
		switch {
		case key == "role":
			var role string
			if json.Unmarshal(raw, &role) != nil {
				checks.record(false, errors.New("invalid role"))
			}
		case IsNonEncryptedField(key):
		case key == "content":
			checks.record(decryptContentField(fields, session, ctx, endpoint))
		case key == "audio":
			if session.IsResponseFieldEncrypted(EncFieldAudioData, endpoint) {
				checks.record(decryptAudioDataField(fields, session, ctx, endpoint))
			}
		case key == "tool_calls":
			if session.IsResponseFieldEncrypted(EncFieldToolCallsFuncName, endpoint) || session.IsResponseFieldEncrypted(EncFieldToolCallsFuncArgs, endpoint) {
				checks.record(decryptToolCallsField(fields, session, ctx, endpoint))
			}
		case key == "function_call":
			if session.IsResponseFieldEncrypted(EncFieldFuncCallName, endpoint) || session.IsResponseFieldEncrypted(EncFieldFuncCallArgs, endpoint) {
				checks.record(decryptFunctionCallField(fields, session, ctx, endpoint))
			}
		case key == "logprobs" && anyLogprobsLeafEncrypted(session, endpoint):
			checks.record(decryptChoiceLogprobs(fields, session, ctx, endpoint))
		default:
			checks.record(decryptMaybeEncryptedStringField(fields, key, session, ctx, key, endpoint))
		}
		if errors.Is(checks.err, ErrDecryptionFailed) {
			return false, checks.err
		}
	}
	return checks.changed, checks.err
}

func jsonRawStartsWithToken(raw json.RawMessage, token byte) bool {
	trimmed := bytes.TrimSpace(raw)
	return len(trimmed) > 0 && trimmed[0] == token
}

// logprobLeafEncFields lists all logprobs leaf field enc paths that may be
// encrypted. anyLogprobsLeafEncrypted and decryptLogprobEntries both depend
// on these paths; keeping them in a shared slice ensures coverage stays in sync
// when new logprob leaves are added.
var logprobLeafEncFields = []string{
	EncFieldLogprobsContentToken, EncFieldLogprobsContentBytes,
	EncFieldLogprobsRefusalToken, EncFieldLogprobsRefusalBytes,
}

// anyLogprobsLeafEncrypted reports whether any logprobs leaf field (content or
// refusal token/bytes) requires encryption for the given endpoint. Controls
// whether decryptChoiceLogprobs runs in the streaming and non-streaming paths, so
// that mixed-policy cases (e.g. only refusal[].token encrypted) are handled correctly.
func anyLogprobsLeafEncrypted(session Decryptor, endpoint EndpointType) bool {
	for _, path := range logprobLeafEncFields {
		if session.IsResponseFieldEncrypted(path, endpoint) {
			return true
		}
	}
	return false
}

// rawTypeDescription returns a human-readable description of the JSON type
// represented by a json.RawMessage (e.g. "array", "object", "number").
// Used in error messages to clarify what was found when an encrypted string was expected.
func rawTypeDescription(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return "empty"
	}
	switch trimmed[0] {
	case '[':
		return "array"
	case '{':
		return "object"
	case '"':
		return "string"
	case 't', 'f':
		return "boolean"
	case 'n':
		return "null"
	case '-', '0', '1', '2', '3', '4', '5', '6', '7', '8', '9':
		return "number"
	default:
		return "unknown"
	}
}

// DecryptFieldOrSkip attempts to decrypt raw as an encrypted JSON string ciphertext.
// Returns:
//   - (plaintext, nil) if decryption succeeded (AEAD MAC validated).
//   - (nil, nil) if the value is empty, non-string, or not recognised as a ciphertext,
//     and requiresEncrypted is false (policy allows plaintext passthrough).
//   - (nil, err) if requiresEncrypted is true and the value is not encrypted, or if
//     Decrypt fails.
//
// Callers must handle null/absent checks before calling; raw must not be null.
func DecryptFieldOrSkip(raw json.RawMessage, session Decryptor, requiresEncrypted bool, ctx string) ([]byte, error) {
	if !jsonRawStartsWithToken(raw, '"') {
		if !requiresEncrypted {
			return nil, nil
		}
		return nil, fmt.Errorf("%w: %s: expected encrypted string, got %s", ErrDecryptionFailed, ctx, rawTypeDescription(raw))
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return nil, fmt.Errorf("parse %s as string: %w", ctx, err)
	}
	if s == "" {
		return nil, nil
	}
	if !session.IsEncryptedChunk(s) {
		if !requiresEncrypted {
			return nil, nil
		}
		return nil, fmt.Errorf("%w: %s: expected encrypted string but not recognised", ErrDecryptionFailed, ctx)
	}
	plaintext, err := session.Decrypt(s)
	if err != nil {
		return nil, fmt.Errorf("%w: decrypt %s: %w", ErrDecryptionFailed, ctx, err)
	}
	return plaintext, nil
}

// decryptJSONArrayObjects parses an array of JSON objects, lets visit mutate each
// object, and re-marshals the array if any item changed. If strict is false and raw
// is not an array of objects, the helper returns (nil, false, nil).
func decryptJSONArrayObjects(raw json.RawMessage, strict bool, parseContext string, visit func(i int, item map[string]json.RawMessage) (bool, error)) (out json.RawMessage, changed bool, err error) {
	var items []map[string]json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil {
		if strict {
			return nil, false, fmt.Errorf("%s: %w", parseContext, err)
		}
		return nil, false, nil
	}

	for i := range items {
		itemChanged, err := visit(i, items[i])
		if err != nil {
			return nil, false, err
		}
		if itemChanged {
			changed = true
		}
	}

	if !changed {
		return nil, false, nil
	}
	out, _ = json.Marshal(items) //nolint:errchkjson // re-marshaling previously-unmarshaled JSON
	return out, true, nil
}

// applyDecryptedJSON stores a successfully decrypted payload as a json.RawMessage.
// If plaintext is valid JSON it is used directly; otherwise it is wrapped as a JSON string.
func applyDecryptedJSON(plaintext []byte) json.RawMessage {
	if json.Valid(plaintext) {
		return json.RawMessage(plaintext)
	}
	b, _ := json.Marshal(string(plaintext)) //nolint:errchkjson // strings always marshal
	return b
}

// decryptCompletionsChunk decrypts choices[].text of a /v1/completions SSE
// chunk, which is required to be encrypted, and re-serializes the chunk.
func decryptCompletionsChunk(full map[string]json.RawMessage, choices []map[string]json.RawMessage, session Decryptor) (string, error) {
	for i := range choices {
		if _, err := decryptCompletionChoice(choices[i], session, i); err != nil {
			return "", err
		}
	}
	choicesOut, _ := json.Marshal(choices) //nolint:errchkjson // re-marshaling previously-unmarshaled JSON
	full["choices"] = choicesOut
	out, _ := json.Marshal(full) //nolint:errchkjson // re-marshaling previously-unmarshaled JSON
	return string(out), nil
}

// completionChoiceKeys are the plaintext keys a completions choice may hold
// besides text: structural metadata only.
var completionChoiceKeys = map[string]bool{"index": true, "finish_reason": true, "stop_reason": true, "matched_stop": true}

// completionChoiceNullKeys may appear in a completions choice only as null:
// a value would carry prompt or completion content outside choices[].text.
var completionChoiceNullKeys = map[string]bool{"logprobs": true, "prompt_logprobs": true, "token_ids": true, "prompt_token_ids": true}

// decryptCompletionChoice decrypts choices[i].text of a completions response,
// which must be present and encrypted. Any key other than text and the
// structural metadata fails closed, and so does a non-null content key.
func decryptCompletionChoice(choice map[string]json.RawMessage, session Decryptor, i int) (bool, error) {
	if _, ok := choice["text"]; !ok {
		return false, fmt.Errorf("%w: choice[%d] has no text", ErrDecryptionFailed, i)
	}
	for key, raw := range choice {
		switch {
		case key == "text" || completionChoiceKeys[key]:
		case completionChoiceNullKeys[key] && IsJSONNull(raw):
		default:
			return false, fmt.Errorf("%w: choice[%d].%s is not covered by E2EE", ErrDecryptionFailed, i, key)
		}
	}
	return decryptMaybeEncryptedStringField(choice, "text", session, fmt.Sprintf("choice[%d]", i), EncFieldCompletionText, EndpointCompletions)
}

// DecryptSSEChunk parses one SSE data JSON payload, decrypts all encrypted
// fields in the delta object (choices[].text for EndpointCompletions), and
// returns the JSON with plaintext substituted.
// Actual provider paths: /v1/chat/completions and /v1/completions (NEAR) or
// /api/v1/chat/completions (Venice).
func DecryptSSEChunk(data string, session Decryptor, endpoint EndpointType) (string, error) {
	out, _, err := decryptStreamEvent(data, session, endpoint)
	return out, err
}

func decryptStreamEvent(data string, session Decryptor, endpoint EndpointType) (string, *aciMetadata, error) {
	if aci, ok := session.(*ACIv2Session); ok {
		event, err := decryptACIv2Chunk(data, aci, endpoint)
		if err != nil {
			return "", nil, err
		}
		out, err := json.Marshal(event.fields)
		if err != nil {
			return "", nil, errors.New("cannot encode decrypted ACI event")
		}
		return string(out), &event.metadata, nil
	}
	out, err := decryptOtherSSEChunk(data, session, endpoint)
	return out, nil, err
}

func decryptOtherSSEChunk(data string, session Decryptor, endpoint EndpointType) (string, error) {
	if endpoint == EndpointCompletions {
		var full map[string]json.RawMessage
		if err := json.Unmarshal([]byte(data), &full); err != nil {
			return "", fmt.Errorf("parse SSE chunk JSON: %w", err)
		}

		if _, failed := full["error"]; failed {
			return "", errors.New("upstream SSE error event")
		}

		choicesRaw, ok := full["choices"]
		if !ok {
			return data, nil
		}

		var choices []map[string]json.RawMessage
		if err := json.Unmarshal(choicesRaw, &choices); err != nil {
			return "", fmt.Errorf("parse choices array: %w", err)
		}
		if len(choices) == 0 {
			return data, nil
		}

		return decryptCompletionsChunk(full, choices, session)
	}
	event, err := readChatEvent(data, session, false)
	if err != nil {
		return "", err
	}
	if event.changed {
		event.choice["delta"], err = json.Marshal(event.delta)
		if err != nil {
			return "", errors.New("encode decrypted delta")
		}
	}
	if !event.changed && !event.logprobsChanged {
		return data, nil
	}
	event.full["choices"], err = json.Marshal([]map[string]json.RawMessage{event.choice})
	if err != nil {
		return "", errors.New("encode decrypted choice")
	}
	out, err := json.Marshal(event.full)
	if err != nil {
		return "", errors.New("encode decrypted event")
	}
	return string(out), nil
}

func decryptACIv2Chunk(data string, session *ACIv2Session, endpoint EndpointType) (*aciEvent, error) {
	if endpoint != EndpointChat {
		return nil, fmt.Errorf("%w: ACI encryption requires chat", ErrDecryptionFailed)
	}
	return session.decodeEvent([]byte(data), true)
}

// Read only the decrypted delta and log probabilities. The checked event
// supplies all other metadata, including events with no choices.
func plaintextChunkContent(event *aciEvent) (map[string]string, chunkMeta, error) {
	result := map[string]string{}
	meta := chunkMeta{aci: &event.metadata, FinishReason: event.metadata.finish}
	full := event.fields
	var choices []map[string]json.RawMessage
	if raw, ok := full["choices"]; ok && !IsJSONNull(raw) {
		if err := json.Unmarshal(raw, &choices); err != nil {
			return nil, meta, fmt.Errorf("parse choices array: %w", err)
		}
	}
	if len(choices) == 0 {
		return result, meta, nil
	}
	if raw := choices[0]["logprobs"]; len(raw) > 0 && !IsJSONNull(raw) {
		if err := json.Unmarshal(raw, &meta.Logprobs); err != nil {
			return nil, meta, errors.New("invalid decrypted logprobs")
		}
	}
	deltaRaw, ok := choices[0]["delta"]
	if !ok || IsJSONNull(deltaRaw) {
		return result, meta, nil
	}
	var delta map[string]json.RawMessage
	if err := json.Unmarshal(deltaRaw, &delta); err != nil {
		return nil, meta, fmt.Errorf("parse delta object: %w", err)
	}
	if raw := delta["tool_calls"]; len(raw) > 0 && !IsJSONNull(raw) {
		if err := json.Unmarshal(raw, &meta.ToolCalls); err != nil {
			return nil, meta, errors.New("invalid decrypted tool calls")
		}
	}
	for key, raw := range delta {
		if IsNonEncryptedField(key) {
			continue
		}
		var v string
		if json.Unmarshal(raw, &v) == nil && v != "" {
			result[key] = v
		}
	}
	return result, meta, nil
}

// collectOriginalStringFields snapshots all non-metadata, non-empty string
// fields from delta before decryption. The snapshot is used after
// decryptChatObject to classify fields as originally-encrypted vs plaintext
// (via constant-time compare) and to verify that expected ciphertexts were
// actually decrypted.
func collectOriginalStringFields(delta map[string]json.RawMessage) map[string]string {
	result := make(map[string]string, len(delta))
	for key, raw := range delta {
		if IsNonEncryptedField(key) {
			continue
		}
		var s string
		if json.Unmarshal(raw, &s) != nil || s == "" {
			continue
		}
		result[key] = s
	}
	return result
}

// decryptSSEChunkContent decrypts all encrypted fields from the single choice's
// delta in one SSE JSON chunk and returns them as a map of field name to
// plaintext string, together with metadata from that same decrypted delta.
// The endpoint parameter identifies the proxy route kind (currently only EndpointChat is supported).
func decryptSSEChunkContent(data string, session Decryptor, endpoint EndpointType) (map[string]string, chunkMeta, error) {
	if v2, ok := session.(*ACIv2Session); ok {
		full, err := decryptACIv2Chunk(data, v2, endpoint)
		if err != nil {
			return nil, chunkMeta{}, err
		}
		return plaintextChunkContent(full)
	}
	event, err := readChatEvent(data, session, true)
	if err != nil {
		return nil, chunkMeta{}, err
	}
	var meta chunkMeta
	if raw := event.choice["finish_reason"]; raw != nil {
		if err := json.Unmarshal(raw, &meta.FinishReason); err != nil {
			return nil, meta, errors.New("parse finish reason")
		}
	}
	if raw := event.choice["logprobs"]; event.logprobsChanged && raw != nil {
		if err := json.Unmarshal(raw, &meta.Logprobs); err != nil {
			return nil, meta, errors.New("invalid decrypted logprobs")
		}
	}
	delta := event.delta
	if delta == nil {
		return map[string]string{}, meta, nil
	}
	originalStringFields := event.original
	if raw, ok := delta["tool_calls"]; ok {
		if err := json.Unmarshal(raw, &meta.ToolCalls); err != nil {
			return nil, meta, fmt.Errorf("parse decrypted tool calls: %w", err)
		}
	}

	result := make(map[string]string)
	for key, original := range originalStringFields {
		if IsNonEncryptedField(key) {
			continue
		}
		raw := delta[key]
		var s string
		if json.Unmarshal(raw, &s) != nil || s == "" {
			continue
		}
		if !session.IsEncryptedChunk(original) {
			if !IsNonEncryptedField(key) && session.IsResponseFieldEncrypted(key, endpoint) {
				return nil, chunkMeta{}, fmt.Errorf("%w: delta.%s: expected encrypted string before decryption", ErrDecryptionFailed, key)
			}
			result[key] = s
			continue
		}
		if subtle.ConstantTimeCompare([]byte(original), []byte(s)) == 1 {
			return nil, chunkMeta{}, fmt.Errorf("%w: delta.%s: expected decrypted plaintext, got unchanged ciphertext", ErrDecryptionFailed, key)
		}
		result[key] = s
	}

	return result, meta, nil
}

// DecryptNonStreamResponseForEndpoint decrypts all encrypted string fields in
// an OpenAI-format non-streaming response body for a specific endpoint path.
func DecryptNonStreamResponseForEndpoint(body []byte, session Decryptor, endpoint EndpointType) ([]byte, error) {
	if endpoint == "" {
		return nil, errors.New("decrypt non-stream response: endpoint type is required")
	}
	if _, ok := session.(*ACIv2Session); ok {
		// teep sends every E2EE v2 request with stream=true; a JSON body is
		// not a response to that request.
		return nil, fmt.Errorf("%w: E2EE v2 response is not an SSE stream", ErrDecryptionFailed)
	}

	var full map[string]json.RawMessage
	if err := json.Unmarshal(body, &full); err != nil {
		return nil, fmt.Errorf("parse response JSON: %w", err)
	}

	var changed bool

	// Chat completions: decrypt choices[].message content fields.
	if choicesRaw, ok := full["choices"]; ok {
		c, err := decryptResponseChoices(choicesRaw, session, endpoint)
		if err != nil {
			return nil, err
		}
		if c != nil {
			full["choices"] = c
			changed = true
		}
	}

	// Per-endpoint data[] decryption. Unknown endpoints are rejected here so
	// the allowlist and dispatch are co-located rather than split across two
	// separate guards.
	switch endpoint {
	case EndpointChat, EndpointCompletions:
		// choices[] already handled above; no data[] to decrypt.
	case EndpointImages:
		// Image generation endpoint path: /v1/images/generations.
		if dataRaw, ok := full["data"]; ok {
			d, err := decryptResponseImageData(dataRaw, session, endpoint)
			if err != nil {
				return nil, err
			}
			if d != nil {
				full["data"] = d
				changed = true
			}
		}
	case EndpointEmbeddings:
		// Embeddings endpoint path: /v1/embeddings.
		if dataRaw, ok := full["data"]; ok {
			d, err := decryptResponseEmbeddingsData(dataRaw, session, endpoint)
			if err != nil {
				return nil, err
			}
			if d != nil {
				full["data"] = d
				changed = true
			}
		}
	case EndpointScore:
		// Score endpoint path: /v1/score.
		if dataRaw, ok := full["data"]; ok {
			d, err := decryptResponseScoreData(dataRaw, session, endpoint)
			if err != nil {
				return nil, err
			}
			if d != nil {
				full["data"] = d
				changed = true
			}
		}
	case EndpointRerank:
		// Reranking: decrypt results[] document text and relevance scores.
		// Reranking endpoint path: /v1/rerank.
		if resultsRaw, ok := full["results"]; ok {
			r, err := decryptResponseRerankResults(resultsRaw, session, endpoint)
			if err != nil {
				return nil, err
			}
			if r != nil {
				full["results"] = r
				changed = true
			}
		}
	case EndpointAudio:
		// Audio transcription endpoint path: /v1/audio/transcriptions.
		// This route is multipart and does not use field-level response E2EE,
		// so there is no endpoint-specific body field decryption here.
	default:
		return nil, fmt.Errorf("decrypt non-stream response: unsupported endpoint type %q", endpoint)
	}

	// Top-level score field: decrypt or fail-closed for any endpoint. For full-
	// field sessions (e.g. NearCloud), the policy returns true for unknown leaves
	// on non-score endpoints, so a stray plaintext score field is rejected.
	c, err := decryptJSONValueField(full, EncFieldScore, session, EncFieldScore, EncFieldScore, endpoint)
	if err := setChanged(&changed, c, err); err != nil {
		return nil, err
	}

	if !changed {
		return body, nil
	}
	return json.Marshal(full)
}

// decryptResponseChoices decrypts content fields in choices[].message objects.
// Returns the rewritten choices JSON, or nil if nothing was decrypted.
func decryptResponseChoices(choicesRaw json.RawMessage, session Decryptor, endpoint EndpointType) (json.RawMessage, error) {
	var choices []map[string]json.RawMessage
	if err := json.Unmarshal(choicesRaw, &choices); err != nil {
		return nil, fmt.Errorf("parse choices: %w", err)
	}

	changed := false
	for i, choice := range choices {
		if endpoint == EndpointCompletions {
			c, err := decryptCompletionChoice(choice, session, i)
			if err := setChanged(&changed, c, err); err != nil {
				return nil, err
			}
			continue
		}
		msgRaw, ok := choice["message"]
		if !ok {
			continue
		}
		var msg map[string]json.RawMessage
		if err := json.Unmarshal(msgRaw, &msg); err != nil {
			return nil, fmt.Errorf("parse choice[%d].message: %w", i, err)
		}

		c, err := decryptChatObject(msg, session, fmt.Sprintf("choice[%d].message", i), endpoint)
		if err != nil {
			return nil, err
		}
		// Check any encrypted logprobs leaf rather than only content[].token.
		// Providers can encrypt only a subset of logprobs leaves.
		// Chat completions endpoint path: /v1/chat/completions or /api/v1/chat/completions
		if anyLogprobsLeafEncrypted(session, endpoint) {
			if lc, err := decryptChoiceLogprobs(choices[i], session, fmt.Sprintf("choice[%d]", i), endpoint); err != nil {
				return nil, err
			} else if lc {
				c = true
			}
		}
		if !c {
			continue
		}

		msgOut, _ := json.Marshal(msg) //nolint:errchkjson // re-marshaling previously-unmarshaled JSON
		choices[i]["message"] = msgOut
		changed = true
	}

	if !changed {
		return nil, nil
	}
	out, _ := json.Marshal(choices) //nolint:errchkjson // re-marshaling previously-unmarshaled JSON
	return out, nil
}

// imageEncryptedFields lists the policy-path constants for fields in an images
// response data item that the NearCloud inference-proxy encrypts with the E2EE
// session key. The values double as both JSON field names and policy paths.
var imageEncryptedFields = []string{EncFieldB64JSON, EncFieldRevisedPrompt}

// functionObjectFields lists the string-valued fields of an OpenAI function
// call object (tool_calls[].function and function_call) that are encrypted
// end-to-end. Both the encryption (nearcloud.go) and decryption (relay.go)
// paths iterate this slice so that field coverage stays in sync.
var functionObjectFields = []string{"name", "arguments"}

// decryptResponseImageData decrypts encrypted fields in data[] items of an
// images generation response. Returns the rewritten data JSON, or nil if
// nothing was decrypted.
// Image generation endpoint path: /v1/images/generations.
func decryptResponseImageData(dataRaw json.RawMessage, session Decryptor, endpoint EndpointType) (json.RawMessage, error) {
	out, changed, err := decryptJSONArrayObjects(dataRaw, true, "parse data as image array", func(i int, item map[string]json.RawMessage) (bool, error) {
		itemChanged := false
		for _, field := range imageEncryptedFields {
			c, err := decryptMaybeEncryptedStringField(item, field, session, fmt.Sprintf("data[%d]", i), field, endpoint)
			if err != nil {
				return false, err
			}
			if c {
				itemChanged = true
			}
		}
		return itemChanged, nil
	})
	if err != nil {
		return nil, err
	}
	if !changed {
		return nil, nil
	}
	return out, nil
}

// decryptResponseDataArrayField decrypts a single named JSON-value field in
// each data[] item of an OpenAI endpoint response. Requires the field to be
// present in every data[] object. Returns nil when no items contain the
// field or nothing changes. parseContext is used in error messages when the
// data array cannot be parsed (e.g. "parse data as embeddings array").
func decryptResponseDataArrayField(dataRaw json.RawMessage, fieldName, parseContext, policyPath string, session Decryptor, endpoint EndpointType) (json.RawMessage, error) {
	// Pre-compute once; policyPath, session, and endpoint are fixed across all items.
	requiresEncrypted := session.IsResponseFieldEncrypted(policyPath, endpoint)
	sawField := false
	out, changed, err := decryptJSONArrayObjects(dataRaw, true, parseContext, func(i int, item map[string]json.RawMessage) (bool, error) {
		raw, ok := item[fieldName]
		if !ok {
			return false, fmt.Errorf("data[%d].%s: missing", i, fieldName)
		}
		sawField = true
		if IsJSONNull(raw) {
			// NearAI skips null values during encryption. Treat null as absent.
			return false, nil
		}
		fieldCtx := fmt.Sprintf("data[%d].%s", i, fieldName)
		if err := refuseEmptyEncryptedValue(raw, requiresEncrypted, fieldCtx); err != nil {
			return false, err
		}
		plaintext, err := DecryptFieldOrSkip(raw, session, requiresEncrypted, fieldCtx)
		if err != nil {
			return false, err
		}
		if plaintext == nil {
			return false, nil
		}
		item[fieldName] = applyDecryptedJSON(plaintext)
		return true, nil
	})
	if err != nil {
		return nil, err
	}
	if !sawField || !changed {
		return nil, nil
	}
	return out, nil
}

// decryptResponseEmbeddingsData decrypts encrypted embedding vectors in data[] items.
// Each embedding is stored as an encrypted JSON string that deserialises to a float array.
// Returns the rewritten data JSON, or nil if nothing was decrypted.
// Embeddings endpoint path: /v1/embeddings.
func decryptResponseEmbeddingsData(dataRaw json.RawMessage, session Decryptor, endpoint EndpointType) (json.RawMessage, error) {
	return decryptResponseDataArrayField(dataRaw, EncFieldEmbedding, "parse data as embeddings array", EncFieldEmbedding, session, endpoint)
}

// decryptResponseRerankResults decrypts the document text and relevance score
// of each results[] item of a reranking response. Returns the rewritten results
// JSON, or nil if nothing was decrypted.
// Reranking endpoint path: /v1/rerank.
func decryptResponseRerankResults(resultsRaw json.RawMessage, session Decryptor, endpoint EndpointType) (json.RawMessage, error) {
	// The document text policy is fixed across all items.
	requiresEncrypted := session.IsResponseFieldEncrypted(EncFieldRerankDocumentText, endpoint)
	out, changed, err := decryptJSONArrayObjects(resultsRaw, true, "parse results", func(i int, item map[string]json.RawMessage) (bool, error) {
		docChanged, err := decryptRerankDocument(item, i, requiresEncrypted, session, endpoint)
		if err != nil {
			return false, err
		}
		scoreChanged, err := decryptRerankScore(item, i, session, endpoint)
		if err != nil {
			return false, err
		}
		return docChanged || scoreChanged, nil
	})
	if err != nil {
		return nil, err
	}
	if !changed {
		return nil, nil
	}
	return out, nil
}

// decryptRerankScore decrypts results[i].relevance_score. NEAR E2EE version 3
// encrypts the score as a JSON number. When the session requires the score
// encrypted, a missing, null or empty score fails, and so does a decrypted
// value that is not a number: json.Unmarshal accepts null into a float64
// without an error, so null is refused before the number check. Each of these
// errors wraps ErrDecryptionFailed.
func decryptRerankScore(item map[string]json.RawMessage, i int, session Decryptor, endpoint EndpointType) (bool, error) {
	fieldCtx := fmt.Sprintf("results[%d].relevance_score", i)
	raw, ok := item["relevance_score"]
	if session.IsResponseFieldEncrypted(EncFieldRerankRelevanceScore, endpoint) && (!ok || IsJSONNull(raw)) {
		return false, fmt.Errorf("%w: %s: missing", ErrDecryptionFailed, fieldCtx)
	}
	changed, err := decryptJSONValueField(item, "relevance_score", session, fieldCtx, EncFieldRerankRelevanceScore, endpoint)
	if err != nil || !changed {
		return changed, err
	}
	var score float64
	if IsJSONNull(item["relevance_score"]) || json.Unmarshal(item["relevance_score"], &score) != nil {
		return false, fmt.Errorf("%w: %s: decrypted value is not a number", ErrDecryptionFailed, fieldCtx)
	}
	return true, nil
}

// decryptRerankDocument decrypts item["document"].text of results[i] in place.
func decryptRerankDocument(item map[string]json.RawMessage, i int, requiresEncrypted bool, session Decryptor, endpoint EndpointType) (bool, error) {
	docRaw, ok := item["document"]
	if !ok {
		return false, fmt.Errorf("results[%d].document: missing", i)
	}
	if IsJSONNull(docRaw) {
		// NearAI only encrypts document.text when document is an object.
		// Null document is treated as absent and passed through.
		return false, nil
	}
	if !jsonRawStartsWithToken(docRaw, '{') {
		if requiresEncrypted {
			return false, fmt.Errorf("results[%d].document: expected object", i)
		}
		return false, nil
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(docRaw, &doc); err != nil {
		return false, fmt.Errorf("parse results[%d].document: %w", i, err)
	}
	if _, ok := doc["text"]; !ok {
		if requiresEncrypted {
			return false, fmt.Errorf("results[%d].document.text: missing", i)
		}
		return false, nil
	}
	// decryptMaybeEncryptedStringField handles null text (returns false, nil) and
	// updates doc["text"] in place on success.
	c, err := decryptMaybeEncryptedStringField(doc, "text", session, fmt.Sprintf("results[%d].document", i), EncFieldRerankDocumentText, endpoint)
	if err != nil || !c {
		return false, err
	}
	docOut, err := json.Marshal(doc)
	if err != nil {
		return false, fmt.Errorf("results[%d].document: %w", i, err)
	}
	item["document"] = docOut
	return true, nil
}

// decryptResponseScoreData processes score fields in data[] items of a score response.
// It decrypts encrypted score strings when present; if the score is plaintext,
// the session policy determines whether plaintext is allowed.
// Returns the rewritten data JSON, or nil if nothing was decrypted.
// Score endpoint path: /v1/score.
func decryptResponseScoreData(dataRaw json.RawMessage, session Decryptor, endpoint EndpointType) (json.RawMessage, error) {
	return decryptResponseDataArrayField(dataRaw, EncFieldScore, "parse data as score array", EncFieldScoreData, session, endpoint)
}

const (
	// MaxNonStreamResponseBytes bounds a reassembled non-stream response.
	MaxNonStreamResponseBytes = 10 << 20
	// NEAR hex encoding and SSE framing require more space than the final JSON.
	maxReassemblyInputBytes = 32 << 20
)

// ReassembleNonStream reads an SSE stream (forced by E2EE), decrypts each
// chunk, and reassembles the result into a single non-streaming OpenAI response.
// Handles tool_calls and finish_reason from delta chunks. Returns the assembled
// JSON and token throughput stats.
// The endpoint parameter identifies the proxy route kind (currently only EndpointChat is supported).
// Actual provider paths: /v1/chat/completions (NearCloud) or /api/v1/chat/completions (Venice).
func ReassembleNonStream(body io.Reader, session Decryptor, endpoint EndpointType) ([]byte, StreamStats, error) {
	return reassembleBounded(body, session, endpoint, maxReassemblyInputBytes)
}

func reassembleBounded(body io.Reader, session Decryptor, endpoint EndpointType, limit int64) ([]byte, StreamStats, error) {
	limited := &io.LimitedReader{R: body, N: limit + 1}
	result, stats, err := reassembleNonStream(limited, session, endpoint)
	if limited.N == 0 {
		sizeErr := fmt.Errorf("reassembly input exceeds %d bytes", limit)
		// Scanner read-ahead can reach the limit while processing an
		// earlier complete event. Preserve its authentication failure.
		if errors.Is(err, ErrDecryptionFailed) {
			return nil, stats, errors.Join(sizeErr, err)
		}
		return nil, stats, sizeErr
	}
	if err != nil {
		return nil, stats, err
	}
	if len(result) > MaxNonStreamResponseBytes {
		return nil, stats, errors.New("reassembled response exceeds 10 MiB")
	}
	return result, stats, nil
}

func reassembleNonStream(body *io.LimitedReader, session Decryptor, endpoint EndpointType) ([]byte, StreamStats, error) {
	scanner, cleanup := newSSEScanner(body, body.N-1)
	defer cleanup()

	fields := make(map[string]*strings.Builder)
	toolCalls := make(map[int]*reassembledToolCall)
	var logprobs map[string][]json.RawMessage
	var finishReason string
	var lastData string
	var responseMeta responseMetadata
	var stats StreamStats
	var firstChunk time.Time
	seenDone := false

	for scanner.Scan() {
		line := scanner.Text()
		ignore, err := CheckStreamLine(line, session)
		if err != nil {
			return nil, stats, err
		}
		if ignore {
			continue
		}
		data, isData := SSEData(line)
		if !isData {
			continue
		}
		if data == "[DONE]" {
			stats.EndMarkerSeen = true
			if err := FinishSSE(scanner); err != nil {
				return nil, stats, fmt.Errorf("reassemble completion: %w", err)
			}
			seenDone = true
			break
		}

		decrypted, meta, err := decryptSSEChunkContent(data, session, endpoint)
		if err != nil {
			return nil, stats, fmt.Errorf("reassemble: %w", err)
		}
		stats.recordEvent(data, meta.aci, &firstChunk)
		if meta.aci != nil {
			responseMeta = meta.aci.responseMetadata
		} else {
			lastData = data
		}
		for k, v := range decrypted {
			b, ok := fields[k]
			if !ok {
				b = &strings.Builder{}
				fields[k] = b
			}
			b.WriteString(v)
		}

		if meta.Logprobs != nil && logprobs == nil {
			logprobs = make(map[string][]json.RawMessage)
		}
		for name, entries := range meta.Logprobs {
			if logprobs[name] == nil && entries != nil {
				logprobs[name] = entries
				continue
			}
			logprobs[name] = append(logprobs[name], entries...)
		}
		for _, tc := range meta.ToolCalls {
			if err := mergeToolCallDelta(toolCalls, tc); err != nil {
				return nil, stats, fmt.Errorf("reassemble: %w", err)
			}
		}
		if meta.FinishReason != "" {
			finishReason = meta.FinishReason
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, stats, fmt.Errorf("reassemble: scanner: %w", err)
	}

	if err := CheckSSEEndMarker(session, endpoint, seenDone); err != nil {
		return nil, stats, err
	}

	if stats.Chunks == 0 {
		return nil, stats, errors.New("reassemble: no SSE chunks received")
	}
	if lastData != "" {
		if err := json.Unmarshal([]byte(lastData), &responseMeta); err != nil {
			return nil, stats, fmt.Errorf("reassemble: parse metadata from last chunk: %w", err)
		}
	}

	msg := make(map[string]any, len(fields)+2)
	msg["role"] = "assistant"
	for k, b := range fields {
		msg[k] = b.String()
	}
	// An OpenAI chat message always has a content key; it is null when the
	// model sent no text, for example in a response with only tool calls.
	if _, ok := msg["content"]; !ok {
		msg["content"] = nil
	}
	if len(toolCalls) > 0 {
		msg["tool_calls"] = sortedToolCalls(toolCalls)
	}

	if finishReason == "" {
		finishReason = "stop"
	}

	choice := map[string]any{"index": 0, "message": msg, "finish_reason": finishReason}
	if aci, ok := session.(*ACIv2Session); ok && aci.IsV21() && aci.v21.choiceIndex != nil {
		choice["index"] = *aci.v21.choiceIndex
	}
	if logprobs != nil {
		choice["logprobs"] = logprobs
	}
	resp := map[string]any{
		"id":      responseMeta.ID,
		"object":  "chat.completion",
		"created": responseMeta.Created,
		"model":   responseMeta.Model,
		"choices": []map[string]any{choice},
	}

	result, err := json.Marshal(resp)
	return result, stats, err
}

// reassembledToolCall accumulates a single tool call from streaming deltas.
type reassembledToolCall struct {
	ID       string                  `json:"id"`
	Type     string                  `json:"type"`
	Function reassembledToolCallFunc `json:"function"`
}

type reassembledToolCallFunc struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

// chunkMeta holds tool calls and finish metadata from a decrypted SSE chunk.
type chunkMeta struct {
	aci          *aciMetadata
	Logprobs     map[string][]json.RawMessage
	ToolCalls    []json.RawMessage
	FinishReason string
}

// toolCallDelta is the streaming delta format for a single tool call entry.
type toolCallDelta struct {
	ID       string `json:"id,omitempty"`
	Type     string `json:"type,omitempty"`
	Index    *int   `json:"index"`
	Function *struct {
		Name      string `json:"name,omitempty"`
		Arguments string `json:"arguments,omitempty"`
	} `json:"function,omitempty"`
}

// mergeToolCallDelta merges a streaming tool_call delta into the accumulated
// tool calls map, keyed by index. Arguments are concatenated across chunks.
func mergeToolCallDelta(calls map[int]*reassembledToolCall, raw json.RawMessage) error {
	var d toolCallDelta
	if _, _, err := jsonstrict.UnmarshalWarn(raw, &d, "e2ee SSE data"); err != nil {
		return fmt.Errorf("parse tool_call delta: %w", err)
	}
	if d.Index == nil {
		return errors.New("tool_call delta missing required index field")
	}
	idx := *d.Index
	tc, ok := calls[idx]
	if !ok {
		tc = &reassembledToolCall{}
		calls[idx] = tc
	}
	if d.ID != "" {
		tc.ID = d.ID
	}
	if d.Type != "" {
		tc.Type = d.Type
	}
	if d.Function != nil {
		if d.Function.Name != "" {
			tc.Function.Name = d.Function.Name
		}
		tc.Function.Arguments += d.Function.Arguments
	}
	return nil
}

// sortedToolCalls returns the accumulated tool calls sorted by index.
func sortedToolCalls(calls map[int]*reassembledToolCall) []reassembledToolCall {
	indices := make([]int, 0, len(calls))
	for idx := range calls {
		indices = append(indices, idx)
	}
	sort.Ints(indices)
	result := make([]reassembledToolCall, 0, len(calls))
	for _, idx := range indices {
		result = append(result, *calls[idx])
	}
	return result
}

// A relay can write successful content immediately. Return terminal
// error output to the transport so it can retire the failed authorization
// before a client write blocks. A zero status means SSE has already begun.
type relayError struct {
	error
	status  int
	message string
}

func (f *relayError) Unwrap() error { return f.error }

// WriteRelayError emits only the fixed public diagnostic selected by the
// relay. Use the original writer after the transport finishes invalidation.
func WriteRelayError(w http.ResponseWriter, err error) {
	failure, ok := errors.AsType[*relayError](err)
	if !ok {
		return
	}
	if failure.status != 0 {
		http.Error(w, failure.message, failure.status)
		return
	}
	// The relay checked this capability before starting the stream.
	if flusher, ok := w.(http.Flusher); ok {
		WriteSSEError(w, flusher, failure.message)
	} else {
		slog.Error("stream error delivery requires a flusher")
	}
}

// RelayStream reads an SSE stream from body, decrypts chunks when session is
// non-nil, and writes the decrypted SSE lines to w. Returns token throughput
// stats and a non-nil error: ErrDecryptionFailed on decryption failure,
// ErrRelayFailed on other terminal failures.
// The endpoint parameter identifies the proxy route kind (currently only EndpointChat is supported).
func RelayStream(ctx context.Context, w http.ResponseWriter, body io.Reader, session Decryptor, endpoint EndpointType) (StreamStats, error) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		return StreamStats{}, &relayError{fmt.Errorf("%w: streaming not supported", ErrRelayFailed), http.StatusInternalServerError, "streaming not supported"}
	}

	scanner, cleanup := NewSSEScanner(body)
	defer cleanup()

	if !scanner.Scan() {
		if err := scanner.Err(); err != nil {
			return StreamStats{}, &relayError{fmt.Errorf("%w: %w", ErrRelayFailed, err), http.StatusBadGateway, "upstream stream error"}
		}
		return StreamStats{}, &relayError{fmt.Errorf("%w: empty upstream stream", ErrRelayFailed), http.StatusBadGateway, "empty upstream stream"}
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	var stats StreamStats
	var firstChunk time.Time
	var decryptErr error

	process := func(line string) bool {
		ignore, err := CheckStreamLine(line, session)
		if err != nil {
			decryptErr = &relayError{fmt.Errorf("%w: %w", ErrRelayFailed, err), 0, "upstream stream failed"}
			return true
		}
		if ignore {
			return false
		}
		if data, ok := SSEData(line); ok && data == "[DONE]" {
			stats.EndMarkerSeen = true
			if err := FinishSSE(scanner); err != nil {
				decryptErr = &relayError{fmt.Errorf("%w: SSE completion: %w", ErrRelayFailed, err), 0, "stream completion failed"}
				return true
			}
		}
		done, written, meta, derr := relaySSELine(ctx, w, flusher, line, session, endpoint)
		if derr != nil {
			decryptErr = derr
		} else if line != "" {
			stats.Forwarded++
		}
		if !done {
			if data, ok := SSEData(line); ok && data != "[DONE]" {
				stats.recordEvent(data, meta, &firstChunk)
				notifyChunk(ctx, written)
			}
		}
		return done
	}

	if process(scanner.Text()) {
		return stats, decryptErr
	}
	for scanner.Scan() {
		if process(scanner.Text()) {
			return stats, decryptErr
		}
	}

	if err := scanner.Err(); err != nil {
		return stats, fmt.Errorf("%w: %w", ErrRelayFailed, err)
	}
	if err := CheckSSEEndMarker(session, endpoint, false); err != nil {
		return stats, &relayError{fmt.Errorf("%w: %w", ErrRelayFailed, err), 0, "stream completion failed"}
	}
	return stats, decryptErr
}

// relaySSELine writes one SSE line, decrypting its payload when required.
// done ends the stream; written counts plaintext payload bytes. Any processing
// error is terminal, and cryptographic failures also wrap ErrDecryptionFailed.
// The endpoint identifies the proxy route kind; only EndpointChat is supported.
func relaySSELine(ctx context.Context, w http.ResponseWriter, flusher http.Flusher, line string, session Decryptor, endpoint EndpointType) (done bool, written int, meta *aciMetadata, err error) {
	data, isData := SSEData(line)
	if !isData {
		fmt.Fprintf(w, "%s\n", line)
		flusher.Flush()
		return false, 0, nil, nil
	}

	if data == "[DONE]" {
		fmt.Fprintf(w, "data: [DONE]\n\n")
		flusher.Flush()
		return true, 0, nil, nil
	}

	if session == nil {
		fmt.Fprintf(w, "data: %s\n\n", data)
		flusher.Flush()
		return false, len(data), nil, nil
	}

	decrypted, meta, err := decryptStreamEvent(data, session, endpoint)
	if err != nil {
		slog.ErrorContext(ctx, "SSE response processing failed", "err", err)
		return true, 0, nil, &relayError{fmt.Errorf("%w: %w", ErrRelayFailed, err), 0, "stream response processing failed"}
	}

	fmt.Fprintf(w, "data: %s\n\n", decrypted)
	flusher.Flush()
	return false, len(decrypted), meta, nil
}

// RelayReassembledNonStream reads an SSE stream from the E2EE upstream,
// decrypts each chunk, and writes a single non-streaming JSON response.
// Returns token throughput stats and a non-nil error wrapping
// ErrDecryptionFailed on decryption failure.
// The endpoint parameter identifies the proxy route kind (currently only EndpointChat is supported).
func RelayReassembledNonStream(ctx context.Context, w http.ResponseWriter, body io.Reader, session Decryptor, endpoint EndpointType) (StreamStats, error) {
	result, stats, err := ReassembleNonStream(body, session, endpoint)
	if err != nil {
		return stats, &relayError{fmt.Errorf("%w: %w", ErrRelayFailed, err), http.StatusBadGateway, "response reassembly failed"}
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(result)
	return stats, nil
}

// RelayNonStreamForEndpoint reads a non-streaming JSON response from body,
// decrypts endpoint-specific content fields if session is non-nil, and writes
// the result to w. The endpoint parameter identifies the proxy route kind
// (chat, embeddings, images, etc.); actual provider paths are documented
// in DecryptNonStreamResponseForEndpoint.
func RelayNonStreamForEndpoint(ctx context.Context, w http.ResponseWriter, body io.Reader, session Decryptor, endpoint EndpointType) (StreamStats, error) {
	responseBody, err := io.ReadAll(io.LimitReader(body, MaxNonStreamResponseBytes+1))
	if err != nil {
		return StreamStats{}, &relayError{fmt.Errorf("%w: %w", ErrRelayFailed, err), http.StatusBadGateway, "failed to read upstream response"}
	}

	if len(responseBody) > MaxNonStreamResponseBytes {
		return StreamStats{}, &relayError{fmt.Errorf("%w: upstream response exceeds 10 MiB", ErrRelayFailed), http.StatusBadGateway, "upstream response exceeds size limit"}
	}

	if session == nil {
		if w.Header().Get("Content-Type") == "" {
			w.Header().Set("Content-Type", "application/json")
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(responseBody)
		return StreamStats{}, nil
	}

	decrypted, err := DecryptNonStreamResponseForEndpoint(responseBody, session, endpoint)
	if err != nil {
		slog.ErrorContext(ctx, "non-stream decryption failed", "err", err)
		return StreamStats{}, &relayError{fmt.Errorf("%w: %w", ErrRelayFailed, err), http.StatusBadGateway, "response decryption failed"}
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(decrypted)
	return StreamStats{}, nil
}
