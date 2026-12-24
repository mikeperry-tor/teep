package e2ee

import (
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strconv"
	"unicode/utf8"

	"github.com/13rac1/teep/internal/jsonstrict"
	"github.com/cyberphone/json-canonicalization/go/src/webpki.org/jsoncanonicalizer"
)

// DecryptResponseObject checks the original bytes of one v2.1 chat object
// before changing any fields. Only a fully authenticated object and the
// fields decrypted from it can reach a client (§10.6).
func (s *ACIv2Session) DecryptResponseObject(raw []byte, stream bool) (map[string]json.RawMessage, error) {
	if !s.IsV21() || s.v21.sealed == "" || stream != s.v21.stream {
		return nil, fmt.Errorf("%w: unexpected E2EE v2.1 response kind", ErrDecryptionFailed)
	}
	if err := ValidateACIJSON(raw); err != nil {
		return nil, fmt.Errorf("%w: invalid E2EE v2.1 object: %w", ErrDecryptionFailed, err)
	}
	var full map[string]json.RawMessage
	if json.Unmarshal(raw, &full) != nil || !s.verifyV21MAC(full) {
		return nil, fmt.Errorf("%w: invalid E2EE v2.1 response MAC", ErrDecryptionFailed)
	}
	before := s.decrypted
	if err := s.decryptV21Chat(full); err != nil {
		s.decrypted = before
		return nil, fmt.Errorf("%w: E2EE v2.1: %w", ErrDecryptionFailed, err)
	}
	return full, nil
}

func (s *ACIv2Session) verifyV21MAC(full map[string]json.RawMessage) bool {
	var tag string
	if json.Unmarshal(full["e2ee_mac"], &tag) != nil || len(tag) != 64 {
		return false
	}
	delete(full, "e2ee_mac")
	payload, err := json.Marshal(full)
	if err != nil {
		return false
	}
	canonical, err := jsoncanonicalizer.Transform(payload)
	if err != nil {
		return false
	}
	key, err := hkdf.Key(sha256.New, s.v21.secret, nil, v21MACInfo, 32)
	if err != nil {
		return false
	}
	defer clear(key)
	mac := hmac.New(sha256.New, key)
	mac.Write(canonical)
	expected := hex.AppendEncode(nil, mac.Sum(nil))
	return subtle.ConstantTimeCompare(expected, []byte(tag)) == 1
}

func (s *ACIv2Session) decryptV21Chat(full map[string]json.RawMessage) error {
	if _, ok := full["error"]; ok {
		return errors.New("upstream error object")
	}
	var id string
	if json.Unmarshal(full["id"], &id) != nil || id == "" {
		return errors.New("missing chat response id")
	}
	if s.responseID != nil && *s.responseID != id {
		return errors.New("changed stream response id")
	}
	// The only supported endpoint is chat. Do not pass through embedding
	// data as a chat response, even if it has a valid MAC.
	if raw, ok := full["data"]; ok {
		var data []json.RawMessage
		if json.Unmarshal(raw, &data) != nil || data == nil || len(data) != 0 {
			return errors.New("unexpected chat response data")
		}
	}
	var choices []map[string]json.RawMessage
	if raw, ok := full["choices"]; ok {
		if json.Unmarshal(raw, &choices) != nil || choices == nil || len(choices) > 1 {
			return errors.New("invalid chat choices")
		}
	}
	if len(choices) > 0 {
		index := ACIv21Index(choices[0]["index"], 0)
		if s.v21.choiceIndex != nil && *s.v21.choiceIndex != index {
			return errors.New("changed stream choice index")
		}
		updates := make(map[uint64]v21ToolIdentity)
		if err := s.decryptV21Choice(choices[0], id, index, updates); err != nil {
			return err
		}
		out, err := json.Marshal(choices)
		if err != nil {
			return errors.New("cannot encode decrypted choices")
		}
		full["choices"] = out
		// Publish the identities only after every field in this event passed.
		if s.v21.stream {
			size, err := s.v21.toolIdentitySize(updates, MaxNonStreamResponseBytes)
			if err != nil {
				return err
			}
			s.v21.toolBytes = size
			s.v21.choiceIndex = &index
			if s.v21.tools == nil {
				s.v21.tools = updates
			} else {
				maps.Copy(s.v21.tools, updates)
			}
		}
	}
	if s.responseID == nil {
		s.responseID = &id
	}
	return nil
}

func (s *ACIv2Session) decryptV21Choice(choice map[string]json.RawMessage, id string, index uint64, updates map[uint64]v21ToolIdentity) error {
	if choice == nil {
		return errors.New("invalid choice")
	}
	part, other := "message", "delta"
	if s.v21.stream {
		part, other = other, part
	}
	if choice["text"] != nil || choice[other] != nil {
		return errors.New("unexpected chat field")
	}
	choice["index"] = strconv.AppendUint(nil, index, 10)
	prefix := fmt.Sprintf("choices.%d.", index)
	if err := s.decryptV21Value(choice, "logprobs", prefix+"logprobs", id); err != nil {
		return err
	}
	raw := choice[part]
	if raw == nil || IsJSONNull(raw) {
		return nil
	}
	var message map[string]json.RawMessage
	if json.Unmarshal(raw, &message) != nil {
		return errors.New("invalid chat message")
	}
	prefix += part + "."
	for key, value := range message {
		if IsJSONNull(value) {
			continue
		}
		var err error
		switch {
		case aciv2ResponseField(key) || key == "refusal":
			err = s.decryptV21Value(message, key, prefix+key, id)
		case key == "role":
			var role string
			if json.Unmarshal(value, &role) != nil {
				return errors.New("invalid role")
			}
		case key == "tool_calls":
			message[key], err = s.decryptV21Tools(value, prefix, id, updates)
		case key == "audio" && !s.v21.stream:
			message[key], err = s.decryptV21Nested(value, "data", prefix+"audio.data", id)
		default:
			return errors.New("unsupported chat message field")
		}
		if err != nil {
			return err
		}
	}
	out, err := json.Marshal(message)
	if err != nil {
		return errors.New("cannot encode decrypted message")
	}
	choice[part] = out
	return nil
}

type v21ToolIdentity struct {
	id, name              string
	hasType, hasArguments bool
}

func (identity v21ToolIdentity) complete() bool {
	return identity.hasType && identity.hasArguments && identity.name != "" && identity.id != ""
}

func (k *aciV21Keys) checkCompletedTools() error {
	for _, identity := range k.tools {
		if !identity.complete() {
			return fmt.Errorf("%w: incomplete ACI v2.1 tool call", ErrDecryptionFailed)
		}
	}
	return nil
}

// Streaming keeps tool identities across events to detect conflicting
// fragments. Limit this buffered part of the response, independently of
// the total stream length. Count each uint64 index once, even for calls
// that have supplied only argument fragments.
func (k *aciV21Keys) toolIdentitySize(updates map[uint64]v21ToolIdentity, limit int) (int, error) {
	size := k.toolBytes
	for index, next := range updates {
		previous, exists := k.tools[index]
		if !exists {
			size += 8
		}
		size += len(next.id) + len(next.name) - len(previous.id) - len(previous.name)
		if size > limit {
			return 0, errors.New("buffered tool identities exceed response limit")
		}
	}
	return size, nil
}

// A streaming delta can supply each member separately. Only function
// arguments have an encryption path in §10.5.
type v21ResponseCall struct {
	Function *struct {
		Name      string          `json:"name,omitempty"`
		Arguments json.RawMessage `json:"arguments,omitempty"`
	} `json:"function,omitempty"`
	ID    string          `json:"id,omitempty"`
	Type  *string         `json:"type,omitempty"`
	Index json.RawMessage `json:"index,omitempty"`
}

func (call v21ResponseCall) identity(previous v21ToolIdentity, stream bool) (v21ToolIdentity, error) {
	if call.Type != nil && *call.Type != "function" {
		return previous, errors.New("unsupported tool call type")
	}
	var name string
	var arguments bool
	if call.Function != nil {
		name = call.Function.Name
		arguments = len(call.Function.Arguments) > 0 && !IsJSONNull(call.Function.Arguments)
	}
	if !arguments && name == "" && call.ID == "" && call.Type == nil {
		return previous, errors.New("empty tool call")
	}
	if call.ID != "" {
		if previous.id != "" && previous.id != call.ID {
			return previous, errors.New("changed tool call id")
		}
		previous.id = call.ID
	}
	if name != "" {
		if previous.name != "" && previous.name != name {
			return previous, errors.New("changed tool function name")
		}
		previous.name = name
	}
	previous.hasType = previous.hasType || call.Type != nil
	previous.hasArguments = previous.hasArguments || arguments
	if !stream && !previous.complete() {
		return previous, errors.New("incomplete buffered function call")
	}
	return previous, nil
}

func (s *ACIv2Session) decryptV21Tools(raw json.RawMessage, prefix, id string, updates map[uint64]v21ToolIdentity) (json.RawMessage, error) {
	var calls []json.RawMessage
	if json.Unmarshal(raw, &calls) != nil {
		return nil, errors.New("invalid tool calls")
	}
	for i, rawCall := range calls {
		var call v21ResponseCall
		unknown, _, err := jsonstrict.Unmarshal(rawCall, &call)
		if err != nil || len(unknown) > 0 {
			return nil, errors.New("invalid function call")
		}
		index := ACIv21Index(call.Index, i)
		if _, dup := updates[index]; dup {
			return nil, errors.New("duplicate tool call index")
		}
		identity, err := call.identity(s.v21.tools[index], s.v21.stream)
		if err != nil {
			return nil, err
		}
		updates[index] = identity
		if s.v21.stream || len(call.Index) > 0 {
			call.Index = strconv.AppendUint(nil, index, 10)
		}
		if call.Function != nil && len(call.Function.Arguments) > 0 {
			field := fmt.Sprintf("%stool_calls.%d.function.arguments", prefix, index)
			args := map[string]json.RawMessage{"arguments": call.Function.Arguments}
			if err := s.decryptV21Value(args, "arguments", field, id); err != nil {
				return nil, err
			}
			call.Function.Arguments = args["arguments"]
		}
		calls[i], err = json.Marshal(call)
		if err != nil {
			return nil, errors.New("cannot encode decrypted function call")
		}
	}
	return json.Marshal(calls)
}

func (s *ACIv2Session) decryptV21Nested(raw json.RawMessage, key, field, id string) (json.RawMessage, error) {
	var obj map[string]json.RawMessage
	if json.Unmarshal(raw, &obj) != nil {
		return nil, errors.New("invalid nested field")
	}
	if err := s.decryptV21Value(obj, key, field, id); err != nil {
		return nil, err
	}
	return json.Marshal(obj)
}

func (s *ACIv2Session) decryptV21Value(obj map[string]json.RawMessage, key, field, id string) error {
	raw := obj[key]
	if raw == nil || IsJSONNull(raw) {
		return nil
	}
	var ciphertext string
	if json.Unmarshal(raw, &ciphertext) != nil {
		return errors.New("expected encrypted string")
	}
	plain, err := s.openV21(ciphertext, field, id)
	if err != nil {
		return fmt.Errorf("cannot decrypt %s", field)
	}
	defer clear(plain)
	if key == "logprobs" {
		if err := ValidateACIJSON(plain); err != nil || !validV21Logprobs(plain) {
			return errors.New("invalid encrypted log probabilities")
		}
		obj[key] = append(json.RawMessage(nil), plain...)
	} else {
		if !utf8.Valid(plain) {
			return errors.New("invalid UTF-8 in response field")
		}
		out, err := json.Marshal(string(plain))
		if err != nil {
			return errors.New("cannot encode decrypted string")
		}
		obj[key] = out
	}
	s.decrypted++
	return nil
}

// Reassembly concatenates the token arrays in the chat logprobs object.
// Validate the same shape before delivering a streaming event.
func validV21Logprobs(raw []byte) bool {
	var fields map[string][]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil || fields == nil {
		return false
	}
	for name, entries := range fields {
		if name != "content" && name != "refusal" {
			return false
		}
		for _, entry := range entries {
			if !validV21Token(entry, true) {
				return false
			}
		}
	}
	return true
}

func validV21Token(entry json.RawMessage, allowTop bool) bool {
	var token struct {
		Token       *string           `json:"token"`
		Probability float64           `json:"logprob,omitempty"`
		Bytes       []*int            `json:"bytes,omitempty"`
		Top         []json.RawMessage `json:"top_logprobs,omitempty"`
	}
	unknown, _, err := jsonstrict.Unmarshal(entry, &token)
	if err != nil || len(unknown) > 0 || token.Token == nil || (!allowTop && token.Top != nil) {
		return false
	}
	for _, b := range token.Bytes {
		if b == nil || *b < 0 || *b > 255 {
			return false
		}
	}
	for _, top := range token.Top {
		if !validV21Token(top, false) {
			return false
		}
	}
	return true
}
