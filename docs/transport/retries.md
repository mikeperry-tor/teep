# Inference retry contracts

Teep runs inference through two proxy paths with different retry behavior:

- **TLS-binding providers** (`neardirect`, `nearcloud`, `tinfoil_v3_cloud`,
  `tinfoil_v3_direct`, `phalacloud`) use the shared authorized-inference loop in
  both the proxy and standalone `teep verify`. That loop permits at most two
  attempts (one retry) under one caller deadline. Each attempt obtains valid
  authorization and creates a fresh encryption session, and cleans up the
  rejected attempt before starting the next one. Connection-establishment
  retries apply to TLS-only probes as well as encrypted requests and reuse the
  current evidence; key-rejection replay remains restricted to E2EE attempts.
- **Venice with E2EE** uses the shared authorization loop with one attempt.
  A connection failure cannot trigger replay. There is no v1 rejection
  envelope that authorizes key recovery.
- **Report-cache providers** (`chutes`, `venice` without E2EE, `nanogpt`) use the proxy relay
  loop (`relayWithRetry` and `doUpstreamRoundtrip`). Only Chutes with E2EE
  enabled retries in that loop; Venice, NanoGPT, and Chutes without E2EE make a
  single attempt and do not retry inference.

The registry sets `AllowAuthorizedRetry` for each provider. The shared
loop requires this permission for both connection failures and key
rejections. A recognized rejection removes only the authorization
generation that the request used, even when the loop cannot retry.
The report-cache relay has its own retry policy.

An HTTP error alone does not prove that the provider did not process inference.

## Provider summary

| Provider | Proxy path | Connection-establishment retry | Pre-inference key/session rejection retry | Other inference retries | Standalone `teep verify` probe |
| --- | --- | --- | --- | --- | --- |
| `neardirect` | Shared authorized-inference loop | At most 1 (before `GotConn`) | At most 1 (E2EE: HTTP 400 `bad_request` / `Decryption failed` on 5 endpoints) | None | Same shared loop (at most 1) |
| `nearcloud` | Shared authorized-inference loop | At most 1 (before `GotConn`) | At most 1 (v3 HTTP 400 `Decryption failed` on chat/embeddings, v3 or v4 HTTP 421 stale key on chat) | None | Same shared loop (at most 1) |
| `tinfoil_v3_cloud`, `tinfoil_v3_direct` (disabled) | Shared authorized-inference loop | At most 1 (before `GotConn`) | At most 1 (E2EE: HTTP 422 `urn:ietf:params:ehbp:error:key-config` without `Ehbp-Response-Nonce`) | None | Same shared loop (at most 1) |
| `phalacloud` | Shared authorized-inference loop | At most 1 (before `GotConn`) | At most 1 (E2EE: HTTP 412 `session_not_accepted`; TLS-only removes generation without replay) | Post-response receipt `GET` polls on HTTP 404 (not an inference replay) | Same shared loop (at most 1) |
| `chutes` (E2EE) | Report-cache relay loop | Covered by inner roundtrip loop | None (no `KeyRejection` envelope) | Inner roundtrip: up to 3 attempts on transport errors, nil response, retryable body-build errors, or HTTP 500/502/503/504; outer relay: up to 3 attempts before headers on roundtrip error, missing E2EE session, or `e2ee.ErrDecryptionFailed` | Single probe (no retry) |
| `chutes` (no E2EE) | Report-cache relay loop | None | None | None | Single probe (no retry) |
| `venice` | Shared authorization with E2EE, report cache without E2EE | None | None | None | Single encrypted probe with shared request preparation (no retry) |
| `nanogpt` | Report-cache relay loop | None | None | None | Single probe (no retry) |

## Retry and invalidation decisions

If an encrypted attempt selects ACI v2.1, both `serve` and `verify`
require v2.1 for the rest of that request. A retry with a v2-only
authorization fails before teep sends another inference request.

| Outcome | Retry this request? | Shared authorization action |
| --- | --- | --- |
| Typed DNS error marked temporary or timed out, or a dial error, before any `GotConn` | At most once, if the context remains valid | Retain; acquire valid authorization again |
| Exact supported key rejection before inference, E2EE attempt | At most once | Conditionally remove the generation used; acquire authorization again |
| Phala Cloud ACI/1 `session_not_accepted` (HTTP 412): the gateway refused the pinned attested sessions and did not forward the request | At most once, E2EE attempt; TLS-only returns HTTP 412 without replay | Conditionally remove the generation used; the next acquisition verifies the sessions again |
| Phala Cloud ACI/1 receipt whose signature, keyset, forwarding evidence, upstream model, unique serving attempt, response hash, cited session or `served_at` fails, a malformed receipt, or a successful response without one `X-Receipt-Id` | No | Conditionally remove the generation used |
| Phala Cloud ACI/1 response with a 2xx status other than 200 | No | Refuse before relaying anything; conditionally remove the generation used, with the failure cooldown |
| Phala Cloud cannot verify the final request transformation | No | Warn on an allowed failure. On an enforced failure, withhold a buffered response and retain the generation. After stream delivery, conditionally remove the generation used. |
| Phala Cloud ACI/1 receipt whose request hash differs from the request sent, after the service's own statements verified | No | Retain; the statement depends on one client's request |
| Phala Cloud ACI/1 receipt check that cannot read a string `model` from the request body (a request without one fails before it is sent) | No | Retain; the body is one client's request |
| Phala Cloud ACI/1 receipt whose endpoint, method or model differs from the request sent, after the service's own statements verified | No | Stream: conditionally remove the generation used. Non-stream: retain |
| Phala Cloud ACI/1 receipt not served: HTTP 404 on 3 attempts 200 ms apart (after a stream that failed or that the client left: HTTP 404 until the 30 s fetch bound, delays doubling from 200 ms to 2 s), another HTTP status, or an ordinary connection failure | No | Non-stream: retain. Stream: conditionally remove the generation used |
| Phala Cloud ACI/1 stream whose relay fails after content was relayed, for any reason but the client side (a reset, a cut, a stream that does not parse, teep's own deadline, a downstream write that failed on teep's write deadline with the client still connected) | No | Read the rest of the response for up to 30 s. The upstream deadline permits up to 2 min past the attempt deadline for a client disconnect. Fetch and check the receipt within a separate 30 s. If the gateway causes a failure, conditionally remove the generation used |
| Phala Cloud ACI/1 stream whose relay error is the downstream write error (not on teep's write deadline) or the error of the client's ended request context, after content reached the client | No | Read the rest of the stream within the drain bound (2 min, 16 MiB from the client's end), then check the receipt; on a failure (a stall past the bound, a receipt not served or not verified), conditionally remove the generation used; an honest gateway retains it |
| Phala Cloud ACI/1 stream that the client leaves before any content reached it | No | Cancel the upstream request; retain |
| Exact NearCloud chat 421 stale-key rejection, TLS-only attempt | No | Conditionally remove the generation used; the next request acquires authorization |
| Chutes E2EE inner roundtrip: transport error (other than `context.Canceled` or `tlsct.ErrConnectionCapacity`), retryable E2EE body-build error, nil response, or HTTP 500, 502, 503, or 504 | Up to 3 attempts (`chutesMaxAttempts = 3`) per outer relay attempt | For post-selection failures, lower the failed `instance_id`'s preference in the Chutes nonce pool (`MarkFailed`; retryable body-build errors retry without `MarkFailed`, because a body-build error returns no instance even when one was already taken from the pool) and take the next available instance from the pool (which may be the same instance if it is the only one with nonces) |
| Chutes E2EE outer relay (before response headers are sent): any `doUpstreamRoundtrip` error (other than `tlsct.ErrConnectionCapacity`, including build errors, redirects, and exhausted transport errors), missing E2EE session, or `e2ee.ErrDecryptionFailed` | Up to 3 outer attempts (`chutesMaxAttempts = 3`) while no headers have been sent (a 2xx status other than 200 is refused on the attempt that receives it, with no further retry) | On `e2ee.ErrDecryptionFailed`, call `MarkFailed` on `instance_id` and retry with another instance from the pool; only when `e2ee.ErrDecryptionFailed` exhausts outer attempts or occurs after headers — or when `refuseUncheckedRelaySuccess` refuses a 2xx status other than 200 — invalidate the chute's nonce pool (`Invalidate`) and delete the cached report and signing key for the used publication |
| Report-cache requests (`venice` without E2EE, `nanogpt`, `chutes` without E2EE): transport error, HTTP error, or response decryption failure | No | On E2EE decryption failure or unchecked 2xx status (`!= 200`), delete the cached report and signing key for the used publication; `nanogpt` also marks the provider and model in `e2eeFailed` until re-attestation |
| Origin TLS WebPKI, CT, or SPKI authentication failure, including a receipt GET | No | Conditionally remove the generation used |
| HTTPS forward-proxy handshake failure | No | Retain origin authorization, including replacement generations |
| Response authentication, decryption, or encryption-policy failure | No | Conditionally remove the generation used and record a negative-cache cooldown |
| Cancellation, deadline, ordinary I/O failure, ambiguous EOF or connection reset, or protocol error after connection assignment | No | Retain; evidence expiration does not invalidate authorization |
| Local outbound socket capacity exhausted | No | Retain; return HTTP 503 with `Retry-After: 1` before response headers |
| Redirect, generic service error, or malformed rejection envelope | No (except Chutes E2EE redirects, which `relayWithRetry` retries up to twice before headers) | No invalidation solely for this outcome |

Malformed JSON, invalid SSE structure, and response size limits fail the
request without invalidating authorization. Only an authentication,
decryption, or encryption-policy failure uses the decryption-failure
classification. A field that the session requires encrypted is an
encryption-policy failure when it holds a value other than its ciphertext,
or when a required encrypted value such as a rerank `relevance_score` is
missing, null, or decrypts to a non-number (or a completion choice has no
`text`). Missing structural fields and wrong-type containers—such as a
missing `data[].<field>`, a missing or non-object rerank `document`, a
missing `results[].document.text`, or a chat content part that is not an
object—fail the request as response schema errors without invalidating
shared authorization or recording a cooldown, so a per-client request
parameter such as `return_documents: false` cannot block other clients.
Re-attestation cannot repair an ordinary response schema error.
If an authenticated stream reader reports a decryption failure, teep
discards any pending partial SSE line. The authentication failure takes
priority over a framing error, including after the end marker. NEAR
non-streaming SSE reassembly decrypts each delta once and uses that same
result for content and tool-call metadata.

A malformed choice cannot hide a changed ACI response ID or a signed
non-chat payload. A schema error in ACI chat metadata cannot suppress a v2.1 MAC check
on an unambiguous JSON object. When the response identity and field
path are available, teep checks protected fields even if the token count
is invalid. An encryption failure takes priority over an independent
schema error in metadata, another message field or a tool call.
Teep checks supplied arguments when it can establish their path,
even if the tool ID, type or function name is missing or malformed.
An error event fails the request. If it also carries chat choices,
the same checks apply to their protected fields. If a call cannot be
decoded, teep rejects the event and still checks independent calls. No
rejected event contributes output or updates session state.

If a Phala Cloud stream fails decryption or authentication after delivery starts, teep
removes the generation used and records its cooldown before reading the
remaining stream or fetching the receipt. A replacement generation is
unaffected. Teep still checks the receipt with the original authorization.
The receipt result cannot cancel the cooldown.

By themselves, Phala Cloud receipt failures, keyset changes and refused sessions end the
generation without a cooldown: a network cut of an honest stream also fails
the receipt, and a cooldown would block every client for its whole length;
for a keyset change or a refused session, verifying again is the remedy.

For a cached attestation report and signing key, a terminal decryption
failure invalidates the matching publication before response cleanup.
Teep cancels the upstream request without draining the untrusted body.
A later publication remains available. Chutes retains its separate
instance retry policy.

For the authorization store, response authentication failures record the configured negative-cache cooldown
atomically with generation removal. Concurrent failures of that generation do
not extend the cooldown, and late failures cannot affect a replacement. After
the cooldown, acquisition requires full verification. A zero negative-cache TTL
disables this throttle. Exact pre-inference key rejection retains its immediate
recovery contract. Providers on the shared authorization path expose these failures through request
errors and the negative cache, rather than the legacy sticky `e2ee_failures`
panel.

A CT failure belongs to the peer whose handshake required the check.
If the origin CT check cannot fetch the log list through a proxy, the
origin authorization ends. If the proxy handshake fails its own CT
check, the origin authorization remains valid.

An HTTPS forward proxy and the origin have separate TLS identities. Failure
of the outer proxy handshake blocks the request before CONNECT or origin TLS.
It does not invalidate the origin's attested keys. Preserve the failure's peer
scope through error wrapping; full origin attestation cannot repair proxy trust.

The attempt records whether the transport assigned a connection at any point,
including during internal transport activity. Do not classify errors by text
or infer replay safety from an EOF. `GetBody` remains nil for encrypted
inference requests: successful HTTP/2 negotiation must not enable automatic
replay of a POST whose body the transport already consumed.

Implementation:
[attempt classification and loop](../../internal/tlsct/inference_retry.go),
[proxy attempts](../../internal/proxy/authorized_inference.go), and
[rejection parsing](../../internal/provider/key_rejection.go).

## Attestation and collateral retrieval

Collateral retrieval and inference have different retry contracts. The
proxy and standalone verifier use the
[attestation client factory](README.md#request-and-response-ownership) to
construct clients with shared socket admission and independently owned pools.
Intel PCS and AMD KDS getters delegate retries
to that client; they must not add a second retry loop. The client permits up
to three attempts for eligible transport errors and HTTP 5xx responses, under
one HTTP timeout and the enclosing verification deadline. Local socket
capacity exhaustion does not retry. Separately, NRAS JWT verification
re-fetches the NVIDIA JWKS and retries signature verification once when it sees
an unverifiable token (`jwt.ErrTokenUnverifiable`, such as after key rotation)
and the cached JWKS is not too fresh to re-fetch.

### Venice attestation cooldown

An HTTP 429 from the Venice attestation endpoint ends the fetch.
The proxy accepts one `Retry-After` value with a delay from 30 through
60 seconds. Teep accepts decimal seconds or an HTTP date relative to
the local clock when it processes the error. If the value is absent,
repeated, malformed or outside that range, the cooldown is 30 seconds.
Teep does not use an excessive value as a request for 60 seconds.

The delay applies only to the failed entry. With encryption enabled,
that entry covers the model and authority for this provider. With
encryption disabled, it covers the provider and model in the report
cache. A cache hit does not restart the delay. The hint cannot extend
a key lifetime, start another attempt or change the cooldown for an
inference failure. Standalone verification does not wait or retry on 429.

### Failure scope

The dashboard identifies a blocked authorization by `model@authority`.
When evidence covers a shared router, the dashboard shows
`router@authority` for all its models. These labels do not determine
which requests share a cooldown. Report-cache entries keep the model name.

Explore and inference share the report-cache cooldown. Explore returns
HTTP 503 without fetching attestation during that delay. If independent
fetches overlap, the first recorded failure sets the delay. A later
failure cannot shorten or extend an active entry.

An intermediate collateral failure does not establish that verification has
failed. Finish the bounded retrieval operation before recording a negative
entry for a terminal verification failure. Concurrent inference requests for the same
evidence scope join that verification instead of starting separate retry
sequences. A waiting client's cancellation must neither cancel shared
verification nor negatively cache it. Cancellation of the shared operation
and local capacity errors also do not create negative entries.
Both caches check the verification context. A provider timeout while
that context is still active can start a cooldown. After a local
capacity failure, the next request can start verification immediately.

Keep valid authorization after ordinary inference I/O errors. A new connection
does not require full attestation when valid authorization already covers its
identity. These rules avoid unnecessary verification and early negative
caching while preserving fail-closed acquisition: a cache miss still requires
successful complete verification.

## Recognized provider responses

Responses arrive over the authorized TLS transport, including any explicit factor
allowance. The NEAR v3 decryption-rejection contract requires HTTP 400,
media type `application/json`, and the exact message `Decryption failed`.
Key recovery applies only when the attempt used an E2EE session. A TLS-only
request handles the same envelope as an ordinary upstream error: it does not
invalidate authorization or retry.

| Provider | Endpoint under `/v1/` | Required `error.type` |
| --- | --- | --- |
| NEAR direct | `chat/completions`, `embeddings`, `images/generations`, `rerank`, `score` | `bad_request` |
| NEAR cloud v3 | `chat/completions` | `invalid_request_error` |
| NEAR cloud | `embeddings` | `provider_error` |
| NEAR cloud | `images/generations`, `rerank`, `score` | No recognized retry contract |

Tinfoil direct and cloud require HTTP 422, media type
`application/problem+json`, and problem `type` exactly
`urn:ietf:params:ehbp:error:key-config`.

The presence of `Ehbp-Response-Nonce`, including an empty value, excludes the
response from plaintext rejection parsing. The client must authenticate
encrypted HTTP 422 and 500 responses through the normal response processing
path. These responses do not authorize replay. The proxy rejects an empty
nonce and multiple nonce headers. After key-rejection handling, a non-2xx
EHBP response without a nonce retains its upstream status and body, limited
to 10 MiB, as TLS-authenticated
diagnostics. It does not establish E2EE success, trigger retry, or invalidate
authorization. Every HTTP 200 response and every response with a nonce must
pass EHBP authentication. Redirects remain subject to the separate redirect policy.

With E2EE, teep decrypts and authenticates a response body only for HTTP 200,
and a client takes any 2xx status for success. So for every E2EE provider, a
2xx response other than 200 is refused before anything is relayed: the request
fails, the event is logged with the reason `unexpected_success_status`, and
the request is not sent again. On the shared authorization path the authorization
generation ends and a failure cooldown is recorded, as for a response that
fails authentication; for a report-cache provider the publication ends as for
a decryption failure. Without E2EE no response body is decrypted, and such a response is relayed as
an upstream failure, except for Phala Cloud, which refuses any 2xx status other
than 200 with or without E2EE (`refusesUncheckedSuccess`).

Unsupported key kinds return an error from rejection parsing. Provider-wide
TLS/E2EE flags do not establish an endpoint-specific rejection contract.

Each candidate rejection requires exactly one `Content-Type` header.
Missing or repeated values fail the attempt before body parsing, even
when both values are identical. The parser uses strict validation and a
64 KiB size limit. It rejects duplicate
object members at every depth, including names with equivalent JSON escapes.
An ambiguous envelope must not invalidate authorization or authorize replay.
It returns an error for unknown fields, missing required fields, invalid JSON,
or an invalid content type in a candidate rejection response. It also returns an
error if the body exceeds the size limit or cannot be read. A well-formed response with
another type or message is not a key rejection. Do not search raw body strings
or recursively parse nested error text to expand these contracts.

## NearCloud stale routing key

NearCloud chat (`/v1/chat/completions`) additionally recognizes HTTP 421 with
one `Content-Type: application/json` header and this exact envelope:

```json
{"error":{"type":"provider_error","message":"The encryption key is no longer valid. Please refresh your attestation report and retry.","param":null,"code":null}}
```

`param` and `code` may be absent or null; every non-null value is rejected.
The same strict parsing, duplicate checks, encrypted-error exclusion, and
64 KiB limit apply. Other statuses, endpoints, types, or messages establish no
stale-key contract.

Both E2EE and TLS-only attempts conditionally remove only the generation whose
routing key they sent. An E2EE attempt may retry once with acquired authorization
and a fresh session, including a replacement already published by another
request. TLS-only returns HTTP 421 without replay. Its next request fully
verifies on a cache miss. Standalone TLS-only verification fails the probe
without replay or automatic re-attestation. These failures create no cooldown
and do not close gateway pools whose transport identity remains valid.

Image HTTP 404/500 responses and nested stale-key text do not authorize replay
or invalidation. Generic errors can describe request failures with a valid key.
Automatic image key-retirement recovery is unsupported; see the
[NEAR limitations](../providers/near/near_attestation.md#nearcloud-model-routing).

## NEAR contract evidence

The contract review used these source revisions:

- [inference-proxy at `43bb027f`](https://github.com/nearai/inference-proxy/tree/43bb027f064b400a0613673e339041e98d7919b3):
  `src/routes/chat.rs` calls `decrypt_request_fields` before dispatch.
  `src/routes/passthrough.rs` uses the same operation in
  `json_passthrough_encrypted` before upstream calls. `src/encryption.rs` and
  `src/error.rs` map decryption failure to `AppError::BadRequest`.
- [cloud-api at `07798f89`](https://github.com/nearai/cloud-api/tree/07798f899accaf519dae0d572913c86aa31c4622):
  `crates/inference_providers/src/attested/nearai/mod.rs` extracts backend error
  messages. `crates/services/src/completions/mod.rs` maps chat HTTP 400 to
  `InvalidParams`; `crates/api/src/conversions.rs` emits `invalid_request_error`.
  The embeddings service preserves `CompletionError::ProviderError`, which
  emits `provider_error`. Image, rerank, and score retain raw backend response
  strings and do not establish the same outer JSON response contract.

The stale-key contract uses [cloud-api at `1c8057f3`](https://github.com/nearai/cloud-api/tree/1c8057f3620a77d0aef9f3a16c5711fd2e6ee21c):
`retry_with_fallback_caps` rejects a missing chat key before dispatch;
`crates/services/src/completions/mod.rs` and the API conversions produce the
421 envelope above. Image conversions do not provide an equivalent contract.

For v4 chat, cloud-api checks the pinned key before dispatch on
[streaming](https://github.com/nearai/cloud-api/blob/b4b9b804d6f2f6a97336c12a3888b1e5e3be214d/crates/inference_providers/src/attested/nearai/mod.rs#L2736-L2740)
and [buffered](https://github.com/nearai/cloud-api/blob/b4b9b804d6f2f6a97336c12a3888b1e5e3be214d/crates/inference_providers/src/attested/nearai/mod.rs#L3044-L3048)
requests on deployments with backend rotation. A missing live match
can produce [`NoPubKeyProvider`](https://github.com/nearai/cloud-api/blob/b4b9b804d6f2f6a97336c12a3888b1e5e3be214d/crates/inference_providers/src/attested/nearai/fleet.rs#L888-L939).
The service maps it to the [stale-key message](https://github.com/nearai/cloud-api/blob/b4b9b804d6f2f6a97336c12a3888b1e5e3be214d/crates/services/src/completions/mod.rs#L1063-L1065)
and [HTTP 421](https://github.com/nearai/cloud-api/blob/b4b9b804d6f2f6a97336c12a3888b1e5e3be214d/crates/services/src/completions/mod.rs#L1860-L1871).
Only the exact chat 421 envelope permits a v4 key rejection retry.
A v3 field decryption error cannot authorize a v4 retry.

A provider protocol change requires new evidence and tests before changing the
recognizer. Keep the exact accepted response and endpoint set visible here.
See [required regression coverage](testing.md).

## NearDirect lifetime selection

Retry and invalidation decisions retain the model's selected indexed authority.
A failed SPKI handshake sends no inference bytes and does not replay the request.
The next full verification uses a fresh attestation pool on that same authority.
Metadata expiry, backend failure, key change, or authorization eviction cannot
trigger rediscovery for an established model or invalidate other models' routes.
See the [NEAR routing contract](../providers/near/near_attestation.md#neardirect-backend-selection).

## Report-cache providers (Chutes, Venice, NanoGPT)

Chutes, Venice without E2EE and NanoGPT run inference
through `relayWithRetry` and `doUpstreamRoundtrip` rather than the shared
authorized-inference loop or `KeyRejection` envelope parser.

### Chutes E2EE instance failover

Chutes E2EE runs two nested instance-failover loops, each bounded by
`chutesMaxAttempts = 3`:

1. **Inner upstream roundtrip (`doUpstreamRoundtrip`, up to 3 attempts):**
   - `chutesRetryableError` classifies transport errors (excluding
     `context.Canceled` and `tlsct.ErrConnectionCapacity`), nil responses,
     retryable E2EE body-build errors before dispatch, and HTTP 500, 502, 503,
     and 504 responses as retryable. HTTP 4xx statuses (including 401, 403, and
     429) are not retried.
   - On each retryable failure after an instance was selected, the proxy lowers
     the failed `instance_id`'s preference in the Chutes nonce pool
     (`MarkFailed`), zeroes the discarded E2EE session, drains and closes any
     response body, and clears the initial attestation on the next attempt so
     the nonce pool prefers another attested instance (it can still return the
     same instance if no other instance has available nonces). Retryable
     E2EE body-build errors retry without calling `MarkFailed`, because a
     body-build error returns no instance, even when one was already taken
     from the pool.
2. **Outer relay loop (`relayWithRetry`, up to 3 attempts before response headers are sent):**
   - Retries with a new instance from the nonce pool when no response headers
     have been written to the client and any of these outcomes occur:
     - `doUpstreamRoundtrip` returns any error other than
       `tlsct.ErrConnectionCapacity` (including body-build errors, upstream
       redirects, and exhausted inner transport retries).
     - Chutes E2EE metadata is present without an established E2EE session.
     - Response relay returns `e2ee.ErrDecryptionFailed`. In this case the proxy
       also calls `MarkFailed` on the failing `instance_id` before retrying.
   - Only the terminal attempt sets the request status. A successful
     retry can confirm encryption with its own authenticated response.
   - Because the two loops nest, a request whose transport attempts keep failing
     before headers are sent can make up to 9 upstream attempts (3 outer × 3
     inner), bounded by the caller context and per-attempt upstream timeout. A
     retryable HTTP 5xx status that persists through all 3 inner attempts
     returns the HTTP response without error and is forwarded to the client
     without outer retry (3 upstream attempts total).
   - Only when `e2ee.ErrDecryptionFailed` exhausts all outer attempts or occurs
     after headers have already been sent — or when `refuseUncheckedRelaySuccess`
     refuses a 2xx status other than 200 on the attempt that receives it, with
     no further retry —
     does `handleE2EEDecryptionFailure` invalidate the chute's nonce pool
     (`Invalidate`) and delete the cached report and signing key for the used
     publication (without setting the `e2eeFailed` flag). Roundtrip error
     exhaustion does not invalidate the nonce pool.

Chutes without E2EE sets `maxRelayAttempts = 1` and `maxAttempts = 1` (no
inference retry). Standalone `teep verify` sends a single Chutes E2EE self-test
probe without retry.

### Venice and NanoGPT

On Venice sealed chat, an HTTP 421 JSON error with type
`invalid_request_error` and code `e2ee_attestation_stale` invalidates the
authorization generation that sent the request. The next request needs
a current authorization. Teep does not repeat the failed chat.
Venice v1 has no such rejection.


Venice without E2EE and NanoGPT run `relayWithRetry` with `maxRelayAttempts = 1` and
`doUpstreamRoundtrip` with `maxAttempts = 1`. Neither retries inference on
transport errors, HTTP errors, key rejections, or decryption failures, and
standalone `teep verify` sends a single probe without retry.

When a NanoGPT E2EE response fails decryption (`e2ee.ErrDecryptionFailed`) or returns a
2xx status other than 200, `handleE2EEDecryptionFailure` deletes the cached
report and signing key for the used publication and sets `e2eeFailed` for that
provider and model so subsequent requests require fresh attestation.

Implementation:
[report-cache relay and Chutes retry loops](../../internal/proxy/proxy.go),
[Chutes nonce pool](../../internal/provider/chutes/noncepool.go), and
[NRAS JWKS key-rotation retry](../../internal/attestation/nvidia.go).
